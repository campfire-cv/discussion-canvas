package infographic

import (
	"context"
	"testing"

	"github.com/yoavschneider/discussion-canvas/server/internal/geocode"
)

func TestLocate(t *testing.T) {
	f := func(v float64) *float64 { return &v }
	g := geocode.Mock{
		"Weserstraße 166, Berlin": {Lat: 52.4834, Lon: 13.4412},
		"Hauptstraße 1, Berlin":   {Lat: 48.1, Lon: 11.5}, // a same-named street far away
	}
	spec := Spec{Layout: "map", Items: []Item{
		{ID: "moved", Label: "Companion", Address: "Weserstraße 166, Berlin", Lat: f(52.4862), Lon: f(13.4334)},
		{ID: "far", Label: "Far", Address: "Hauptstraße 1, Berlin", Lat: f(52.49), Lon: f(13.42)},
		{ID: "unknown", Label: "Guess only", Address: "Nowhere 9", Lat: f(52.48), Lon: f(13.43)},
		{ID: "lost", Label: "Lost", Address: "Nowhere 10"},
	}}
	notes, err := Locate(context.Background(), g, &spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(spec.Items) != 3 {
		t.Fatalf("items = %+v, want the unlocatable one dropped", spec.Items)
	}
	if *spec.Items[0].Lat != 52.4834 || *spec.Items[0].Lon != 13.4412 {
		t.Errorf("address not applied: %v,%v", *spec.Items[0].Lat, *spec.Items[0].Lon)
	}
	if *spec.Items[1].Lat != 52.49 {
		t.Errorf("implausible geocode should keep the planner's position, got %v", *spec.Items[1].Lat)
	}
	if *spec.Items[2].Lat != 52.48 {
		t.Errorf("failed geocode should keep the planner's position, got %v", *spec.Items[2].Lat)
	}
	if len(notes) != 5 {
		t.Errorf("notes = %q", notes)
	}

	none := Spec{Layout: "map", Items: []Item{{ID: "a", Label: "A", Address: "Nowhere"}}}
	if _, err := Locate(context.Background(), nil, &none); err == nil {
		t.Error("expected an error when nothing can be located")
	}
}
