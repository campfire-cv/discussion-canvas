package api

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"image/color"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func makeDocx(t *testing.T, bodyXML string) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, err := zw.Create("word/document.xml")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(w, `<?xml version="1.0"?><w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body>`+bodyXML+`</w:body></w:document>`)
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func TestPrepareDocument(t *testing.T) {
	docx := makeDocx(t, `<w:p><w:r><w:t>Agenda</w:t></w:r></w:p><w:p><w:r><w:t>1.</w:t><w:tab/><w:t xml:space="preserve">Budget </w:t></w:r><w:r><w:t>Q3</w:t></w:r></w:p>`)
	tests := []struct {
		name, file, ctype string
		data              []byte
		wantMIME          string
		wantText          string // "" = expect Data attached
		wantErr           string
	}{
		{"markdown", "notes.md", "", []byte("\xef\xbb\xbf# Standup\n- ship it\n"), "text/markdown", "# Standup\n- ship it", ""},
		{"by content type", "notes", "text/plain; charset=utf-8", []byte("hello"), "text/plain", "hello", ""},
		{"docx", "agenda.docx", "", docx, "application/vnd.openxmlformats-officedocument.wordprocessingml.document", "Agenda\n1.\tBudget Q3", ""},
		{"pdf", "report.PDF", "", []byte("%PDF-1.7\n%âãÏÓ\n1 0 obj"), "application/pdf", "", ""},
		{"fake pdf", "report.pdf", "", []byte("not a pdf at all"), "", "", "does not look like application/pdf"},
		{"binary as text", "notes.txt", "", []byte{0xff, 0xfe, 0x00}, "", "", "not UTF-8"},
		{"blank text", "notes.txt", "", []byte("  \n "), "", "", "no text"},
		{"unsupported", "slides.key", "application/octet-stream", []byte("x"), "", "", "unsupported file type"},
		{"broken docx", "a.docx", "", []byte("PK nope"), "", "", "not a valid .docx"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			doc, err := prepareDocument(tc.file, tc.ctype, tc.data)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("err = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if doc.MIMEType != tc.wantMIME {
				t.Errorf("mime = %q, want %q", doc.MIMEType, tc.wantMIME)
			}
			if tc.wantText == "" {
				if len(doc.Data) == 0 || doc.Text != "" {
					t.Errorf("want Data attached, got text %q / %d bytes", doc.Text, len(doc.Data))
				}
			} else if doc.Text != tc.wantText {
				t.Errorf("text = %q, want %q", doc.Text, tc.wantText)
			}
		})
	}
}

func TestPrepareDocumentTruncatesLongText(t *testing.T) {
	doc, err := prepareDocument("long.txt", "", []byte(strings.Repeat("é", maxDocumentTextRunes+10)))
	if err != nil {
		t.Fatal(err)
	}
	if !doc.Truncated || len([]rune(doc.Text)) != maxDocumentTextRunes {
		t.Fatalf("truncated = %v, runes = %d", doc.Truncated, len([]rune(doc.Text)))
	}
}

func TestDocumentName(t *testing.T) {
	for in, want := range map[string]string{
		"notes.md":             "notes.md",
		`C:\Users\me\plan.pdf`: "plan.pdf",
		"../../etc/passwd":     "passwd",
		"a\x00b\nc.txt":        "abc.txt",
		"":                     "document",
	} {
		if got := documentName(in); got != want {
			t.Errorf("documentName(%q) = %q, want %q", in, got, want)
		}
	}
}

func uploadDoc(t *testing.T, url, name string, data []byte, note string) (*http.Response, map[string]any) {
	t.Helper()
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	fw, _ := mw.CreateFormFile("file", name)
	_, _ = fw.Write(data)
	if note != "" {
		_ = mw.WriteField("note", note)
	}
	_ = mw.Close()
	req, _ := http.NewRequest(http.MethodPost, url, &body)
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp, out
}

