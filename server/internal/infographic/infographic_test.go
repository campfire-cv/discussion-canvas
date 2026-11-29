package infographic

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/htmlgen"
)

func TestLayoutValidation(t *testing.T) {
	zero := 0.0
	negative := -2.0
	a := Item{ID: "a", Label: "A"}
	b := Item{ID: "b", Label: "B", ParentID: "a"}
	tests := []struct {
		name   string
		layout string
		items  []Item
		ok     bool
	}{
		{name: "ordered list", layout: "list", items: []Item{a, b}, ok: true},
		{name: "unsupported layout", layout: "custom", items: []Item{a}},
		{name: "duplicate id", layout: "list", items: []Item{a, a}},
		{name: "two comparisons", layout: "comparison", items: []Item{a, b}, ok: true},
		{name: "one comparison", layout: "comparison", items: []Item{a}},
		{name: "short quadrant", layout: "quadrant", items: []Item{a, b}},
		{name: "zero value", layout: "funnel", items: []Item{{ID: "a", Label: "A", Value: &zero}}, ok: true},
		{name: "negative funnel", layout: "funnel", items: []Item{{ID: "a", Label: "A", Value: &negative}}},
		{name: "signed bar", layout: "bar", items: []Item{{ID: "a", Label: "A", Value: &negative}}, ok: true},
		{name: "missing value", layout: "bar", items: []Item{a}},
		{name: "bar interval", layout: "bar", items: []Item{{ID: "a", Label: "A", Low: &negative, High: &zero}}, ok: true},
		{name: "range", layout: "range", items: []Item{{ID: "a", Label: "A", Low: &negative, High: &zero}}, ok: true},
		{name: "range without interval", layout: "range", items: []Item{{ID: "a", Label: "A", Value: &zero}}},
		{name: "reversed range", layout: "range", items: []Item{{ID: "a", Label: "A", Low: &zero, High: &negative}}},
		{name: "map", layout: "map", items: []Item{{ID: "a", Label: "A", Lat: &zero, Lon: &zero}}, ok: true},
		{name: "map without coordinates", layout: "map", items: []Item{a}},
		{name: "map by address", layout: "map", items: []Item{{ID: "a", Label: "A", Address: "Weserstraße 166, Berlin"}}, ok: true},
		{name: "half range", layout: "bar", items: []Item{{ID: "a", Label: "A", Value: &zero, Low: &zero}}},
		{name: "root and child", layout: "hierarchy", items: []Item{b, a}, ok: true},
		{name: "unknown parent", layout: "hierarchy", items: []Item{a, {ID: "b", Label: "B", ParentID: "x"}}},
		{name: "cycle", layout: "hierarchy", items: []Item{a, {ID: "b", Label: "B", ParentID: "b"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := (Spec{Layout: tt.layout, Items: tt.items}).Validate()
			if (err == nil) != tt.ok {
				t.Fatalf("Validate = %v, want valid = %v", err, tt.ok)
			}
		})
	}
}

func TestSeriesValidation(t *testing.T) {
	lo, hi := 1.0, 2.0
	series := []Series{{ID: "p", Label: "Poodle"}, {ID: "f", Label: "Bulldog"}}
	both := Item{ID: "vet", Label: "Vet", Values: []SeriesValue{{Series: "p", Low: &lo, High: &hi}, {Series: "f", Low: &lo, High: &hi}}}
	tests := []struct {
		name   string
		layout string
		series []Series
		items  []Item
		ok     bool
	}{
		{name: "grouped range", layout: "range", series: series, items: []Item{both}, ok: true},
		{name: "grouped bar", layout: "bar", series: series, items: []Item{{ID: "a", Label: "A", Values: []SeriesValue{{Series: "p", Value: &lo}}}}, ok: true},
		{name: "missing values", layout: "range", series: series, items: []Item{{ID: "a", Label: "A", Low: &lo, High: &hi}}},
		{name: "unknown series", layout: "bar", series: series, items: []Item{{ID: "a", Label: "A", Values: []SeriesValue{{Series: "x", Value: &lo}}}}},
		{name: "repeated series", layout: "bar", series: series, items: []Item{{ID: "a", Label: "A", Values: []SeriesValue{{Series: "p", Value: &lo}, {Series: "p", Value: &hi}}}}},
		{name: "series outside charts", layout: "list", series: series, items: []Item{{ID: "a", Label: "A"}}},
		{name: "duplicate series", layout: "range", series: []Series{{ID: "p", Label: "P"}, {ID: "p", Label: "Q"}}, items: []Item{both}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := (Spec{Layout: tt.layout, Series: tt.series, Items: tt.items}).Validate()
			if (err == nil) != tt.ok {
				t.Fatalf("Validate = %v, want valid = %v", err, tt.ok)
			}
		})
	}
}

