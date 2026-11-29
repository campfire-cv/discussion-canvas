package agent_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
)

func jsonResponse(body string, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	header.Set("Content-Type", "application/json")
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

// A large attachment is uploaded once through the Files API and referenced by
// URI on every request; a small one stays inline.
func TestGeminiUploadsLargeAttachmentsOnce(t *testing.T) {
	var mu sync.Mutex
	var creates, gets int
	var bodies []string
	httpClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		mu.Lock()
		defer mu.Unlock()
		switch {
		case strings.Contains(req.URL.Path, "/upload/") && req.Header.Get("X-Goog-Upload-Command") == "start":
			creates++
			return jsonResponse(`{}`, http.Header{"X-Goog-Upload-Url": []string{"https://upload.test/session1"}}), nil
		case strings.HasSuffix(req.URL.Path, "/session1"):
			_, _ = io.Copy(io.Discard, req.Body)
			if strings.Contains(req.Header.Get("X-Goog-Upload-Command"), "finalize") {
				return jsonResponse(`{"file":{"name":"files/abc","uri":"https://files.test/abc","mimeType":"application/pdf","state":"PROCESSING"}}`,
					http.Header{"X-Goog-Upload-Status": []string{"final"}}), nil
			}
			return jsonResponse(`{}`, http.Header{"X-Goog-Upload-Status": []string{"active"}}), nil
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/files/abc"):
			gets++
			return jsonResponse(`{"name":"files/abc","uri":"https://files.test/abc","mimeType":"application/pdf","state":"ACTIVE"}`, nil), nil
		case strings.Contains(req.URL.Path, ":generateContent"):
			b, _ := io.ReadAll(req.Body)
			bodies = append(bodies, string(b))
			return okGeminiResponse("ok"), nil
		}
		t.Errorf("unexpected request %s %s", req.Method, req.URL)
		return jsonResponse(`{}`, nil), nil
	})}
	g, err := agent.NewGemini(context.Background(), agent.GeminiOptions{APIKey: "test", HTTPClient: httpClient, MaxRetries: -1})
	if err != nil {
		t.Fatal(err)
	}
	big := bytes.Repeat([]byte("%PDF"), 1<<19) // 2 MB
	small := []byte("tiny-png")
	msg := []agent.Message{{Role: agent.RoleUser, Text: "read this", Attachments: []agent.Attachment{
		{MIMEType: "application/pdf", Data: big}, {MIMEType: "image/png", Data: small},
	}}}
	for i := 0; i < 2; i++ {
		if _, err := g.Generate(context.Background(), "", msg, nil); err != nil {
			t.Fatal(err)
		}
	}
	if creates != 1 || gets != 1 {
		t.Errorf("uploads = %d, state polls = %d; want 1 and 1", creates, gets)
	}
	if len(bodies) != 2 {
		t.Fatalf("generate calls = %d", len(bodies))
	}
	for _, b := range bodies {
		if !strings.Contains(b, `"fileUri":"https://files.test/abc"`) || !strings.Contains(b, `"inlineData"`) || len(b) > 100_000 {
			t.Errorf("request should reference the uploaded file and inline only the small one (%d bytes)", len(b))
		}
	}
}
