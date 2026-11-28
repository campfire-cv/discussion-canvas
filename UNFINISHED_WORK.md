# Unfinished work: AntV Infographic visualizations (`generate_infographic`)

Goal: the agent can make infographics with [AntV Infographic](https://github.com/antvis/Infographic)
(`@antv/infographic`, pin **0.2.20**). **The library only lays things out; F13 draws every icon /
illustration.** Rendering happens **in the browser** (decided, no Node render service: the Go server
can't run the library, and SSR output uses `foreignObject`, which `svgsafe` strips).

Flow: Gemini writes Infographic DSL whose `icon` / `illus` values are slot ids (`icon img_1`) plus
one F13 prompt per slot → server allocates an asset per slot and publishes the spec right away
(`viz.updated`, status `generating`) → F13 draws all slots in parallel, each one publishing a new
version → the browser renders `dsl` with `new Infographic(...)` and a `registerResourceLoader` that
maps a slot id to that icon's `content_url`.

Reference for the DSL, templates and rules: `skills/infographic-creator/SKILL.md` in antvis/Infographic
(in Chinese). Library details worth knowing:
- `registerResourceLoader(async (config) => SVGSymbolElement | null)`; the slot id is in `config.data`.
  A second call replaces the loader, so one loader handles every scene (icon and illus).
- `loadSVGResource(svgString)` turns an `<svg>` string into the symbol the loader returns.
- UMD build: `https://unpkg.com/@antv/infographic@0.2.20/dist/infographic.min.js`, global `AntVInfographic`.
- ESM: `import { Infographic, registerResourceLoader, loadSVGResource } from '@antv/infographic'`.

## Done (in the working tree, builds, tests pass)

- [x] `api/openapi.yaml`: `VizKind` `infographic`, `InfographicViz`, `InfographicData {dsl, template, icons: HtmlImage[]}`
- [x] `canvas`: `KindInfographic`, `validateInfographicData`, and
      `Engine.UpdateProgressiveVizIfVersion(kind, …)`. `UpdateHTMLVizIfVersion` now wraps it.
- [x] `server/internal/infographic`: `Request`, `Plan`, `Data`, `Planner`, `MockPlanner`. `Sanitize`
      checks the `infographic <template>` header and drops any `icon`/`illus` value that isn't a
      declared slot id, so the browser never fetches URLs, `data:` URIs or `ref:` schemes the model
      wrote. Tested.

## To do

1. **Prompt** `server/prompts/infographic.md` plus an `Infographic()` accessor in `prompts.go` and a
   test in `prompts_test.go`. Adapt the skill: the template list (74 names) and how to pick one,
   one primary data field per spec (`lists` / `sequences` / `compares` / `values` / `root` / `nodes`
   / `items`), keep the speaker's language, `value` as a plain number with units in label/desc,
   compare-binary needs exactly 2 roots with `children`, compare-quadrant exactly 4, palette written
   bare. **Change the icon rule:** every main item gets `icon img_N`, and `icons[]` holds one concise
   F13 prompt per slot (one subject each, no text baked in). Facts come from `findings` only. Edits
   keep untouched slots' id/prompt/format character-for-character so their assets are reused.
2. **Gemini planner** `server/internal/agent/infographic_planner.go`, a copy of
   `html_planner.go`. Tool `render_infographic` takes `{dsl, icons: [{id, prompt, alt, format}]}`;
   the input JSON carries title, prompt, design_brief, edit, current_infographic and findings. Call
   `plan.Validate()`, which returns the template.
3. **MCP job** `server/internal/mcp/infographic_viz.go`: `runInfographicJob`, modelled on
   `runHTMLJob` without the HTML binding. Reuse assets by `htmlReuseKey(format, prompt)` from the
   previous `Data.Icons`, allocate `ids.NewAsset()` and `Blobs.URL` for each new slot, publish the
   first `Data` with `eng.UpdateProgressiveVizIfVersion(ctx, canvas.KindInfographic, …)`, then draw
   with `d.imageGenerator()` and `htmlgen.F13Prompt(prompt, format)` in parallel, store with
   `storePreallocatedSVG`, `EmitAssetCreated`, and publish each icon's status. Cancel when the
   version changed. Timeout like `htmlGenerationTimeout`.
4. **Tool** `generate_infographic(topic_id, title, prompt, design_brief?, viz_id?, edit?)`. Register it
   from its own file, called from `RegisterCanvasTools`. Use `CreatePendingViz(ctx, topic,
   canvas.KindInfographic, title)` for a new viz, `MarkVizGenerating` for edits, and
   `pendingVizByTitle` dedup; run async on `BackgroundContext`, blocking when it's nil. Add
   `InfographicPlanner infographic.Planner` to `mcp.Deps`, and wire it in `server/cmd/server/main.go`
   and `cmd/transcript-sim/main.go` next to `HTMLPlanner` (`MockPlanner` when there's no Gemini key).
5. **System prompt** `server/prompts/system.md`: when to use `generate_infographic` (steps, lists,
   comparisons, SWOT, funnels, timelines, hierarchies, simple charts) versus `generate_svg` /
   `generate_html`.
6. **Browser rendering:**
   - Test bench `server/cmd/transcript-sim/testpage.html`: load the UMD build, and for
     `kind === 'infographic'` render `data.dsl` into a div. Set the loader once, looking up icons by
     viz in a map (`content_url` when `status === 'ready'`, otherwise `null`), and re-render when the
     viz `version` changes.
   - `web/` has no React app yet. Add a snippet to `docs/frontend-integration.md` (component keyed
     by `viz_id`; React owns the container div; the library renders into it in an effect).
7. **Tests:** an MCP test with `infographic.MockPlanner` and the svggen mock that checks a viz goes
   `generating` → `ready`, every icon becomes `ready` with an asset, and an edit reuses unchanged
   icons. Run `go test ./...` from `server/`.
8. **Docs:** add a CLAUDE.md MCP tools row and update the viz kinds paragraph (it still says "`svg`
   only"); update `docs/f13-api.md` / `docs/frontend-integration.md`.
9. Delete this file when done.
