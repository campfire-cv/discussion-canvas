package infographic

import (
	"context"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
)

func TestSanitize(t *testing.T) {
	known := func(id string) bool { return id == "img_1" || id == "img_2" }
	tests := []struct {
		name     string
		in       string
		want     string
		wantUsed []string
		wantErr  bool
	}{
		{
			name: "keeps slot ids, drops urls and refs",
			in: "infographic list-grid-badge-card\ndata\n  lists\n    - label A\n      icon img_1\n" +
				"    - label B\n      icon ref:remote:svg:https://evil.example/x.svg\n" +
				"    - label C\n      illus data:image/svg+xml,<svg/>\n    - label D\n      icon img_2\n      icon img_1",
			want: "infographic list-grid-badge-card\ndata\n  lists\n    - label A\n      icon img_1\n" +
				"    - label B\n    - label C\n    - label D\n      icon img_2\n      icon img_1",
			wantUsed: []string{"img_1", "img_2"},
		},
		{
			name:     "dropped item opener hands its dash to the next field",
			in:       "infographic list-row-simple\ndata\n  lists\n    - icon https://x.test/a.svg\n      label A\n    - icon img_2\n      label B",
			want:     "infographic list-row-simple\ndata\n  lists\n    - label A\n    - icon img_2\n      label B",
			wantUsed: []string{"img_2"},
		},
		{name: "bad header", in: "data\n  title x", wantErr: true},
		{name: "template with spaces", in: "infographic list row\ndata", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, _, used, err := Sanitize(tt.in, known)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got != tt.want {
				t.Errorf("dsl =\n%s\nwant\n%s", got, tt.want)
			}
			if strings.Join(used, ",") != strings.Join(tt.wantUsed, ",") {
				t.Errorf("used = %v, want %v", used, tt.wantUsed)
			}
		})
	}
}

func TestPlanValidateKeepsReferencedIcons(t *testing.T) {
	p := Plan{
		DSL: "infographic sequence-steps-simple\ndata\n  sequences\n    - label B\n      icon img_2\n    - label A\n      icon img_1",
		Icons: []htmlgen.ImageSpec{
			{ID: "img_1", Prompt: "a dog"},
			{ID: "img_2", Prompt: "a cat", Format: "COLOR"},
			{ID: "img_3", Prompt: "unused"},
			{ID: "bad id", Prompt: "x"},
		},
	}
	tmpl, err := p.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if tmpl != "sequence-steps-simple" {
		t.Errorf("template = %q", tmpl)
	}
	if len(p.Icons) != 2 || p.Icons[0].ID != "img_2" || p.Icons[0].Format != "color" || p.Icons[1].Alt != "a dog" {
		t.Errorf("icons = %+v", p.Icons)
	}
}

func TestMockPlannerValid(t *testing.T) {
	p, err := MockPlanner{}.Plan(context.Background(), Request{Title: "Dogs", Prompt: "compare"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Validate(); err != nil || len(p.Icons) != 1 {
		t.Fatalf("validate: %v, icons %d", err, len(p.Icons))
	}
}
