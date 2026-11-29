package agent_test

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
)

func jsonResponse(body string, header http.Header) *http.Response {
	if header == nil {
		header = http.Header{}
	}
	header.Set("Content-Type", "application/json")
	return &http.Response{StatusCode: http.StatusOK, Header: header, Body: io.NopCloser(strings.NewReader(body))}
}

// Attachments ride inline while they fit; the largest beyond that are
// uploaded through the Files API, in parallel, once each, and referenced by URI.
func TestGeminiUploadsLargeAttachmentsOnceInParallel(t *testing.T) {
	var mu sync.Mutex
	var creates, gets, files int
	var bodies []string
	bothStarted := make(chan struct{})
	var starts sync.WaitGroup
	starts.Add(2)
	go func() { starts.Wait(); close(bothStarted) }()
	parallel := true
	httpClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(req.URL.Path, "/upload/") && req.Header.Get("X-Goog-Upload-Command") == "start":
			mu.Lock()
			creates++
			files++
			n := files
			mu.Unlock()
			if n <= 2 {
				starts.Done()
				select { // the two uploads must be in flight together
				case <-bothStarted:
				case <-time.After(2 * time.Second):
					mu.Lock()
					parallel = false
					mu.Unlock()
				}
			}
			return jsonResponse(`{}`, http.Header{"X-Goog-Upload-Url": []string{fmt.Sprintf("https://upload.test/session%d", n)}}), nil
		case strings.Contains(req.URL.Path, "/session"):
			_, _ = io.Copy(io.Discard, req.Body)
			if strings.Contains(req.Header.Get("X-Goog-Upload-Command"), "finalize") {
				return jsonResponse(`{"file":{"name":"files/abc","uri":"https://files.test/abc","mimeType":"application/pdf","state":"PROCESSING"}}`,
					http.Header{"X-Goog-Upload-Status": []string{"final"}}), nil
			}
			return jsonResponse(`{}`, http.Header{"X-Goog-Upload-Status": []string{"active"}}), nil
		case req.Method == http.MethodGet && strings.HasSuffix(req.URL.Path, "/files/abc"):
			mu.Lock()
			gets++
			mu.Unlock()
			return jsonResponse(`{"name":"files/abc","uri":"https://files.test/abc","mimeType":"application/pdf","state":"ACTIVE"}`, nil), nil
		case strings.Contains(req.URL.Path, ":generateContent"):
			b, _ := io.ReadAll(req.Body)
			mu.Lock()
			bodies = append(bodies, string(b))
			mu.Unlock()
			return okGeminiResponse("ok"), nil
		}
		t.Errorf("unexpected request %s %s", req.Method, req.URL)
		return jsonResponse(`{}`, nil), nil
	})}
	g, err := agent.NewGemini(context.Background(), agent.GeminiOptions{APIKey: "test", HTTPClient: httpClient, MaxRetries: -1})
	if err != nil {
		t.Fatal(err)
	}
	const mb = 1 << 20
	atts := []agent.Attachment{
		{MIMEType: "application/pdf", Data: bytes.Repeat([]byte("a"), 7*mb)}, // largest: uploaded
		{MIMEType: "image/png", Data: bytes.Repeat([]byte("b"), 5*mb)},       // fits inline after the two largest
		{MIMEType: "image/png", Data: bytes.Repeat([]byte("c"), 6*mb)},       // uploaded (18 MB → 11 → 5)
		{MIMEType: "image/png", Data: []byte("tiny-png")},                    // inline
	}
	msg := []agent.Message{{Role: agent.RoleUser, Text: "read this", Attachments: atts}}

	g.PrepareAttachments(context.Background(), atts) // as ReadDocument does
	for i := 0; i < 2; i++ {
		if _, err := g.Generate(context.Background(), "", msg, nil); err != nil {
			t.Fatal(err)
		}
	}
	if creates != 2 || gets != 2 {
		t.Errorf("uploads = %d, state polls = %d; want 2 and 2 (one per large file, ever)", creates, gets)
	}
	if !parallel {
		t.Error("the two uploads ran one after the other")
	}
	if len(bodies) != 2 {
		t.Fatalf("generate calls = %d", len(bodies))
	}
	for _, b := range bodies {
		if n := strings.Count(b, `"fileUri"`); n != 2 {
			t.Errorf("file references = %d, want 2", n)
		}
		if n := strings.Count(b, `"inlineData"`); n != 2 {
			t.Errorf("inline attachments = %d, want 2", n)
		}
	}
}

// Everything inline when it fits: no upload at all.
func TestGeminiKeepsSmallAttachmentsInline(t *testing.T) {
	httpClient := &http.Client{Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if strings.Contains(req.URL.Path, ":generateContent") {
			return okGeminiResponse("ok"), nil
		}
		t.Errorf("unexpected request %s %s", req.Method, req.URL)
		return jsonResponse(`{}`, nil), nil
	})}
	g, err := agent.NewGemini(context.Background(), agent.GeminiOptions{APIKey: "test", HTTPClient: httpClient, MaxRetries: -1})
	if err != nil {
		t.Fatal(err)
	}
	pic := bytes.Repeat([]byte("p"), 1400<<10) // like a 1.4 MB picture from a PDF
	atts := []agent.Attachment{{MIMEType: "image/png", Data: pic}, {MIMEType: "image/png", Data: append([]byte("x"), pic...)}}
	if _, err := g.Generate(context.Background(), "", []agent.Message{{Role: agent.RoleUser, Text: "look", Attachments: atts}}, nil); err != nil {
		t.Fatal(err)
	}
}
