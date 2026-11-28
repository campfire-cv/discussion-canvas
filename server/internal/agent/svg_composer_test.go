package agent_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/yoavschneider/discussion-canvas/server/internal/agent"
	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/canvas"
	"github.com/yoavschneider/discussion-canvas/server/internal/mcp"
	"github.com/yoavschneider/discussion-canvas/server/internal/store"
	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
)

func TestSVGComposerStoresOneIllustratedComparison(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	plan := agent.Response{ToolCalls: []agent.ToolCall{{
		Name: "compose_comparison",
		Args: json.RawMessage(`{
			"columns": ["Recognizable trait"],
			"rows": [
				{"subject":"Beagle","values":["Floppy ears"],"icon_prompt":"A Beagle in side profile"},
				{"subject":"Corgi","values":["Short legs"],"icon_prompt":"A Corgi in side profile"},
				{"subject":"Poodle","values":["Curly coat"],"icon_prompt":"A Poodle in side profile"}
			]
		}`),
	}}}
	// The second call fails a draw; new icon prompts so it doesn't reuse the cached icons.
	retry := agent.Response{ToolCalls: []agent.ToolCall{{
		Name: "compose_comparison",
		Args: json.RawMessage(strings.ReplaceAll(string(plan.ToolCalls[0].Args), "in side profile", "facing left")),
	}}}
	model := agent.NewScripted(plan, retry)
	type drawingRequest struct {
		prompt   string
		started  time.Time
		response chan *http.Response
		canceled <-chan struct{}
	}
	started := make(chan drawingRequest, 3)
	draw := &svggen.F13{APIKey: "test-key", MaxRetries: -1, HTTP: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		start := time.Now()
		defer r.Body.Close()
		var request struct{ Messages []struct{ Content string } }
		if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
			return nil, err
		}
		if len(request.Messages) != 1 {
			return nil, fmt.Errorf("expected one message per drawing")
		}
		call := drawingRequest{
			prompt: request.Messages[0].Content, started: start,
			response: make(chan *http.Response, 1), canceled: r.Context().Done(),
		}
		select {
		case started <- call:
		case <-call.canceled:
			return nil, r.Context().Err()
		}
		select {
		case response := <-call.response:
			return response, nil
		case <-call.canceled:
			return nil, r.Context().Err()
		}
	})}}
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Illustrated comparison", nil)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := eng.SetTopic(ctx, "Dog breeds", "Compare visible traits", "")
	if err != nil {
		t.Fatal(err)
	}
	sid := eng.Session().ID
	mgr := canvas.NewManager(st)
	mgr.Register(eng)
	blobs := blob.NewMemStore()
	blobs.BaseURL = "/api/"
	reg := mcp.NewRegistry()
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, SVGGenerator: agent.NewSVGComposer(model, draw), Blobs: blobs, Assets: st})
	args := json.RawMessage(fmt.Sprintf(`{"topic_id":%q,"title":"Three dog breeds","prompt":"Compare the breeds and illustrate each one."}`, topic.ID))
	type toolResult struct {
		raw json.RawMessage
		err error
	}
	callComparison := func() (<-chan toolResult, []drawingRequest) {
		t.Helper()
		done := make(chan toolResult, 1)
		go func() {
			raw, err := reg.Call(ctx, sid, "generate_svg", args)
			done <- toolResult{raw: raw, err: err}
		}()
		// Wait for every request to start before answering any of them. Serial drawing would time out.
		var calls []drawingRequest
		for len(calls) < 3 {
			select {
			case call := <-started:
				calls = append(calls, call)
			case result := <-done:
				t.Fatalf("comparison finished after only %d draws had started: %v", len(calls), result.err)
			case <-ctx.Done():
				t.Fatalf("only %d draws overlapped: %v", len(calls), ctx.Err())
			}
		}
		return done, calls
	}
	done, calls := callComparison()
	byPrompt := make(map[string]drawingRequest)
	for _, call := range calls {
		byPrompt[call.prompt] = call
	}
	slices.SortFunc(calls, func(a, b drawingRequest) int { return a.started.Compare(b.started) })
	for i := 1; i < len(calls); i++ {
		if gap := calls[i].started.Sub(calls[i-1].started); gap < 500*time.Millisecond {
			t.Fatalf("Espresso requests started too close together: %s", gap)
		}
	}
	subjects := []string{"Beagle", "Corgi", "Poodle"}
	colors := []string{"red", "orange", "gray"}
	for i := len(subjects) - 1; i >= 0; i-- {
		call, ok := byPrompt["A "+subjects[i]+" in side profile"]
		if !ok {
			t.Fatalf("missing Espresso prompt for %s", subjects[i])
		}
		drawing := fmt.Sprintf(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 20"><style>text{display:none}</style><defs><linearGradient id="paint"><stop offset="0" stop-color="%s"/></linearGradient></defs><rect width="40" height="20" fill="url(#paint)"/></svg>`, colors[i])
		body := fmt.Sprintf(`{"choices":[{"message":{"content":%q}}]}`, drawing)
		call.response <- &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body))}
		<-call.canceled
	}
	result := <-done
	if result.err != nil {
		t.Fatal(result.err)
	}
	if calls := model.Calls(); len(calls) != 1 || !strings.Contains(calls[0].System, "compose_comparison") || strings.Contains(calls[0].History[0].Text, sid) {
		t.Fatal("expected one composition planning call with the planner prompt and no session id")
	}
	var out struct {
		AssetID string `json:"asset_id"`
		VizID   string `json:"viz_id"`
	}
	if err := json.Unmarshal(result.raw, &out); err != nil {
		t.Fatal(err)
	}
	rc, _, err := blobs.Get(ctx, blob.AssetKey(sid, out.AssetID))
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	svg, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if err := svggen.CheckSafe(svg); err != nil {
		t.Fatal(err)
	}
	markup := string(svg)
	if strings.Count(markup, "<svg ") != 4 || strings.Contains(markup, "<style>") {
		t.Fatal("expected a table with three nested drawings and isolated styles")
	}
	for i, trait := range []string{"Floppy ears", "Short legs", "Curly coat"} {
		id := fmt.Sprintf("comparison-icon-%d-paint", i)
		if !strings.Contains(markup, `id="`+id+`"><stop offset="0" stop-color="`+colors[i]+`"`) || !strings.Contains(markup, "url(#"+id+")") || !strings.Contains(markup, ">"+trait+"</text>") {
			t.Errorf("missing trait or namespaced drawing for row %d", i)
		}
	}

	done, calls = callComparison()
	for _, call := range calls {
		if call.prompt == "A Corgi facing left" {
			call.response <- &http.Response{
				StatusCode: http.StatusBadGateway,
				Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"generation_failed"}}`)),
			}
			break
		}
	}
	select {
	case result = <-done:
		var failure *svggen.ProviderError
		if !errors.As(result.err, &failure) || failure.StatusCode != http.StatusBadGateway {
			t.Fatalf("expected the original provider failure, got %v", result.err)
		}
	case <-ctx.Done():
		t.Fatal("failed draw did not cancel requests awaiting replies")
	}
	assets, _, err := st.ListAssets(ctx, sid, "", 10, "")
	vizs := eng.Snapshot().Visualizations
	if err != nil || len(assets) != 1 || len(vizs) != 1 || vizs[0].ID != out.VizID {
		t.Fatalf("expected just the completed comparison, got %d assets, %d visualizations, %v", len(assets), len(vizs), err)
	}
}
