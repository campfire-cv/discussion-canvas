package htmlsafe

import (
	"strings"
	"testing"
)

func TestSanitizeAndBind(t *testing.T) {
	bindings := []ImageBinding{
		{
			ID:         "img_poodle",
			AssetID:    "a_poodle1",
			ContentURL: "/api/sessions/s_1/assets/a_poodle1/content",
			Alt:        "Miniature Poodle",
			Status:     "generating",
		},
		{
			ID:         "img_frenchie",
			AssetID:    "a_french2",
			ContentURL: "/api/sessions/s_1/assets/a_french2/content",
			Alt:        "French Bulldog",
			Status:     "ready",
			Width:      320,
			Height:     240,
		},
	}

	tests := []struct {
		name        string
		raw         string
		wantContain []string
		wantExclude []string
		wantBound   []string
		wantErr     bool
	}{
		{
			name: "binds images and keeps semantic layout",
			raw: `<div class="dc-page dc-layout-split">
				<section class="dc-card">
					<img class="dc-hero" data-image-id="img_poodle" alt="Poodle icon">
					<h3>Poodle</h3>
				</section>
				<section class="dc-card">
					<img src="image:img_frenchie">
					<h3>French Bulldog</h3>
				</section>
			</div>`,
			wantContain: []string{
				`class="dc-page dc-layout-split"`,
				`data-image-id="img_poodle"`,
				`data-asset-id="a_poodle1"`,
				`data-status="generating"`,
				`src="/api/sessions/s_1/assets/a_poodle1/content"`,
				`alt="Poodle icon"`,
				`data-image-id="img_frenchie"`,
				`data-status="ready"`,
				`width="320"`,
				`height="240"`,
			},
			wantBound: []string{"img_poodle", "img_frenchie"},
		},
		{
			name: "strips scripts styles inline svg event handlers and external images",
			raw: `<div onclick="alert(1)" style="color:red">
				<script>evil()</script>
				<style>body{display:none}</style>
				<svg><circle r="10"/></svg>
				<img src="https://evil.example/x.png" onerror="alert(2)">
				<img data-image-id="img_poodle" onerror="alert(3)">
				<p>Safe text</p>
			</div>`,
			wantContain: []string{
				`<div class="dc-page">`,
				`data-image-id="img_poodle"`,
				`<p>Safe text</p>`,
			},
			wantExclude: []string{
				"script", "evil()", "style=", "<style", "<svg", "onclick", "onerror", "evil.example",
			},
			wantBound: []string{"img_poodle"},
		},
		{
			name: "wraps multiple siblings in single root div",
			raw:  `<header><h1>Title</h1></header><section><p>Body</p></section>`,
			wantContain: []string{
				`<div class="dc-page"><header><h1>Title</h1></header><section><p>Body</p></section></div>`,
			},
		},
		{
			name:    "rejects empty input",
			raw:     "   ",
			wantErr: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, bound, err := SanitizeAndBind(tc.raw, bindings)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got %q", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if !strings.HasPrefix(got, "<div") || !strings.HasSuffix(got, "</div>") {
				t.Fatalf("expected single root <div>, got %q", got)
			}
			for _, w := range tc.wantContain {
				if !strings.Contains(got, w) {
					t.Errorf("expected output to contain %q\ngot: %s", w, got)
				}
			}
			for _, x := range tc.wantExclude {
				if strings.Contains(got, x) {
					t.Errorf("expected output NOT to contain %q\ngot: %s", x, got)
				}
			}
			if len(bound) != len(tc.wantBound) {
				t.Fatalf("bound=%v, want %v", bound, tc.wantBound)
			}
			for i := range bound {
				if bound[i] != tc.wantBound[i] {
					t.Errorf("bound[%d]=%q, want %q", i, bound[i], tc.wantBound[i])
				}
			}
		})
	}
}

func TestUpdateImageStatus(t *testing.T) {
	in := `<div class="dc-page"><img class="dc-img" data-image-id="img_1" data-asset-id="a_1" data-status="generating" src="/api/sessions/s_1/assets/a_1/content" alt="Dog"/></div>`
	out, err := UpdateImageStatus(in, "img_1", "ready", 400, 300)
	if err != nil {
		t.Fatalf("UpdateImageStatus: %v", err)
	}
	for _, want := range []string{`data-status="ready"`, `width="400"`, `height="300"`} {
		if !strings.Contains(out, want) {
			t.Errorf("expected %q in %s", want, out)
		}
	}
}