func TestUploadDocumentRunsDocumentTurn(t *testing.T) {
	st := store.NewMem()
	engines := canvas.NewManager(st)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	model := agent.NewScripted()
	model.SetFallback(func(_ context.Context, _ string, history []agent.Message) (agent.Response, error) {
		if strings.Contains(history[0].Text, "write the summary") {
			return agent.Response{Text: "Meeting notes. Key points:\n- hire two engineers"}, nil
		}
		return agent.Response{}, nil
	})
	live := NewLive(ctx, LiveDeps{Engines: engines, Tools: mcp.NewRegistry(), Model: model})
	t.Cleanup(live.Close)
	mux := http.NewServeMux()
	RegisterSessionRoutes(mux, st, engines, blob.NewMemStore(), live)
	RegisterDocumentRoutes(mux, engines, blob.NewMemStore(), st, live)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, sess := do(t, http.MethodPost, srv.URL+"/api/sessions", "")
	sid := sess["id"].(string)
	base := srv.URL + "/api/sessions/" + sid + "/documents"

	resp, doc := uploadDoc(t, base, "notes.md", []byte("# Hiring\nWe need two engineers."), "plan hiring")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("upload status = %d, body %v", resp.StatusCode, doc)
	}
	if doc["status"] != "reading" || doc["name"] != "notes.md" || doc["mime_type"] != "text/markdown" || doc["note"] != "plan hiring" {
		t.Fatalf("upload body = %v", doc)
	}
	if !strings.HasPrefix(doc["id"].(string), "d_") {
		t.Fatalf("document id = %v", doc["id"])
	}

	deadline := time.Now().Add(5 * time.Second)
	var items []any
	for {
		_, list := do(t, http.MethodGet, base, "")
		items = list["items"].([]any)
		if len(items) == 1 && items[0].(map[string]any)["status"] == "ready" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("document never became ready: %v", items)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if s := items[0].(map[string]any)["summary"].(string); !strings.Contains(s, "hire two engineers") {
		t.Fatalf("summary = %q", s)
	}

	// The session's context carries the document entry with its summary.
	_, got := do(t, http.MethodGet, srv.URL+"/api/sessions/"+sid, "")
	entries := got["context"].([]any)
	entry := entries[0].(map[string]any)
	if entry["document"].(map[string]any)["status"] != "ready" || !strings.Contains(entry["text"].(string), "hire two engineers") {
		t.Fatalf("context entry = %v", entry)
	}

	// Rejections.
	for _, tc := range []struct {
		name string
		data []byte
		want int
	}{
		{"slides.key", []byte("x"), http.StatusUnsupportedMediaType},
		{"empty.txt", nil, http.StatusBadRequest},
		{"huge.txt", bytes.Repeat([]byte("a"), maxDocumentBytes+10), http.StatusRequestEntityTooLarge},
	} {
		if resp, body := uploadDoc(t, base, tc.name, tc.data, ""); resp.StatusCode != tc.want {
			t.Errorf("%s: status = %d, want %d (%v)", tc.name, resp.StatusCode, tc.want, body)
		}
	}
	if resp, _ := uploadDoc(t, srv.URL+"/api/sessions/s_missing/documents", "a.txt", []byte("a"), ""); resp.StatusCode != http.StatusNotFound {
		t.Errorf("unknown session: status = %d", resp.StatusCode)
	}
}

func TestInterruptedDocumentLoadsAsFailed(t *testing.T) {
	ctx := context.Background()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := eng.AddDocument(ctx, canvas.DocumentRef{ID: "d_1", Name: "a.txt", MimeType: "text/plain", SizeBytes: 1}); err != nil {
		t.Fatal(err)
	}
	reloaded, err := canvas.NewEngine(ctx, st, eng.Session().ID)
	if err != nil {
		t.Fatal(err)
	}
	if d := reloaded.Documents(); len(d) != 1 || d[0].Status != canvas.DocumentFailed {
		t.Fatalf("documents after reload = %+v", d)
	}
}

func TestUploadDocumentStoresItsPictures(t *testing.T) {
	st := store.NewMem()
	engines := canvas.NewManager(st)
	blobs := blob.NewMemStore()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	model := agent.NewScripted()
	model.SetFallback(func(context.Context, string, []agent.Message) (agent.Response, error) {
		return agent.Response{Text: "Notes.\nPictures:\n- a chart"}, nil
	})
	live := NewLive(ctx, LiveDeps{Engines: engines, Tools: mcp.NewRegistry(), Model: model})
	t.Cleanup(live.Close)
	mux := http.NewServeMux()
	RegisterSessionRoutes(mux, st, engines, blobs, live)
	RegisterVisualizationRoutes(mux, st, blobs)
	RegisterDocumentRoutes(mux, engines, blobs, st, live)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)

	_, sess := do(t, http.MethodPost, srv.URL+"/api/sessions", "")
	sid := sess["id"].(string)
	chart := pngBytes(t, 200, 120, color.NRGBA{0, 120, 0, 255})
	resp, doc := uploadDoc(t, srv.URL+"/api/sessions/"+sid+"/documents", "plan.docx",
		docxWithMedia(t, map[string][]byte{"image1.png": chart}), "")
	if resp.StatusCode != http.StatusAccepted {
		t.Fatalf("upload status = %d (%v)", resp.StatusCode, doc)
	}
	imgs, _ := doc["images"].([]any)
	if len(imgs) != 1 {
		t.Fatalf("document images = %v", doc["images"])
	}
	img := imgs[0].(map[string]any)
	assetID := img["asset_id"].(string)
	if img["content_type"] != "image/png" || img["width"] != float64(200) || img["label"] != "image1.png" {
		t.Errorf("document image = %v", img)
	}

	// Stored before the agent ran: metadata with its document, bytes served from storage.
	a, err := st.GetAsset(ctx, sid, assetID)
	if err != nil {
		t.Fatal(err)
	}
	if a.Origin != canvas.AssetOriginDocument || a.DocumentID != doc["id"] {
		t.Errorf("asset = %+v", a)
	}
	got, err := http.Get(srv.URL + "/api/sessions/" + sid + "/assets/" + assetID + "/content")
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(got.Body)
	got.Body.Close()
	if got.Header.Get("Content-Type") != "image/png" || !bytes.Equal(body, chart) {
		t.Errorf("content: %s, %d bytes", got.Header.Get("Content-Type"), len(body))
	}

	// The agent saw the picture (attached) and its asset id (in the prompt).
	deadline := time.Now().Add(5 * time.Second)
	for {
		calls := model.Calls()
		if len(calls) >= 2 {
			for _, c := range calls {
				first := c.History[0]
				if !strings.Contains(first.Text, assetID) || !strings.Contains(first.Text, "attached image 1") {
					t.Errorf("prompt lacks the picture's asset id:\n%s", first.Text)
				}
				if len(first.Attachments) != 1 || first.Attachments[0].MIMEType != "image/png" {
					t.Errorf("attachments = %d", len(first.Attachments))
				}
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the agent never read the document")
		}
		time.Sleep(20 * time.Millisecond)
	}
}
