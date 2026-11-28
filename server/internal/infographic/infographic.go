// Package infographic defines the AntV Infographic visualizer contract.
//
// A Planner turns a discussion prompt (plus research findings and an optional previous
// infographic for edits) into an AntV Infographic DSL spec whose icon/illus values are
// slot ids (img_1, img_2, …), and one F13 drawing prompt per slot. The MCP runner
// pre-allocates an asset per slot, publishes the spec at once, and lets F13 draw every
// slot in parallel. The browser renders the spec with @antv/infographic and a resource
// loader that resolves each slot id to its F13 asset — the library lays out, F13 draws.
package infographic

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

// MaxIcons caps the F13 drawings per infographic.
const MaxIcons = 12

var (
	ErrEmptyTitle = errors.New("infographic: empty title")
	ErrBadDSL     = errors.New(`infographic: dsl must start with "infographic <template>"`)
)

// Planner plans an Infographic DSL spec and its F13 icon slots.
type Planner interface {
	Plan(ctx context.Context, req Request) (Plan, error)
}

// Request describes the infographic to make (or edit).
type Request struct {
	SessionID   string
	TopicID     string
	Title       string
	Prompt      string
	DesignBrief string
	Findings    []research.Finding
	Edit        string
	Previous    *Data
}

func (r Request) Validate() error {
	if strings.TrimSpace(r.Title) == "" {
		return ErrEmptyTitle
	}
	return nil
}

// Plan is the planner output before assets are allocated and F13 draws the icons.
type Plan struct {
	DSL   string              `json:"dsl"`
	Icons []htmlgen.ImageSpec `json:"icons"`
}

// Data matches InfographicData in api/openapi.yaml.
type Data struct {
	DSL      string               `json:"dsl"`
	Template string               `json:"template,omitempty"`
	Icons    []htmlgen.ImageState `json:"icons"`
}

// Validate normalises the plan: sanitizes the DSL against the declared icon slots and keeps
// only the slots it references, in order of first use.
func (p *Plan) Validate() (template string, err error) {
	specs := map[string]htmlgen.ImageSpec{}
	for _, ic := range p.Icons {
		ic.ID = strings.TrimSpace(ic.ID)
		ic.Prompt = strings.TrimSpace(ic.Prompt)
		ic.Alt = strings.TrimSpace(ic.Alt)
		if ic.ID == "" || ic.Prompt == "" || !slotID.MatchString(ic.ID) {
			continue
		}
		if _, dup := specs[ic.ID]; dup {
			continue
		}
		if ic.Alt == "" {
			ic.Alt = ic.Prompt
		}
		ic.Format = normalizeFormat(ic.Format)
		specs[ic.ID] = ic
	}
	dsl, tmpl, used, err := Sanitize(p.DSL, func(id string) bool { _, ok := specs[id]; return ok })
	if err != nil {
		return "", err
	}
	icons := make([]htmlgen.ImageSpec, 0, len(used))
	for _, id := range used {
		if len(icons) == MaxIcons {
			break
		}
		icons = append(icons, specs[id])
	}
	p.DSL, p.Icons = dsl, icons
	return tmpl, nil
}

var (
	templateName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	slotID       = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)
	resourceLine = regexp.MustCompile(`^(\s*(?:-\s+)?)(icon|illus)(\s+)(.*?)\s*$`)
)

// Sanitize checks the "infographic <template>" header and drops every icon/illus line whose
// value is not a known slot id, so the browser never fetches a URL, data URI or ref: scheme
// the model wrote. A dropped "- icon x" item opener keeps its "- " on the next line. It
// returns the cleaned DSL, the template, and the referenced slot ids in order of first use.
func Sanitize(dsl string, known func(id string) bool) (clean, template string, used []string, err error) {
	lines := strings.Split(strings.ReplaceAll(strings.TrimSpace(dsl), "\r\n", "\n"), "\n")
	header := strings.Fields(lines[0])
	if len(header) != 2 || header[0] != "infographic" || !templateName.MatchString(header[1]) {
		return "", "", nil, ErrBadDSL
	}
	template = header[1]
	seen := map[string]bool{}
	out := []string{"infographic " + template}
	carryDash := ""
	for _, line := range lines[1:] {
		if carryDash != "" {
			trimmed := strings.TrimLeft(line, " \t")
			if trimmed == "" || strings.HasPrefix(trimmed, "- ") {
				carryDash = "" // nothing left in the item to attach the dash to
			} else {
				line = carryDash + trimmed
				carryDash = ""
			}
		}
		m := resourceLine.FindStringSubmatch(line)
		if m == nil {
			out = append(out, line)
			continue
		}
		id := m[4]
		if known(id) {
			if !seen[id] {
				seen[id] = true
				used = append(used, id)
			}
			out = append(out, m[1]+m[2]+" "+id)
			continue
		}
		if strings.Contains(m[1], "-") {
			carryDash = m[1]
		}
	}
	return strings.Join(out, "\n"), template, used, nil
}

func normalizeFormat(f string) string {
	switch f = strings.ToLower(strings.TrimSpace(f)); f {
	case "color", "pixel_art", "photo", "vector":
		return f
	default:
		return "vector"
	}
}

// MockPlanner is a deterministic planner for tests and offline development.
type MockPlanner struct{}

var _ Planner = MockPlanner{}

func (MockPlanner) Plan(ctx context.Context, req Request) (Plan, error) {
	if err := req.Validate(); err != nil {
		return Plan{}, err
	}
	if err := ctx.Err(); err != nil {
		return Plan{}, err
	}
	var b strings.Builder
	b.WriteString("infographic list-row-horizontal-icon-arrow\ndata\n")
	fmt.Fprintf(&b, "  title %s\n", oneLine(req.Title))
	if p := oneLine(req.Prompt); p != "" {
		fmt.Fprintf(&b, "  desc %s\n", p)
	}
	b.WriteString("  lists\n")
	labels := []string{}
	for _, f := range req.Findings[:min(len(req.Findings), 4)] {
		labels = append(labels, oneLine(f.Title))
	}
	if len(labels) == 0 {
		labels = []string{oneLine(req.Title)}
	}
	plan := Plan{}
	for i, l := range labels {
		id := fmt.Sprintf("img_%d", i+1)
		fmt.Fprintf(&b, "    - label %s\n      icon %s\n", l, id)
		plan.Icons = append(plan.Icons, htmlgen.ImageSpec{ID: id, Prompt: "simple icon for " + l, Alt: l})
	}
	plan.DSL = b.String()
	return plan, nil
}

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }
