package mcp_test

import (
	"context"
	"encoding/json"
	"slices"
	"sync"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
)

func titleHarness(t *testing.T) (*mcp.Registry, *canvas.Engine) {
	t.Helper()
	st := store.NewMem()
	mgr := canvas.NewManager(st)
	eng, err := canvas.CreateSession(context.Background(), st, "Topic titles", nil)
	if err != nil {
		t.Fatal(err)
	}
	mgr.Register(eng)
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, Searcher: research.NewMock(), Extractor: research.NewMock()})
	return reg, eng
}

func TestResearchByTopicTitleCreatesThenReuses(t *testing.T) {
	ctx := context.Background()
	reg, eng := titleHarness(t)
	sid := eng.Session().ID

	raw, err := reg.Call(ctx, sid, "research", json.RawMessage(`{"query":"beagle lifespan","topic":"Beagles"}`))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		TopicID  string            `json:"topic_id"`
		Created  bool              `json:"topic_created"`
		Findings []json.RawMessage `json:"findings"`
	}
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	topics := eng.Topics()
	if len(topics) != 1 || topics[0].Title != "Beagles" || out.TopicID != topics[0].ID || !out.Created {
		t.Fatalf("topics %+v, out %+v", topics, out)
	}
	if topics[0].Status != canvas.TopicActive || len(topics[0].Research) == 0 {
		t.Errorf("new topic should be active with the findings: %+v", topics[0])
	}

	raw, err = reg.Call(ctx, sid, "read_url", json.RawMessage(`{"urls":["https://a.org/beagle"],"topic":" beagles "}`))
	if err != nil {
		t.Fatal(err)
	}
	out = struct {
		TopicID  string            `json:"topic_id"`
		Created  bool              `json:"topic_created"`
		Findings []json.RawMessage `json:"findings"`
	}{}
	_ = json.Unmarshal(raw, &out)
	if n := len(eng.Topics()); n != 1 || out.TopicID != topics[0].ID || out.Created {
		t.Errorf("same title should reuse the topic: %d topics, out %+v", n, out)
	}

	if _, err := reg.Call(ctx, sid, "research", json.RawMessage(`{"query":"x"}`)); err == nil {
		t.Error("no topic_id and no topic accepted")
	}
}

func TestParallelCallsShareNewTopic(t *testing.T) {
	ctx := context.Background()
	reg, eng := titleHarness(t)
	var wg sync.WaitGroup
	for range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := reg.Call(ctx, eng.Session().ID, "research", json.RawMessage(`{"query":"q","topic":"Dog breeds"}`)); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	if n := len(eng.Topics()); n != 1 {
		t.Errorf("parallel calls created %d topics, want 1", n)
	}
}

func TestTopicTitleSchemas(t *testing.T) {
	reg, _ := titleHarness(t)
	for _, tool := range reg.Tools() {
		var s struct {
			Required   []string       `json:"required"`
			Properties map[string]any `json:"properties"`
		}
		if err := json.Unmarshal(tool.InputSchema, &s); err != nil {
			t.Fatal(tool.Name, err)
		}
		_, hasTopicID := s.Properties["topic_id"]
		_, hasTopic := s.Properties["topic"]
		switch tool.Name {
		case "research", "read_url", "create_viz", "generate_svg", "start_page", "generate_html":
			if !hasTopic || slices.Contains(s.Required, "topic_id") {
				t.Errorf("%s: topic %v, required %v", tool.Name, hasTopic, s.Required)
			}
		case "get_topic_context":
			if hasTopic || !hasTopicID {
				t.Errorf("%s should stay id-only", tool.Name)
			}
		}
	}
}
