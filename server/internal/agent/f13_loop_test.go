package agent_test

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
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

func TestUnsupportedSVGRequestReachesModelAndCanBeRetried(t *testing.T) {
	ctx := t.Context()
	st := store.NewMem()
	eng, err := canvas.CreateSession(ctx, st, "Illustration", nil)
	if err != nil {
		t.Fatal(err)
	}
	topic, err := eng.SetTopic(ctx, "Lighthouses", "Coastal navigation", "")
	if err != nil {
		t.Fatal(err)
	}
	mgr := canvas.NewManager(st)
	mgr.Register(eng)

	const designBrief = "Include several views with annotations and a decorative border."
	providerCalls := 0
	f13 := &svggen.F13{APIKey: "test-key", HTTP: &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			providerCalls++
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			if providerCalls == 1 {
				if !bytes.Contains(body, []byte(designBrief)) {
					t.Error("first request did not include the design brief")
				}
				return &http.Response{
					StatusCode: http.StatusUnprocessableEntity,
					Body:       io.NopCloser(strings.NewReader(`{"error":{"code":"unsupported_request"}}`)),
				}, nil
			}
			if bytes.Contains(body, []byte(designBrief)) || !bytes.Contains(body, []byte("A lighthouse in side profile.")) {
				t.Errorf("expected a rewritten prompt without the design brief, got %s", body)
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Body:       io.NopCloser(strings.NewReader(`{"choices":[{"message":{"content":"<svg xmlns=\"http://www.w3.org/2000/svg\" viewBox=\"0 0 20 40\"><rect width=\"10\" height=\"30\"/></svg>"}}]}`)),
			}, nil
		}),
	}}
	reg := mcp.NewRegistry()
	blobs := blob.NewMemStore()
	blobs.BaseURL = "/api/"
	mcp.RegisterCanvasTools(reg, mcp.Deps{Engines: mgr, SVGGenerator: f13, Blobs: blobs, Assets: st})

	modelCalls := 0
	model, err := agent.NewGemini(ctx, agent.GeminiOptions{
		APIKey: "test-key",
		HTTPClient: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			modelCalls++
			var reply string
			switch modelCalls {
			case 1:
				reply = fmt.Sprintf(`{"functionCall":{"id":"svg-1","name":"generate_svg","args":{"topic_id":%q,"title":"Lighthouse","prompt":"Draw an annotated plate about lighthouses.","design_brief":%q}}}`, topic.ID, designBrief)
			case 2:
				body, err := io.ReadAll(r.Body)
				if err != nil {
					return nil, err
				}
				if !bytes.Contains(body, []byte(`"error_code":"unsupported_request"`)) || !bytes.Contains(body, []byte("Retry generate_svg once with a simpler prompt")) {
					t.Errorf("Gemini did not receive the coded recovery message: %s", body)
				}
				sid := eng.Session().ID
				assets, _, err := st.ListAssets(r.Context(), sid, "", 10, "")
				if err != nil || len(assets) != 0 || len(eng.Snapshot().Visualizations) != 0 {
					t.Errorf("rejected call must leave the canvas empty, got assets %v and error %v", assets, err)
				}
				reply = fmt.Sprintf(`{"functionCall":{"id":"svg-2","name":"generate_svg","args":{"topic_id":%q,"title":"Lighthouse","prompt":"A lighthouse in side profile."}}}`, topic.ID)
			default:
				reply = `{"text":""}`
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"candidates":[{"content":{"role":"model","parts":[` + reply + `]}}]}`)),
			}, nil
		})},
	})
	if err != nil {
		t.Fatal(err)
	}
	loop := agent.NewLoop(ctx, eng, model, reg, agent.Config{Clock: agent.NewFakeClock(time.Time{})})
	t.Cleanup(loop.Close)
	seg, err := eng.AppendTranscript(ctx, canvas.TranscriptSegment{Text: "Show a lighthouse", Final: true})
	if err != nil {
		t.Fatal(err)
	}
	loop.OnSegment(seg)
	if err := loop.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	if vizs := eng.Snapshot().Visualizations; providerCalls != 2 || len(vizs) != 1 || vizs[0].Kind != canvas.KindSVG {
		t.Fatalf("expected two provider calls and one SVG visualization, got %d calls and %+v", providerCalls, vizs)
	}
}
