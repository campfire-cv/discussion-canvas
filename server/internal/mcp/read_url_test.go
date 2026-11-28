package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func newResearchSession(t *testing.T) (*canvas.Manager, *canvas.Engine, canvas.Topic) {
	t.Helper()
	ctx := context.Background()
	st := store.NewMem()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(ctx, st, "Read URL", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr.Register(eng)
	topic, err := eng.SetTopic(ctx, "Beagles", "Dog breed", "")
	if err != nil {
		t.Fatal(err)
	}
	return mgr, eng, topic
}

func hasTool(r *mcp.Registry, name string) bool {
	for _, tl := range r.Tools() {
		if tl.Name == name {
			return true
		}
	}
	return false
}

func TestReadURLOnlyOfferedWithExtractor(t *testing.T) {
	mgr, _, _ := newResearchSession(t)
	without := mcp.NewRegistry()
	mcp.RegisterCanvasTools(without, mcp.Deps{Engines: mgr, Searcher: research.NewMock()})
	if hasTool(without, "read_url") {
		t.Error("read_url registered without an Extractor")
	}
	with := mcp.NewRegistry()
	mcp.RegisterCanvasTools(with, mcp.Deps{Engines: mgr, Searcher: research.NewMock(), Extractor: research.NewMock()})
	if !hasTool(with, "read_url") {
		t.Error("read_url missing with an Extractor")
	}
}

// read_url against a fake Tavily /extract: request shape, stored findings,
// truncation, and failed URLs passed back to the model.
func TestReadURLToolWithTavily(t *testing.T) {
	ctx := context.Background()
	mgr, eng, topic := newResearchSession(t)
	long := strings.Repeat("b", 5000)
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/extract" || r.Header.Get("Authorization") != "Bearer k" {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[{"url":"https://en.wikipedia.org/wiki/Beagle","title":"Beagle","raw_content":"` + long + `","images":[]}],` +
			`"failed_results":[{"url":"https://gone.example/x","error":"Failed to fetch url"}],"response_time":0.5}`))
	}))
	defer srv.Close()

	tv := &research.Tavily{APIKey: "k", BaseURL: srv.URL, HTTP: srv.Client()}
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, Searcher: tv, Extractor: tv})

	raw, err := reg.Call(ctx, eng.Session().ID, "read_url", json.RawMessage(
		`{"urls":["https://en.wikipedia.org/wiki/Beagle","https://gone.example/x"],"topic_id":"`+topic.ID+`","focus":"lifespan"}`))
	if err != nil {
		t.Fatal(err)
	}
	if body["query"] != "lifespan" || body["chunks_per_source"] != float64(research.DefaultChunksPerSource) || body["format"] != "text" {
		t.Errorf("extract body = %v", body)
	}
	var out struct {
		Pages []struct {
			URL       string `json:"url"`
			Content   string `json:"content"`
			Truncated bool   `json:"truncated"`
		} `json:"pages"`
		Failed []research.FailedURL `json:"failed"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Pages) != 1 || len(out.Pages[0].Content) != 4000 || !out.Pages[0].Truncated {
		t.Fatalf("pages = %d, content %d, truncated %v", len(out.Pages), len(out.Pages[0].Content), out.Pages[0].Truncated)
	}
	if len(out.Failed) != 1 || out.Failed[0].URL != "https://gone.example/x" {
		t.Errorf("failed = %+v", out.Failed)
	}
	res := eng.Topics()[0].Research
	if len(res) != 1 || res[0].Query != "read_url: lifespan" || len(res[0].Snippet) != 2000 {
		t.Fatalf("stored = %+v", res)
	}
}

func TestReadURLRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	mgr, eng, topic := newResearchSession(t)
	ext := research.NewMock()
	ext.Err = research.ErrRateLimited // any call that reaches Tavily fails the test below
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, Searcher: research.NewMock(), Extractor: ext})
	for name, args := range map[string]string{
		"no urls":   `{"urls":[],"topic_id":"` + topic.ID + `"}`,
		"not http":  `{"urls":["ftp://x.org/a"],"topic_id":"` + topic.ID + `"}`,
		"too many":  `{"urls":["https://a.org","https://b.org","https://c.org","https://d.org","https://e.org","https://f.org"],"topic_id":"` + topic.ID + `"}`,
		"bad topic": `{"urls":["https://a.org"],"topic_id":"t_nope"}`,
	} {
		_, err := reg.Call(ctx, eng.Session().ID, "read_url", json.RawMessage(args))
		if err == nil || errors.Is(err, research.ErrRateLimited) {
			t.Errorf("%s: err = %v, want a validation error before any Tavily call", name, err)
		}
	}
	if n := len(eng.Topics()[0].Research); n != 0 {
		t.Errorf("stored %d findings from bad calls", n)
	}
}

func TestResearchToolPassesRecencyNewsDeep(t *testing.T) {
	ctx := context.Background()
	mgr, eng, topic := newResearchSession(t)
	m := research.NewMock()
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, Searcher: m})
	if _, err := reg.Call(ctx, eng.Session().ID, "research", json.RawMessage(
		`{"query":"dog adoption trends","topic_id":"`+topic.ID+`","recency":"month","news":true,"deep":true}`)); err != nil {
		t.Fatal(err)
	}
	if c := m.Calls(); len(c) != 1 || c[0].TimeRange != "month" || c[0].Topic != "news" || c[0].SearchDepth != "advanced" {
		t.Errorf("search request = %+v", c)
	}
	if _, err := reg.Call(ctx, eng.Session().ID, "research", json.RawMessage(
		`{"query":"x","topic_id":"`+topic.ID+`","recency":"decade"}`)); err == nil {
		t.Error("invalid recency accepted")
	}
}
