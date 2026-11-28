package svgsafe_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/svggen"
	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
)

func TestSanitizeValidAndDimensions(t *testing.T) {
	tests := []struct {
		name   string
		svg    string
		wantW  int
		wantH  int
		checks []string
	}{
		{
			name:   "explicit width and height",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" width="120" height="80" viewBox="0 0 120 80"><rect x="10" y="10" width="84" height="12"/></svg>`,
			wantW:  120,
			wantH:  80,
			checks: []string{`xmlns="http://www.w3.org/2000/svg"`, `<rect`, `width="84"`},
		},
		{
			name:   "viewBox fallback when width is percentage",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" width="100%" viewBox="0 0 640 360"><circle cx="50" cy="50" r="20"/></svg>`,
			wantW:  640,
			wantH:  360,
			checks: []string{`<circle`, `r="20"`},
		},
		{
			name:   "px units",
			svg:    `<svg width="300px" height="150px"><text x="10" y="20">Hello</text></svg>`,
			wantW:  300,
			wantH:  150,
			checks: []string{`xmlns="http://www.w3.org/2000/svg"`, `Hello`},
		},
		{
			name:   "local fragment href preserved",
			svg:    `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 100 100"><defs><rect id="r" width="10" height="10"/></defs><use xlink:href="#r"/></svg>`,
			wantW:  100,
			wantH:  100,
			checks: []string{`href="#r"`},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, info, err := svgsafe.Sanitize([]byte(tt.svg))
			if err != nil {
				t.Fatalf("Sanitize error = %v", err)
			}
			if info.Width != tt.wantW || info.Height != tt.wantH {
				t.Errorf("dims = %dx%d, want %dx%d", info.Width, info.Height, tt.wantW, tt.wantH)
			}
			if len(info.SHA256) != 64 {
				t.Errorf("sha256 = %q, want 64 hex chars", info.SHA256)
			}
			if err := svggen.CheckSafe(out); err != nil {
				t.Fatalf("CheckSafe failed on sanitized output: %v\n%s", err, out)
			}
			for _, c := range tt.checks {
				if !strings.Contains(string(out), c) {
					t.Errorf("sanitized SVG missing %q:\n%s", c, out)
				}
			}
		})
	}
}

func TestSanitizeNeutralizesMalicious(t *testing.T) {
	tests := []struct {
		name      string
		svg       string
		forbidden []string
	}{
		{
			name:      "script element",
			svg:       `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><script>alert(1)</script><rect width="10" height="10"/></svg>`,
			forbidden: []string{"<script", "alert(1)"},
		},
		{
			name:      "foreignObject element",
			svg:       `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><foreignObject><div xmlns="http://www.w3.org/1999/xhtml">hi</div></foreignObject><rect width="10" height="10"/></svg>`,
			forbidden: []string{"foreignObject", "<div"},
		},
		{
			name:      "on* handlers",
			svg:       `<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)" width="100" height="100"><rect onclick="evil()" width="10" height="10"/></svg>`,
			forbidden: []string{"onload", "onclick", "alert(1)", "evil()"},
		},
		{
			name:      "external href and xlink:href",
			svg:       `<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" width="100" height="100"><a href="https://evil.example"><image xlink:href="https://evil.example/x.png"/></a></svg>`,
			forbidden: []string{"evil.example"},
		},
		{
			name:      "javascript and unsafe data URLs",
			svg:       `<svg xmlns="http://www.w3.org/2000/svg" width="100" height="100"><a href="javascript:alert(1)" data-x="data:text/html;base64,PHNjcmlwdD5hbGVydCgxKTwvc2NyaXB0Pg=="><rect width="10" height="10"/></a></svg>`,
			forbidden: []string{"javascript:", "data:text/html"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, _, err := svgsafe.Sanitize([]byte(tt.svg))
			if err != nil {
				t.Fatalf("Sanitize error = %v", err)
			}
			if err := svggen.CheckSafe(out); err != nil {
				t.Fatalf("CheckSafe failed: %v\n%s", err, out)
			}
			for _, f := range tt.forbidden {
				if strings.Contains(strings.ToLower(string(out)), strings.ToLower(f)) {
					t.Errorf("sanitized SVG still contains %q:\n%s", f, out)
				}
			}
		})
	}
}

func TestSanitizeRejectsInvalidAndXXEAndOversize(t *testing.T) {
	tests := []struct {
		name    string
		svg     []byte
		limit   int64
		wantErr error
	}{
		{
			name:    "empty",
			svg:     []byte(""),
			limit:   1024,
			wantErr: svgsafe.ErrInvalidSVG,
		},
		{
			name:    "not svg root",
			svg:     []byte(`<html><body>hi</body></html>`),
			limit:   1024,
			wantErr: svgsafe.ErrInvalidSVG,
		},
		{
			name:    "multiple roots",
			svg:     []byte(`<svg xmlns="http://www.w3.org/2000/svg"></svg><svg xmlns="http://www.w3.org/2000/svg"></svg>`),
			limit:   1024,
			wantErr: svgsafe.ErrInvalidSVG,
		},
		{
			name:    "xxe entity",
			svg:     []byte(`<!DOCTYPE svg [<!ENTITY xxe SYSTEM "file:///etc/passwd">]><svg xmlns="http://www.w3.org/2000/svg"><text>&xxe;</text></svg>`),
			limit:   1024,
			wantErr: svgsafe.ErrUnsafeInput,
		},
		{
			name:    "oversize",
			svg:     bytes.Repeat([]byte("a"), 200),
			limit:   100,
			wantErr: svgsafe.ErrTooLarge,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := svgsafe.SanitizeWithLimit(tt.svg, tt.limit)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
		})
	}
}
