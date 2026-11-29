package svggen

import (
	"context"
	"fmt"
	"hash/fnv"
	"html"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Mock renders simple, deterministic SVGs from templates: the same Request
// always yields byte-identical output, so tests can compare goldens.
type Mock struct {
	// Err, when non-nil, is returned from every Generate call.
	Err error

	mu    sync.Mutex
	calls []Request
}

var _ Generator = (*Mock)(nil)

func NewMock() *Mock { return &Mock{} }

// Calls returns a copy of every request seen.
func (m *Mock) Calls() []Request {
	m.mu.Lock()
	defer m.mu.Unlock()
	return slices.Clone(m.calls)
}

func (m *Mock) Generate(ctx context.Context, req Request) (Result, error) {
	m.mu.Lock()
	m.calls = append(m.calls, req)
	m.mu.Unlock()

	if err := ctx.Err(); err != nil {
		return Result{}, fmt.Errorf("svggen mock: %w", err)
	}
	if m.Err != nil {
		return Result{}, m.Err
	}
	if err := req.Validate(); err != nil {
		return Result{}, err
	}
	if req.Width <= 0 {
		req.Width = 640
	}

	style := req.Style
	if style == StyleAuto {
		style = StyleCard
		if len(req.Series) > 0 {
			style = StyleChart
		}
	}

	var body string
	var h int
	var alt string
	switch style {
	case StyleChart:
		body, h, alt = renderChart(req)
	case StyleDiagram:
		body, h, alt = renderDiagram(req)
	default:
		body, h, alt = renderCard(req)
	}
	if req.Height > 0 {
		h = req.Height
	}

	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %d %d" width="%d" height="%d" role="img" aria-labelledby="t d">`,
		req.Width, h, req.Width, h)
	fmt.Fprintf(&b, `<title id="t">%s</title><desc id="d">%s</desc>`, esc(req.Title), esc(alt))
	fmt.Fprintf(&b, `<rect width="100%%" height="100%%" rx="20" fill="#ffffff" stroke="#e2e2e2"/>`)
	fmt.Fprintf(&b, `<g font-family="system-ui, sans-serif">`)
	b.WriteString(body)
	b.WriteString(`</g></svg>`)

	sources := make([]string, 0, len(req.Findings))
	for _, f := range req.Findings {
		sources = append(sources, f.URL)
	}
	return Result{
		SVG:     []byte(b.String()),
		Name:    slug(req.Title) + ".svg",
		Width:   req.Width,
		Height:  h,
		Alt:     alt,
		Sources: sources,
	}, nil
}

const pad = 24

func renderChart(r Request) (string, int, string) {
	var b strings.Builder
	header(&b, r.Title, r.Prompt)
	maxV := 0.0
	for _, p := range r.Series {
		maxV = max(maxV, p.Value)
	}
	if maxV == 0 {
		maxV = 1
	}
	const labelW, rowH, top = 140, 32, 76
	barMax := float64(r.Width - 2*pad - labelW - 70)
	color := accent(r.Title)
	for i, p := range r.Series {
		y := top + i*rowH
		w := max(p.Value/maxV*barMax, 2)
		fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="13" fill="#333" text-anchor="end">%s</text>`,
			pad+labelW-8, y+16, esc(truncate(p.Label, 20)))
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%s" height="20" rx="3" fill="%s"/>`,
			pad+labelW, y+2, num(w), color)
		fmt.Fprintf(&b, `<text x="%s" y="%d" font-size="12" fill="#555">%s</text>`,
			num(float64(pad+labelW)+w+6), y+16, esc(num(p.Value)+unitSuffix(r.Unit)))
	}
	h := top + len(r.Series)*rowH + pad
	h = footer(&b, r, h)
	labels := make([]string, len(r.Series))
	for i, p := range r.Series {
		labels[i] = p.Label + " " + num(p.Value) + unitSuffix(r.Unit)
	}
	return b.String(), h, fmt.Sprintf("Bar chart of %s: %s.", r.Title, strings.Join(labels, ", "))
}