func TestPlanValidateKeepsHeroIcon(t *testing.T) {
	p := Plan{
		Spec:  Spec{Layout: "list", HeroIconID: "hero", Items: []Item{{ID: "a", Label: "A", IconID: "img_1"}}},
		Icons: []htmlgen.ImageSpec{{ID: "img_1", Prompt: "a"}, {ID: "hero", Prompt: "scene"}},
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if len(p.Icons) != 2 || p.Icons[0].ID != "hero" {
		t.Fatalf("icons = %+v, want hero first", p.Icons)
	}
	p.HeroIconID = "missing"
	if err := p.Validate(); err != nil || p.HeroIconID != "" {
		t.Fatalf("unknown hero kept: %q (%v)", p.HeroIconID, err)
	}
}

func TestPlanValidateKeepsReferencedIcons(t *testing.T) {
	p := Plan{
		Spec: Spec{Layout: "steps", Items: []Item{
			{ID: "b", Label: "B", IconID: "img_2"},
			{ID: "a", Label: "A", IconID: "img_1"},
			{ID: "c", Label: "C", IconID: "https://example.test/icon.svg"},
		}},
		Icons: []htmlgen.ImageSpec{
			{ID: "img_1", Prompt: "a dog"},
			{ID: "img_2", Prompt: "a cat", Format: "COLOR"},
			{ID: "img_3", Prompt: "unused"},
			{ID: "bad id", Prompt: "x"},
		},
	}
	if err := p.Validate(); err != nil {
		t.Fatal(err)
	}
	if p.Items[2].IconID != "" {
		t.Errorf("unmatched icon reference retained: %q", p.Items[2].IconID)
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
	if err := p.Validate(); err != nil || len(p.Icons) != 1 {
		t.Fatalf("validate: %v, icons %d", err, len(p.Icons))
	}
}

func TestPlanSetHero(t *testing.T) {
	plan := Plan{
		Spec: Spec{Layout: "list", HeroIconID: "scene", Items: []Item{
			{ID: "a", Label: "A", IconID: "img_1"},
			{ID: "b", Label: "B", IconID: "hero"}, // collides with the default hero slot id
		}},
		Icons: []htmlgen.ImageSpec{
			{ID: "scene", Prompt: "planner hero"},
			{ID: "img_1", Prompt: "a"},
			{ID: "hero", Prompt: "b"},
		},
	}
	plan.SetHero("", "Title") // no prompt: unchanged
	if plan.HeroIconID != "scene" || len(plan.Icons) != 3 {
		t.Fatalf("empty prompt changed the plan: %+v", plan)
	}
	for range 2 { // idempotent
		plan.SetHero("  a wide scene ", "Title")
		if err := plan.Validate(); err != nil {
			t.Fatal(err)
		}
		if plan.HeroIconID != "hero_lead" || len(plan.Icons) != 3 {
			t.Fatalf("hero not set: %+v", plan)
		}
		if h := plan.Icons[0]; h.ID != "hero_lead" || h.Prompt != "a wide scene" || h.Alt != "Title" || h.Format != "color" {
			t.Fatalf("hero slot = %+v", h)
		}
		if plan.Icons[1].ID != "img_1" || plan.Icons[2].ID != "hero" {
			t.Fatalf("item icons changed: %+v", plan.Icons)
		}
	}
}

func TestPlanCapIllustrations(t *testing.T) {
	build := func(hero bool, n int) Plan {
		p := Plan{Spec: Spec{Layout: "steps"}}
		if hero {
			p.HeroIconID = "hero"
			p.Icons = append(p.Icons, htmlgen.ImageSpec{ID: "hero", Prompt: "scene"})
		}
		for i := range n {
			id := fmt.Sprintf("img_%d", i+1)
			p.Items = append(p.Items, Item{ID: fmt.Sprintf("s%d", i+1), Label: "Step", IconID: id})
			p.Icons = append(p.Icons, htmlgen.ImageSpec{ID: id, Prompt: "step " + id})
		}
		return p
	}
	ids := func(p Plan) string {
		var out []string
		for _, icon := range p.Icons {
			out = append(out, icon.ID)
		}
		return strings.Join(out, ",")
	}

	within := build(true, 4)
	if dropped := within.CapIllustrations(5, nil); dropped != nil || ids(within) != "hero,img_1,img_2,img_3,img_4" {
		t.Fatalf("plan within the cap changed: dropped %v, icons %s", dropped, ids(within))
	}

	// Over the cap: the hero stays, every item drawing goes, so the steps stay uniform.
	over := build(true, 8)
	if dropped := over.CapIllustrations(5, nil); len(dropped) != 8 || ids(over) != "hero" {
		t.Fatalf("dropped %v, icons %s", dropped, ids(over))
	}
	for _, item := range over.Items {
		if item.IconID != "" {
			t.Fatalf("item %s still references a dropped icon", item.ID)
		}
	}
	if err := over.Validate(); err != nil {
		t.Fatal(err)
	}

	// Without a hero the first drawings up to the cap stay.
	noHero := build(false, 7)
	if noHero.CapIllustrations(5, nil); ids(noHero) != "img_1,img_2,img_3,img_4,img_5" || noHero.Items[5].IconID != "" {
		t.Fatalf("icons %s", ids(noHero))
	}

	// Drawings an edit reuses are free: only the new ones count.
	edit := build(true, 8)
	reused := func(icon htmlgen.ImageSpec) bool { return icon.ID != "img_8" }
	if dropped := edit.CapIllustrations(5, reused); dropped != nil || len(edit.Icons) != 9 {
		t.Fatalf("edit within the cap changed: dropped %v", dropped)
	}
}
