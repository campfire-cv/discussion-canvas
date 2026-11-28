# Infographic implementation status

The D3 implementation is described in [Frontend integration](docs/frontend-integration.md#d3-infographics).
The React canvas consumes `kind: "infographic"` JSON and renders SVG. F13 drawings arrive as separate
SVG assets and appear as each slot becomes ready. Edits reuse matching icon assets.

The Go transcript test bench still displays infographic event data as JSON. Visual testing runs
through the React canvas.
