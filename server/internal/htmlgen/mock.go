package htmlgen

import (
	"context"
	"fmt"
	"html"
	"strings"
)

// MockPlanner is a deterministic HTML page planner for tests and offline development.
type MockPlanner struct{}

var _ Planner = (*MockPlanner)(nil)

func NewMockPlanner() *MockPlanner { return &MockPlanner{} }

func (m *MockPlanner) Plan(ctx context.Context, req Request) (Plan, error) {
	if err := req.Validate(); err != nil {
		return Plan{}, err
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}

	var b strings.Builder
	var images []ImageSpec

	b.WriteString(`<div class="dc-page dc-layout-grid">`)
	b.WriteString(`<header class="dc-header">`)
	fmt.Fprintf(&b, `<h2 class="dc-title">%s</h2>`, html.EscapeString(req.Title))
	if s := strings.TrimSpace(req.Subtitle); s != "" {
		fmt.Fprintf(&b, `<p class="dc-subtitle">%s</p>`, html.EscapeString(s))
	} else if p := strings.TrimSpace(req.Prompt); p != "" {
		fmt.Fprintf(&b, `<p class="dc-subtitle">%s</p>`, html.EscapeString(p))
	}
	b.WriteString(`</header>`)

	if len(req.Findings) > 0 {
		b.WriteString(`<div class="dc-grid dc-cols-2">`)
		limit := min(len(req.Findings), 4)
		for i := 0; i < limit; i++ {
			f := req.Findings[i]
			id := fmt.Sprintf("img_%d", i+1)
			title := strings.TrimSpace(f.Title)
			if title == "" {
				title = fmt.Sprintf("Item %d", i+1)
			}
			images = append(images, ImageSpec{
				ID:     id,
				Prompt: title,
				Alt:    title,
				Format: "vector",
			})
			b.WriteString(`<article class="dc-card">`)
			fmt.Fprintf(&b, `<figure class="dc-figure"><img class="dc-img" data-image-id="%s" alt="%s"></figure>`, id, html.EscapeString(title))
			fmt.Fprintf(&b, `<h3 class="dc-card-title">%s</h3>`, html.EscapeString(title))
			if sn := strings.TrimSpace(f.Snippet); sn != "" {
				r := []rune(sn)
				if len(r) > 140 {
					sn = string(r[:140]) + "…"
				}
				fmt.Fprintf(&b, `<p class="dc-card-body">%s</p>`, html.EscapeString(sn))
			}
			b.WriteString(`</article>`)
		}
		b.WriteString(`</div>`)
	} else {
		prompt := strings.TrimSpace(req.Prompt)
		if prompt == "" {
			prompt = req.Title
		}
		images = append(images, ImageSpec{
			ID:     "img_1",
			Prompt: prompt,
			Alt:    req.Title,
			Format: "color",
		})
		b.WriteString(`<section class="dc-scene">`)
		fmt.Fprintf(&b, `<figure class="dc-figure dc-figure--hero"><img class="dc-img" data-image-id="img_1" alt="%s"></figure>`, html.EscapeString(req.Title))
		fmt.Fprintf(&b, `<p class="dc-caption">%s</p>`, html.EscapeString(prompt))
		b.WriteString(`</section>`)
	}

	b.WriteString(`</div>`)
	return Plan{
		Layout: "grid",
		HTML:   b.String(),
		Images: images,
	}, nil
}
