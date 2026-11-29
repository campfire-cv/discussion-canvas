// Package infographic defines the structured data rendered by D3 and the F13 icon
// slots published alongside it as they are generated.
package infographic

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
	"github.com/yoavschneider/discussion-canvas/server/internal/logo"
	"github.com/yoavschneider/discussion-canvas/server/internal/research"
)

const (
	MaxItems  = 12
	MaxSeries = 4
	MaxFacts  = 8
	// MaxDrawnIllustrations is how many new F13 drawings one infographic may start,
	// hero included. Every drawing in flight slows the others down, so a page with more
	// illustrated items keeps its hero and shows those items without drawings.
	MaxDrawnIllustrations = 20
)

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
	// HeroPrompt, when set, is the lead illustration's art direction, chosen by the
	// caller so its drawing can start before the plan exists (see Plan.SetHero).
	HeroPrompt string
	Findings   []research.Finding
	Edit       string
	Previous   *Data
	// Pictures are stored pictures (from a dropped document) the page may show
	// as they are: an icon whose prompt is exactly a Picture's Prompt
	// ("asset:a_…") shows that picture instead of a drawing.
	Pictures []Picture
}

// Picture is a stored picture offered to the planner.
type Picture struct {
	Prompt  string `json:"prompt"`            // "asset:<asset_id>": use as an icon's prompt
	Caption string `json:"caption,omitempty"` // what it shows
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
	// Low and High give an interval (bar and range layouts), e.g. a price range.
	Low  *float64 `json:"low,omitempty"`
	High *float64 `json:"high,omitempty"`
	// Values holds one measurement per Spec.Series entry (bar and range layouts).
	Values []SeriesValue `json:"values,omitempty"`
	Facts  []Fact        `json:"facts,omitempty"` // comparison: one short value per criterion
	// Lat and Lon place a map item at its real location (WGS84 degrees). With an Address
	// the server geocodes it and overwrites them (see Locate).
	Lat      *float64 `json:"lat,omitempty"`
	Lon      *float64 `json:"lon,omitempty"`
	Address  string   `json:"address,omitempty"`
	Date     string   `json:"date,omitempty"`
	ParentID string   `json:"parent_id,omitempty"`
	IconID   string   `json:"icon_id,omitempty"`
}

// Series names one measured subject in a grouped bar or range chart.
type Series struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// SeriesValue is an item's measurement for one series: a point Value, an interval
// Low–High, or both (Value then marks a typical point inside the interval).
type SeriesValue struct {
	Series string   `json:"series"`
	Value  *float64 `json:"value,omitempty"`
	Low    *float64 `json:"low,omitempty"`
	High   *float64 `json:"high,omitempty"`
}

// Fact is one criterion of a comparison column, e.g. {"Size", "28–38 cm"}.
type Fact struct {
	Label string `json:"label"`
	Value string `json:"value"`
}

