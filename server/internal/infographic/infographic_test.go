package infographic

import (
	"context"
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
