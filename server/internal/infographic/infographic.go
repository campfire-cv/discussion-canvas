// Package infographic defines the structured data rendered by D3 and the F13 icon
// slots published alongside it as they are generated.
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

const MaxItems = 12

var (
	ErrEmptyTitle = errors.New("infographic: empty title")
	slotID        = regexp.MustCompile(`^[A-Za-z0-9_]{1,32}$`)
)

type Planner interface {
	Plan(ctx context.Context, req Request) (Plan, error)
}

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

type Item struct {
	ID          string   `json:"id"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Value       *float64 `json:"value,omitempty"`
	Date        string   `json:"date,omitempty"`
	ParentID    string   `json:"parent_id,omitempty"`
	IconID      string   `json:"icon_id,omitempty"`
}

type Spec struct {
	Layout      string `json:"layout"`
	Description string `json:"description,omitempty"`
	Unit        string `json:"unit,omitempty"`
	Items       []Item `json:"items"`
}

type Plan struct {
	Spec
	Icons []htmlgen.ImageSpec `json:"icons"`
}

// Data matches InfographicData in api/openapi.yaml.
type Data struct {
	Spec
	Icons []htmlgen.ImageState `json:"icons"`
}

func (l Spec) Validate() error {
	n := len(l.Items)
	if n == 0 || n > MaxItems {
		return fmt.Errorf("infographic: items must contain 1 to %d entries", MaxItems)
	}
	switch l.Layout {
	case "comparison":
		if n < 2 {
			return errors.New("infographic: comparison needs at least two items")
		}
	case "quadrant":
		if n != 4 {
			return errors.New("infographic: quadrant needs exactly four items")
		}
	case "list", "steps", "funnel", "timeline", "hierarchy", "bar":
	default:
		return fmt.Errorf("infographic: unsupported layout %q", l.Layout)
	}

	parents := make(map[string]string, n)
	roots := 0
	for _, item := range l.Items {
		if !slotID.MatchString(item.ID) || strings.TrimSpace(item.Label) == "" {
			return fmt.Errorf("infographic: item %q needs a valid id and a non-empty label", item.ID)
		}
		if _, exists := parents[item.ID]; exists {
			return fmt.Errorf("infographic: duplicate item id %q", item.ID)
		}
		parents[item.ID] = item.ParentID
		if item.ParentID == "" {
			roots++
		}
		switch l.Layout {
		case "bar", "funnel":
			if item.Value == nil {
				return fmt.Errorf("infographic: %s item %q needs a value", l.Layout, item.ID)
			}
			if l.Layout == "funnel" && *item.Value < 0 {
				return fmt.Errorf("infographic: funnel item %q needs a nonnegative value", item.ID)
			}
		}
	}
	if l.Layout != "hierarchy" {
		return nil
	}
	if roots != 1 {
		return errors.New("infographic: hierarchy needs exactly one root")
	}
	for _, item := range l.Items {
		seen := make(map[string]bool)
		for id := item.ID; id != ""; {
			parent, exists := parents[id]
			if !exists {
				return fmt.Errorf("infographic: unknown hierarchy parent %q", id)
			}
			if seen[id] {
				return fmt.Errorf("infographic: cycle at hierarchy item %q", id)
			}
			seen[id] = true
			id = parent
		}
	}
	return nil
}

// Validate normalizes icon slots and retains only the referenced ones in item order.
func (p *Plan) Validate() error {
	if err := p.Spec.Validate(); err != nil {
		return err
	}
	specs := make(map[string]htmlgen.ImageSpec, len(p.Icons))
	for _, icon := range p.Icons {
		icon.ID = strings.TrimSpace(icon.ID)
		icon.Prompt = strings.TrimSpace(icon.Prompt)
		icon.Alt = strings.TrimSpace(icon.Alt)
		if !slotID.MatchString(icon.ID) || icon.Prompt == "" {
			continue
		}
		if _, exists := specs[icon.ID]; exists {
			continue
		}
		if icon.Alt == "" {
			icon.Alt = icon.Prompt
		}
		icon.Format = normalizeFormat(icon.Format)
		specs[icon.ID] = icon
	}
	icons := make([]htmlgen.ImageSpec, 0, len(p.Items))
	seen := make(map[string]bool)
	for i := range p.Items {
		id := strings.TrimSpace(p.Items[i].IconID)
		icon, exists := specs[id]
		if !exists {
			p.Items[i].IconID = ""
			continue
		}
		p.Items[i].IconID = id
		if !seen[id] {
			icons = append(icons, icon)
			seen[id] = true
		}
	}
	p.Icons = icons
	return nil
}

func (d Data) Validate() error {
	if err := d.Spec.Validate(); err != nil {
		return err
	}
	if d.Icons == nil || len(d.Icons) > MaxItems {
		return fmt.Errorf("infographic: icons must be an array of up to %d slots", MaxItems)
	}
	slots := make(map[string]bool, len(d.Icons))
	for _, icon := range d.Icons {
		if !slotID.MatchString(icon.ID) || icon.AssetID == "" || icon.ContentURL == "" || slots[icon.ID] {
			return fmt.Errorf("infographic: invalid or duplicate icon slot %q", icon.ID)
		}
		switch icon.Status {
		case htmlgen.ImageStatusGenerating, htmlgen.ImageStatusReady, htmlgen.ImageStatusFailed:
		default:
			return fmt.Errorf("infographic: invalid icon status %q", icon.Status)
		}
		slots[icon.ID] = true
	}
	for _, item := range d.Items {
		if item.IconID != "" && !slots[item.IconID] {
			return fmt.Errorf("infographic: item %q references unknown icon slot %q", item.ID, item.IconID)
		}
	}
	return nil
}

func normalizeFormat(format string) string {
	switch format = strings.ToLower(strings.TrimSpace(format)); format {
	case "color", "pixel_art", "photo", "vector":
		return format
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

	var labels []string
	for _, f := range req.Findings[:min(len(req.Findings), 4)] {
		if label := strings.TrimSpace(f.Title); label != "" {
			labels = append(labels, label)
		}
	}
	if len(labels) == 0 {
		labels = []string{strings.TrimSpace(req.Title)}
	}
	plan := Plan{Spec: Spec{Layout: "list", Description: strings.TrimSpace(req.Prompt)}}
	for i, label := range labels {
		id := fmt.Sprintf("img_%d", i+1)
		plan.Items = append(plan.Items, Item{ID: fmt.Sprintf("item_%d", i+1), Label: label, IconID: id})
		plan.Icons = append(plan.Icons, htmlgen.ImageSpec{ID: id, Prompt: "simple icon for " + label, Alt: label})
	}
	return plan, nil
}
