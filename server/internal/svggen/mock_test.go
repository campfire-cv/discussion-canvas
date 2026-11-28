package svggen

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/blob"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

var breedWeights = []Point{
	{"Labrador Retriever", 30}, {"Border Collie", 17}, {"French Bulldog", 10.5}, {"Standard Poodle", 26},
}

func TestMockGenerate(t *testing.T) {
	findings := research.DefaultFixtures()["dog breed"]
	tests := []struct {
		name     string
		req      Request
		wantErr  error
		wantName string
		contains []string
	}{
		{name: "auto chart", req: Request{Title: "Dog breed weights", Unit: "kg", Series: breedWeights, Findings: findings},
			wantName: "dog-breed-weights.svg", contains: []string{"Labrador Retriever", "30 kg", "<rect", "akc.org"}},
		{name: "auto card", req: Request{Title: "Choosing a dog", Prompt: "family dog", Findings: findings},
			wantName: "choosing-a-dog.svg", contains: []string{"Labrador Retriever: size", "family dog", "Sources:"}},
		{name: "card no research", req: Request{Title: "Empty"}, wantName: "empty.svg", contains: []string{"No research yet."}},
		{name: "diagram steps", req: Request{Title: "Adoption process", Style: StyleDiagram, Steps: []string{"Apply", "Home visit", "Adopt"}},
			wantName: "adoption-process.svg", contains: []string{"Home visit", `marker-end="url(#arrow)"`}},
		{name: "diagram from findings", req: Request{Title: "Flow", Style: StyleDiagram, Findings: findings[:2]},
			wantName: "flow.svg", contains: []string{"Border Collie breed profile"}},
		{name: "escapes text", req: Request{Title: `<script>alert("x")</script> & co`},
			wantName: "script-alert-x-script-co.svg", contains: []string{"&lt;script&gt;", "&amp; co"}},
		{name: "no title", req: Request{}, wantErr: ErrEmptyTitle},
		{name: "chart no data", req: Request{Title: "x", Style: StyleChart}, wantErr: ErrNoData},
		{name: "diagram no steps", req: Request{Title: "x", Style: StyleDiagram}, wantErr: ErrNoSteps},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			res, err := NewMock().Generate(context.Background(), tt.req)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			if err := CheckSafe(res.SVG); err != nil {
				t.Fatalf("generated SVG not safe: %v\n%s", err, res.SVG)
			}
			if res.Name != tt.wantName {
				t.Errorf("Name = %q, want %q", res.Name, tt.wantName)
			}
			if res.Width != 640 || res.Height <= 0 || res.Alt == "" {
				t.Errorf("bad metadata: %dx%d alt=%q", res.Width, res.Height, res.Alt)
			}
			if len(res.Sources) != len(tt.req.Findings) {
				t.Errorf("Sources len %d, want %d", len(res.Sources), len(tt.req.Findings))
			}
			for _, s := range tt.contains {
				if !bytes.Contains(res.SVG, []byte(s)) {
					t.Errorf("SVG missing %q", s)
				}
			}
			if os.Getenv("SVGGEN_DUMP") != "" { // SVGGEN_DUMP=1 go test → eyeball output in testdata/out
				dir := filepath.Join("testdata", "out")
				_ = os.MkdirAll(dir, 0o755)
				_ = os.WriteFile(filepath.Join(dir, res.Name), res.SVG, 0o644)
			}
		})
	}
}

func TestMockDeterministic(t *testing.T) {
	req := Request{Title: "Dog breed weights", Series: breedWeights}
	a, _ := NewMock().Generate(context.Background(), req)
	b, _ := NewMock().Generate(context.Background(), req)
	if !bytes.Equal(a.SVG, b.SVG) {
		t.Fatal("same request produced different SVG")
	}
}

func TestMockErrInjectionAndCalls(t *testing.T) {
	m := NewMock()
	m.Err = errors.New("llm down")
	if _, err := m.Generate(context.Background(), Request{Title: "x"}); err == nil || err.Error() != "llm down" {
		t.Fatalf("err = %v", err)
	}
	if len(m.Calls()) != 1 {
		t.Fatal("call not recorded")
	}
}

func TestCheckSafe(t *testing.T) {
	tests := []struct {
		name string
		svg  string
		ok   bool
	}{
		{"plain", `<svg xmlns="http://www.w3.org/2000/svg"><rect/></svg>`, true},
		{"local href", `<svg xmlns="http://www.w3.org/2000/svg"><use href="#a"/></svg>`, true},
		{"script", `<svg><script>alert(1)</script></svg>`, false},
		{"onload", `<svg onload="alert(1)"></svg>`, false},
		{"foreignObject", `<svg><foreignObject/></svg>`, false},
		{"external href", `<svg xmlns:xlink="http://www.w3.org/1999/xlink"><image xlink:href="https://evil.example/x.png"/></svg>`, false},
		{"not svg root", `<html></html>`, false},
		{"malformed", `<svg><rect></svg>`, false},
		{"empty", ``, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckSafe([]byte(tt.svg))
			if (err == nil) != tt.ok {
				t.Fatalf("CheckSafe = %v, want ok=%v", err, tt.ok)
			}
			if err != nil && !errors.Is(err, ErrUnsafe) {
				t.Fatalf("error not wrapping ErrUnsafe: %v", err)
			}
		})
	}
}

// TestPipeline shows the intended F13 flow with all mocks:
// research → generate SVG → store bytes → SvgData fields.
func TestPipeline(t *testing.T) {
	ctx := context.Background()
	searcher := research.NewMock()
	gen := NewMock()
	store := blob.NewMemStore()
	store.BaseURL = "/api/"

	found, err := searcher.Search(ctx, research.SearchRequest{Query: "dog breed comparison", MaxResults: 4})
	if err != nil {
		t.Fatal(err)
	}
	res, err := gen.Generate(ctx, Request{
		SessionID: "s_test", TopicID: "t_dogs", Title: "Dog breed weights", Unit: "kg",
		Series: breedWeights, Findings: found.Findings,
	})
	if err != nil {
		t.Fatal(err)
	}
	key := blob.AssetKey("s_test", "a_123")
	if err := store.Put(ctx, key, bytes.NewReader(res.SVG), "image/svg+xml"); err != nil {
		t.Fatal(err)
	}
	url, _ := store.URL(ctx, key)
	if url != "/api/sessions/s_test/assets/a_123.svg" {
		t.Errorf("url = %q", url)
	}
	rc, ct, err := store.Get(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, _ := io.ReadAll(rc)
	if ct != "image/svg+xml" || !bytes.Equal(got, res.SVG) {
		t.Fatal("stored bytes/content type mismatch")
	}
	if len(res.Sources) != 4 || !strings.Contains(res.Sources[0], "akc.org") {
		t.Errorf("sources not carried through: %v", res.Sources)
	}
}