func renderCard(r Request) (string, int, string) {
	var b strings.Builder
	header(&b, r.Title, r.Prompt)
	y := 84
	n := min(len(r.Findings), 4)
	for _, f := range r.Findings[:n] {
		fmt.Fprintf(&b, `<circle cx="%d" cy="%d" r="4" fill="%s"/>`, pad+4, y-4, accent(r.Title))
		fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="14" font-weight="600" fill="#222">%s</text>`,
			pad+16, y, esc(truncate(f.Title, 70)))
		fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="12" fill="#555">%s</text>`,
			pad+16, y+18, esc(truncate(f.Snippet, 90)))
		y += 48
	}
	if n == 0 {
		fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="13" fill="#888">No research yet.</text>`, pad, y)
		y += 24
	}
	h := footer(&b, r, y)
	return b.String(), h, fmt.Sprintf("Summary card for %s with %d key findings.", r.Title, n)
}

func renderDiagram(r Request) (string, int, string) {
	steps := r.Steps
	if len(steps) == 0 {
		for _, f := range r.Findings {
			steps = append(steps, f.Title)
		}
	}
	steps = steps[:min(len(steps), 6)]
	var b strings.Builder
	header(&b, r.Title, r.Prompt)
	b.WriteString(`<defs><marker id="arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="8" markerHeight="8" orient="auto"><path d="M0,0 L10,5 L0,10 z" fill="#888"/></marker></defs>`)
	const boxH, gap, top = 40, 24, 76
	boxW := r.Width - 2*pad
	color := accent(r.Title)
	for i, s := range steps {
		y := top + i*(boxH+gap)
		fmt.Fprintf(&b, `<rect x="%d" y="%d" width="%d" height="%d" rx="8" fill="%s" fill-opacity="0.12" stroke="%s"/>`,
			pad, y, boxW, boxH, color, color)
		fmt.Fprintf(&b, `<text x="%d" y="%d" font-size="13" fill="#222" text-anchor="middle">%s</text>`,
			r.Width/2, y+25, esc(truncate(s, 70)))
		if i < len(steps)-1 {
			fmt.Fprintf(&b, `<line x1="%d" y1="%d" x2="%d" y2="%d" stroke="#888" marker-end="url(#arrow)"/>`,
				r.Width/2, y+boxH, r.Width/2, y+boxH+gap-2)
		}
	}
	h := top + len(steps)*(boxH+gap) - gap + pad
	h = footer(&b, r, h)
	return b.String(), h, fmt.Sprintf("Flow diagram of %s: %s.", r.Title, strings.Join(steps, " → "))
}

func header(b *strings.Builder, title, prompt string) {
	fmt.Fprintf(b, `<text x="%d" y="%d" font-size="20" font-weight="700" fill="#111">%s</text>`, pad, 40, esc(truncate(title, 60)))
	if prompt != "" {
		fmt.Fprintf(b, `<text x="%d" y="%d" font-size="12" fill="#777">%s</text>`, pad, 60, esc(truncate(prompt, 90)))
	}
}

// footer lists up to three source hosts and returns the final height.
func footer(b *strings.Builder, r Request, y int) int {
	if len(r.Findings) == 0 {
		return y
	}
	hosts := make([]string, 0, 3)
	for _, f := range r.Findings {
		h := host(f.URL)
		if h != "" && !slices.Contains(hosts, h) && len(hosts) < 3 {
			hosts = append(hosts, h)
		}
	}
	fmt.Fprintf(b, `<text x="%d" y="%d" font-size="11" fill="#999">Sources: %s</text>`, pad, y, esc(strings.Join(hosts, " · ")))
	return y + pad
}

func host(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	u, _, _ = strings.Cut(u, "/")
	return strings.TrimPrefix(u, "www.")
}

var palette = []string{"#4e79a7", "#f28e2b", "#59a14f", "#e15759", "#76b7b2", "#af7aa1"}

// accent picks a stable color per title so re-renders don't flicker.
func accent(s string) string {
	h := fnv.New32a()
	h.Write([]byte(s))
	return palette[h.Sum32()%uint32(len(palette))]
}

func esc(s string) string { return html.EscapeString(s) }

func num(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func unitSuffix(u string) string {
	if u == "" {
		return ""
	}
	return " " + u
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

func slug(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			b.WriteRune(r)
			dash = false
		case !dash && b.Len() > 0:
			b.WriteByte('-')
			dash = true
		}
	}
	out := strings.TrimSuffix(b.String(), "-")
	if out == "" {
		return "visualization"
	}
	return out
}
