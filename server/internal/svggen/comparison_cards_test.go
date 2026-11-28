package svggen

import (
	"strings"
	"testing"
)

func TestComparisonLayoutsFitAndKeepHeadingOptional(t *testing.T) {
	rows := []ComparisonRow{
		{Subject: "Radiator", IconPrompt: "A radiator", Values: []string{"Dissipates heat"}},
		{Subject: "Rotor", IconPrompt: "A brake rotor", Values: []string{"Slows the wheel"}},
		{Subject: "Battery", IconPrompt: "A battery", Values: []string{"Supplies electricity"}},
		{Subject: "Spark plug", IconPrompt: "A spark plug", Values: []string{"Ignites fuel"}},
	}
	icon := Result{SVG: []byte(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 40 20"><rect width="40" height="20"/></svg>`)}
	for _, tc := range []struct {
		layout string
		count  int
	}{{"table", 4}, {"row", 3}, {"grid", 4}, {"circle", 4}, {"triangle", 3}} {
		t.Run(tc.layout, func(t *testing.T) {
			plan := Comparison{Layout: tc.layout, Columns: []string{"Function"}, Rows: rows[:tc.count]}
			icons := make([]Result, tc.count)
			for i := range icons {
				icons[i] = icon
			}
			result, err := RenderComparison(Request{Title: "Car parts"}, plan, icons)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(result.SVG), ">Car parts</text>") || strings.Count(string(result.SVG), "<svg ") != tc.count+1 {
				t.Fatal("expected a titleless layout with one drawing per entry")
			}
			if err := CheckSafe(result.SVG); err != nil {
				t.Fatal(err)
			}
			if tc.layout == "table" {
				return
			}
			const w, h = 250, 300
			positions, width, height := comparisonCardPositions(tc.layout, tc.count, w, h, 20)
			for i, p := range positions {
				if p.x < 0 || p.y < 0 || p.x+w > width || p.y+h > height {
					t.Fatalf("card %d is outside the canvas: %+v", i, p)
				}
				for j, q := range positions[:i] {
					if p.x < q.x+w && q.x < p.x+w && p.y < q.y+h && q.y < p.y+h {
						t.Fatalf("cards %d and %d overlap: %+v, %+v", i, j, p, q)
					}
				}
			}
		})
	}
}

func TestComparisonFitLayout(t *testing.T) {
	rows := func(n int) []ComparisonRow { return make([]ComparisonRow, n) }
	for _, tc := range []struct {
		layout string
		n      int
		want   string
	}{
		{"grid", 4, "grid"}, {"grid", 5, "table"}, {"triangle", 3, "triangle"}, {"triangle", 4, "table"},
		{"circle", 2, "table"}, {"circle", 5, "circle"}, {"row", 6, "row"}, {"", 6, ""},
	} {
		c := Comparison{Layout: tc.layout, Rows: rows(tc.n)}
		c.FitLayout()
		if c.Layout != tc.want {
			t.Errorf("%s with %d rows: got %q, want %q", tc.layout, tc.n, c.Layout, tc.want)
		}
	}
}
