// Package htmlgen defines the progressive HTML page visualizer contract.
//
// A Planner turns a discussion prompt (plus research findings and an optional
// previous HTML page for edits) into a semantic <div> fragment and a list of
// separate F13 image specifications. The MCP runner pre-allocates asset URLs,
// publishes the sanitized <div> immediately so the frontend can render the page
// structure, and generates each F13 illustration in parallel.
package htmlgen

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

const (
	ImageStatusGenerating = "generating"
	ImageStatusReady      = "ready"
	ImageStatusFailed     = "failed"

	MaxImagesPerPage = 12
)

var (
	ErrEmptyTitle = errors.New("htmlgen: empty title")
	ErrEmptyHTML  = errors.New("htmlgen: planner returned empty html")
)

// Planner plans a semantic HTML <div> page and its separate F13 image elements.
type Planner interface {
	Plan(ctx context.Context, req Request) (Plan, error)
}

// Request describes the HTML page to visualize (or edit).
type Request struct {
	SessionID   string
	TopicID     string
	Title       string
	Subtitle    string
	Prompt      string
	DesignBrief string
	Findings    []research.Finding
	Edit        string
	Previous    *Data
}

// Validate checks required request fields.
func (r Request) Validate() error {
	if strings.TrimSpace(r.Title) == "" {
		return ErrEmptyTitle
	}
	return nil
}

// ImageSpec is one separately generated F13 illustration/icon/diagram/chart/map
// referenced inside Plan.HTML via <img data-image-id="...">.
type ImageSpec struct {
	ID     string `json:"id"`
	Prompt string `json:"prompt"`
	Alt    string `json:"alt,omitempty"`
	Format string `json:"format,omitempty"` // "vector" | "color" | "pixel_art" | "photo"
	// Logo is a Simple Icons slug (e.g. "googlegemini"): show that brand's real logo
	// instead of drawing Prompt, which stays as the fallback when no logo is found.
	Logo string `json:"logo,omitempty"`
}

// Plan is the planner's output before asset URLs are bound and F13 drawings run.
type Plan struct {
	Layout string      `json:"layout,omitempty"`
	HTML   string      `json:"html"`
	Images []ImageSpec `json:"images"`
}

// Validate verifies the planner returned usable HTML and well-formed image specs.
func (p *Plan) Validate() error {
	p.HTML = strings.TrimSpace(p.HTML)
	if p.HTML == "" {
		return ErrEmptyHTML
	}
	if len(p.Images) > MaxImagesPerPage {
		p.Images = p.Images[:MaxImagesPerPage]
	}
	seen := make(map[string]bool, len(p.Images))
	valid := p.Images[:0]
	for _, img := range p.Images {
		img.ID = strings.TrimSpace(img.ID)
		img.Prompt = strings.TrimSpace(img.Prompt)
		img.Alt = strings.TrimSpace(img.Alt)
		img.Format = normalizeFormat(img.Format)
		if img.ID == "" || img.Prompt == "" || seen[img.ID] {
			continue
		}
		if img.Alt == "" {
			img.Alt = img.Prompt
		}
		seen[img.ID] = true
		valid = append(valid, img)
	}
	p.Images = valid
	return nil
}

func normalizeFormat(f string) string {
	switch strings.ToLower(strings.TrimSpace(f)) {
	case "color", "pixel_art", "photo", "vector":
		return strings.ToLower(strings.TrimSpace(f))
	default:
		return "vector"
	}
}

// ImageState is the persisted/wire state of one image slot inside HtmlData.
type ImageState struct {
	ID         string `json:"id"`
	AssetID    string `json:"asset_id"`
	ContentURL string `json:"content_url"`
	Alt        string `json:"alt,omitempty"`
	Prompt     string `json:"prompt,omitempty"`
	Format     string `json:"format,omitempty"`
	Logo       string `json:"logo,omitempty"` // Simple Icons slug the slot shows (see ImageSpec.Logo)
	Status     string `json:"status"`
	Error      string `json:"error,omitempty"`
	Width      int    `json:"width,omitempty"`
	Height     int    `json:"height,omitempty"`
}

// Data matches HtmlData in api/openapi.yaml.
type Data struct {
	HTML   string       `json:"html"`
	Layout string       `json:"layout,omitempty"`
	Images []ImageState `json:"images"`
}

// F13Prompt builds the prompt sent to F13 for an ImageSpec.
func F13Prompt(prompt, format string) string {
	p := strings.TrimSpace(prompt)
	switch format {
	case "color":
		return p + " Full-color illustration."
	case "pixel_art":
		return p + " Full-color pixel art icon."
	default:
		return p
	}
}

// FormatSummary returns a short human-readable summary of image generation progress.
func FormatSummary(images []ImageState) string {
	if len(images) == 0 {
		return ""
	}
	ready, failed := 0, 0
	for _, img := range images {
		switch img.Status {
		case ImageStatusReady:
			ready++
		case ImageStatusFailed:
			failed++
		}
	}
	if failed > 0 {
		return fmt.Sprintf("%d/%d images ready (%d failed)", ready, len(images), failed)
	}
	return fmt.Sprintf("%d/%d images ready", ready, len(images))
}
