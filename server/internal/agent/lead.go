package agent

import (
	"encoding/json"
	"slices"
)

// The lead visualization of a multi-viz turn.
//
// A turn is told to launch two or three complementary visuals when the
// discussion points that way (see prompts/system.md, "Pace"), and each one
// draws in the background for up to a minute. They finish in whatever order
// the drawing takes, so without a lead the canvas lands on whichever job
// happens to return first — which is not the one that answers the question
// that was just asked.
//
// The prompt already orders a batch "immediate question first, then the likely
// follow-ups", so the lead is the first visualization the model launched. The
// turn declares it with FocusViz once, when the turn ends: by then every job
// has a viz_id but none has drawn, so the frontend holds the request and
// spends it on the lead's first picture (web/src/canvas/atoms.ts).
//
// A single-viz turn declares nothing. There is only one picture coming, and
// the canvas already flies to a picture that arrives unclaimed.

// vizDrawTools are the tools that put a new picture on the canvas. `start_page`
// counts because it claims a slot that `generate_html` then fills, and both
// return the same viz_id, so the pair is one visualization here.
var vizDrawTools = map[string]bool{
	"create_viz":           true,
	"replace_viz":          true,
	"start_page":           true,
	"generate_html":        true,
	"generate_svg":         true,
	"generate_infographic": true,
	"show_image":           true,
}

// noteLaunched adds the visualizations one model step launched to `launched`,
// in the model's call order, and returns it.
//
// Deduped by viz_id, so a `start_page` + `generate_html` pair, or a tool that
// returned an already-running job instead of starting a second one, counts as
// the one visualization it is.
func noteLaunched(launched []string, calls []ToolCall, results []ToolResult) []string {
	for i, tc := range calls {
		if !vizDrawTools[tc.Name] || i >= len(results) || results[i].Error != "" {
			continue
		}
		var out struct {
			VizID string `json:"viz_id"`
		}
		if json.Unmarshal(results[i].Output, &out) != nil || out.VizID == "" {
			continue
		}
		if !slices.Contains(launched, out.VizID) {
			launched = append(launched, out.VizID)
		}
	}
	return launched
}