type Spec struct {
	Layout      string   `json:"layout"`
	Description string   `json:"description,omitempty"`
	Unit        string   `json:"unit,omitempty"`
	Series      []Series `json:"series,omitempty"`
	// HeroIconID is the page's lead illustration, drawn large in the header.
	HeroIconID string `json:"hero_icon_id,omitempty"`
	// Route connects map items in order, e.g. a walk between stops.
	Route bool   `json:"route,omitempty"`
	Items []Item `json:"items"`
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
	case "list", "steps", "funnel", "timeline", "hierarchy", "bar", "range", "map":
	default:
		return fmt.Errorf("infographic: unsupported layout %q", l.Layout)
	}
	charted := l.Layout == "bar" || l.Layout == "range"
	if len(l.Series) > 0 && !charted {
		return fmt.Errorf("infographic: series are only supported by bar and range layouts")
	}
	if len(l.Series) > MaxSeries {
		return fmt.Errorf("infographic: at most %d series", MaxSeries)
	}
	series := make(map[string]bool, len(l.Series))
	for _, s := range l.Series {
		if !slotID.MatchString(s.ID) || strings.TrimSpace(s.Label) == "" || series[s.ID] {
			return fmt.Errorf("infographic: series %q needs a unique valid id and a label", s.ID)
		}
		series[s.ID] = true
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
		if l.Layout == "map" {
			hasCoords := item.Lat != nil && item.Lon != nil
			if hasCoords && (*item.Lat < -90 || *item.Lat > 90 || *item.Lon < -180 || *item.Lon > 180) {
				return fmt.Errorf("infographic: map item %q has an impossible lat/lon", item.ID)
			}
			if !hasCoords && strings.TrimSpace(item.Address) == "" {
				return fmt.Errorf("infographic: map item %q needs an address or a real lat and lon", item.ID)
			}
		}
		if len(item.Facts) > MaxFacts {
			return fmt.Errorf("infographic: item %q has more than %d facts", item.ID, MaxFacts)
		}
		switch {
		case l.Layout == "funnel":
			if item.Value == nil || *item.Value < 0 {
				return fmt.Errorf("infographic: funnel item %q needs a nonnegative value", item.ID)
			}
		case charted && len(l.Series) > 0:
			if len(item.Values) == 0 {
				return fmt.Errorf("infographic: %s item %q needs values for its series", l.Layout, item.ID)
			}
			seen := make(map[string]bool, len(item.Values))
			for _, v := range item.Values {
				if !series[v.Series] || seen[v.Series] {
					return fmt.Errorf("infographic: item %q has an unknown or repeated series %q", item.ID, v.Series)
				}
				seen[v.Series] = true
				if err := checkMeasure(l.Layout, item.ID, v.Value, v.Low, v.High); err != nil {
					return err
				}
			}
		case charted:
			if err := checkMeasure(l.Layout, item.ID, item.Value, item.Low, item.High); err != nil {
				return err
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

// HeroSpec is the icon slot for a caller-supplied hero prompt; ok is false without one.
func HeroSpec(prompt, alt string) (htmlgen.ImageSpec, bool) {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return htmlgen.ImageSpec{}, false
	}
	if alt = strings.TrimSpace(alt); alt == "" {
		alt = prompt
	}
	return htmlgen.ImageSpec{ID: "hero", Prompt: prompt, Alt: alt, Format: "color"}, true
}

// SetHero makes a caller-supplied prompt the plan's hero illustration, replacing any
// hero the planner chose. It does nothing without a prompt and is idempotent.
func (p *Plan) SetHero(prompt, alt string) {
	hero, ok := HeroSpec(prompt, alt)
	if !ok {
		return
	}
	used := func(id string) bool {
		return slices.ContainsFunc(p.Items, func(i Item) bool { return strings.TrimSpace(i.IconID) == id })
	}
	for used(hero.ID) {
		hero.ID += "_lead"
	}
	old := strings.TrimSpace(p.HeroIconID)
	icons := []htmlgen.ImageSpec{hero}
	for _, icon := range p.Icons {
		id := strings.TrimSpace(icon.ID)
		if id == hero.ID || (id == old && !used(id)) {
			continue
		}
		icons = append(icons, icon)
	}
	p.Icons, p.HeroIconID = icons, hero.ID
}

// CapIllustrations keeps the plan within max new drawings and returns the icon ids it
// dropped. free reports icons that cost no drawing (reused from an earlier version).
// Over the cap, the hero stays and every item drawing that would be new goes, so the
// items stay uniform; a plan without a hero keeps its first max item drawings.
func (p *Plan) CapIllustrations(max int, free func(htmlgen.ImageSpec) bool) []string {
	var costly []string // item icons that need drawing, in plan order
	hero := 0
	for _, icon := range p.Icons {
		switch {
		case free != nil && free(icon):
		case icon.ID == p.HeroIconID:
			hero = 1
		default:
			costly = append(costly, icon.ID)
		}
	}
	if hero+len(costly) <= max {
		return nil
	}
	dropped := costly
	if p.HeroIconID == "" {
		dropped = costly[min(max, len(costly)):]
	}
	if len(dropped) == 0 {
		return nil
	}
	p.Icons = slices.DeleteFunc(p.Icons, func(icon htmlgen.ImageSpec) bool { return slices.Contains(dropped, icon.ID) })
	for i := range p.Items {
		if slices.Contains(dropped, p.Items[i].IconID) {
			p.Items[i].IconID = ""
		}
	}
	return dropped
}

// DropIcons removes the icons drop selects, unlinking them from items and
// the hero, and returns their ids.
func (p *Plan) DropIcons(drop func(htmlgen.ImageSpec) bool) []string {
	var dropped []string
	for _, icon := range p.Icons {
		if drop(icon) {
			dropped = append(dropped, icon.ID)
		}
	}
	if len(dropped) == 0 {
		return nil
	}
	p.Icons = slices.DeleteFunc(p.Icons, func(icon htmlgen.ImageSpec) bool { return slices.Contains(dropped, icon.ID) })
	for i := range p.Items {
		if slices.Contains(dropped, p.Items[i].IconID) {
			p.Items[i].IconID = ""
		}
	}
	if slices.Contains(dropped, p.HeroIconID) {
		p.HeroIconID = ""
	}
	return dropped
}

// Critique lists fixable weaknesses of a valid plan that make the page read as text
// instead of a picture. The planner gets one chance to address them.
func (p Plan) Critique() []string {
	var issues []string
	if p.HeroIconID == "" {
		issues = append(issues, "Set hero_icon_id to a large lead illustration of the whole topic and add its prompt to icons.")
	}
	switch p.Layout {
	case "comparison":
		var first []string
		for i, item := range p.Items {
			if len(item.Facts) < 3 {
				issues = append(issues, fmt.Sprintf("Comparison item %q needs 3–6 facts (criterion + a few words) instead of a description sentence.", item.ID))
				continue
			}
			labels := make([]string, len(item.Facts))
			for j, f := range item.Facts {
				labels[j] = f.Label
				if len([]rune(f.Value)) > 40 {
					issues = append(issues, fmt.Sprintf("Shorten fact %q of %q to a few words.", f.Label, item.ID))
				}
			}
			if i == 0 {
				first = labels
			} else if first != nil && strings.Join(labels, "\x00") != strings.Join(first, "\x00") {
				issues = append(issues, fmt.Sprintf("Comparison item %q must use the same fact labels in the same order as the first item.", item.ID))
			}
			if item.IconID == "" {
				issues = append(issues, fmt.Sprintf("Give comparison item %q a portrait icon_id.", item.ID))
			}
			if len([]rune(item.Description)) > 60 {
				issues = append(issues, fmt.Sprintf("Cut the description of %q to a tagline of a few words; details belong in facts.", item.ID))
			}
		}
	case "list":
		if len(p.Items) <= 5 && !slices.ContainsFunc(p.Items, func(i Item) bool { return i.IconID != "" }) {
			issues = append(issues, "A short list with no drawings reads as text: choose a more visual layout or illustrate each item.")
		}
	}
	return issues
}

// checkMeasure requires a point value (bar) or an interval (range), and a well-ordered interval when one is given.
func checkMeasure(layout, id string, value, low, high *float64) error {
	if (low == nil) != (high == nil) {
		return fmt.Errorf("infographic: item %q needs both low and high", id)
	}
	if low != nil && *low > *high {
		return fmt.Errorf("infographic: item %q has low above high", id)
	}
	if layout == "range" && low == nil {
		return fmt.Errorf("infographic: range item %q needs low and high", id)
	}
	if value == nil && low == nil {
		return fmt.Errorf("infographic: %s item %q needs a value", layout, id)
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
		icon.Logo = logo.NormalizeSlug(icon.Logo)
		specs[icon.ID] = icon
	}
	icons := make([]htmlgen.ImageSpec, 0, len(p.Items)+1)
	seen := make(map[string]bool)
	p.HeroIconID = strings.TrimSpace(p.HeroIconID)
	if hero, exists := specs[p.HeroIconID]; exists {
		icons = append(icons, hero)
		seen[hero.ID] = true
	} else {
		p.HeroIconID = ""
	}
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
	if d.Layout == "map" {
		for _, item := range d.Items {
			if item.Lat == nil || item.Lon == nil {
				return fmt.Errorf("infographic: map item %q has no coordinates", item.ID)
			}
		}
	}
	if d.HeroIconID != "" && !slots[d.HeroIconID] {
		return fmt.Errorf("infographic: hero references unknown icon slot %q", d.HeroIconID)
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
		return "color"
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
