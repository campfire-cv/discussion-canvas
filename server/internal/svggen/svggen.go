// Package svggen turns a topic (plus research findings and optional data)
// into an SVG asset the agent can show as an `svg` visualization.
//
// The agent and MCP handlers depend on Generator only. Mock (mock.go) is a
// deterministic implementation for tests and offline dev; an LLM-backed
// generator can replace it later without touching callers.
package svggen

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/research"
	"github.com/yoavschneider/discussion-canvas/server/internal/svgsafe"
)

// Generator produces one SVG document per request.
type Generator interface {
	Generate(ctx context.Context, req Request) (Result, error)
}

// Style picks the layout. Empty means auto: chart if Series is set, else card.
type Style string

const (
	StyleAuto    Style = ""
	StyleChart   Style = "chart"   // horizontal bar chart from Series
	StyleCard    Style = "card"    // title, summary, key findings, sources
	StyleDiagram Style = "diagram" // boxes-and-arrows flow from Steps or findings
)

// Request describes what to draw.
type Request struct {
	SessionID   string
	TopicID     string
	Title       string
	Prompt      string // short subject and takeaway from the agent
	DesignBrief string // art direction for the generator
	Style       Style
	Unit        string             // label suffix for chart values, e.g. "kg"
	Series      []Point            // data for StyleChart
	Steps       []string           // nodes for StyleDiagram; falls back to finding titles
	Findings    []research.Finding // shown on cards and carried into Sources
	Width       int                // default 640
	Height      int                // default derived from content
	Photo       bool               // request an optional PNG alongside the SVG
	// Edit is a user's change request for an existing visualization, in their words
	// ("Add the French Bulldog, my sister has one."). Previous is that visualization's
	// comparison plan, when it has one; the composer edits it instead of starting over.
	Edit     string
	Previous *Comparison
}

// Point is one labelled value.
type Point struct {
	Label string
	Value float64
}

// Result is a generated SVG plus the metadata needed for Asset / SvgData.
type Result struct {
	SVG       []byte
	Name      string // file name, e.g. "dog-breed-weights.svg"
	Width     int
	Height    int
	Alt       string                                // accessible description → SvgData.alt
	Sources   []string                              // finding URLs → Viz.Sources
	Prompt    string                                // exact prompt sent to the provider, if any
	RasterPNG []byte                                // optional PNG returned for the requested illustration
	Upgrade   func(context.Context) (Result, error) // optional asynchronous second revision
	// Comparison is the plan an illustrated comparison was rendered from; it is stored with
	// the visualization so a later edit can change it instead of planning from scratch.
	Comparison *Comparison
}

var (
	ErrEmptyTitle = errors.New("svggen: empty title")
	ErrNoData     = errors.New("svggen: chart style needs at least one point")
	ErrNoSteps    = errors.New("svggen: diagram style needs steps or findings")
	ErrUnsafe     = errors.New("svggen: unsafe svg")
)

// Validate rejects requests the generator cannot satisfy.
func (r Request) Validate() error {
	if strings.TrimSpace(r.Title) == "" {
		return ErrEmptyTitle
	}
	switch r.Style {
	case StyleChart:
		if len(r.Series) == 0 {
			return ErrNoData
		}
	case StyleDiagram:
		if len(r.Steps) == 0 && len(r.Findings) == 0 {
			return ErrNoSteps
		}
	case StyleAuto, StyleCard:
	default:
		return fmt.Errorf("svggen: unknown style %q", r.Style)
	}
	return nil
}

// CheckSafe verifies an SVG is well-formed and has none of the constructs the
// upload sanitizer strips (scripts, on* handlers, foreignObject, external
// hrefs). Generated SVGs should pass it unchanged.
func CheckSafe(svg []byte) error {
	dec := xml.NewDecoder(bytes.NewReader(svg))
	sawRoot := false
	for {
		tok, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("%w: not well-formed: %v", ErrUnsafe, err)
		}
		el, ok := tok.(xml.StartElement)
		if !ok {
			continue
		}
		name := strings.ToLower(el.Name.Local)
		if !sawRoot {
			if name != "svg" {
				return fmt.Errorf("%w: root element is <%s>", ErrUnsafe, name)
			}
			sawRoot = true
		}
		if name == "script" || name == "foreignobject" {
			return fmt.Errorf("%w: <%s> element", ErrUnsafe, name)
		}
		for _, a := range el.Attr {
			an := strings.ToLower(a.Name.Local)
			if strings.HasPrefix(an, "on") {
				return fmt.Errorf("%w: %s attribute", ErrUnsafe, an)
			}
			if an == "href" && !strings.HasPrefix(a.Value, "#") && !(name == "image" && svgsafe.IsEmbeddedPNG(a.Value)) {
				return fmt.Errorf("%w: external href %q", ErrUnsafe, a.Value)
			}
		}
	}
	if !sawRoot {
		return fmt.Errorf("%w: empty document", ErrUnsafe)
	}
	return nil
}
