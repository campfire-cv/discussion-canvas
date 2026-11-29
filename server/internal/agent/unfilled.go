package agent

import (
	"encoding/json"
	"slices"
)

// Pages announced with `start_page` that the turn never filled.
//
// `start_page` puts a titled placeholder on the canvas, spinning, before the
// research is in; a drawing tool (`generate_infographic`, `generate_html`) then
// takes the viz_id over. When the research fails, or the model changes its mind,
// the turn can end with no drawing tool ever called for that page. Nothing would
// fill it then: the slide sat on the canvas saying "Painting the picture…" until
// a 4-minute timeout failed it (infographics) or forever (html pages), and the
// camera often stayed on it as the last slide. The turn takes such pages down
// as it ends instead.

// pageFillTools are the tools that take over a page start_page announced.
var pageFillTools = map[string]bool{
	"generate_html":        true,
	"generate_infographic": true,
	"generate_svg":         true,
	"replace_viz":          true,
	"update_viz":           true,
}

// pageClaims tracks which announced pages a turn filled.
type pageClaims struct {
	announced []string
	filled    []string
}

// note records one model step's start_page announcements and fills.
func (p *pageClaims) note(calls []ToolCall, results []ToolResult) {
	for i, tc := range calls {
		if i >= len(results) || results[i].Error != "" {
			continue
		}
		var out struct {
			VizID string `json:"viz_id"`
		}
		if json.Unmarshal(results[i].Output, &out) != nil || out.VizID == "" {
			continue
		}
		switch {
		case tc.Name == "start_page":
			if !slices.Contains(p.announced, out.VizID) {
				p.announced = append(p.announced, out.VizID)
			}
		case pageFillTools[tc.Name]:
			p.filled = append(p.filled, out.VizID)
		}
	}
}

// stillEmptyPage reports whether vizID is on the canvas and still waiting for
// its first drawing.
func (l *Loop) stillEmptyPage(vizID string) bool {
	for _, v := range l.engine.Snapshot().Visualizations {
		if v.ID == vizID {
			return v.Pending()
		}
	}
	return false
}

// unfilled returns the announced pages no drawing tool took over, in order.
func (p *pageClaims) unfilled() []string {
	var out []string
	for _, id := range p.announced {
		if !slices.Contains(p.filled, id) {
			out = append(out, id)
		}
	}
	return out
}
