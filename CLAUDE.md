# CLAUDE.md — agent context for Discussion Canvas

Read this before changing code. Keep it current when architecture or conventions change.
Building a piece of the system? Pick a work package in [`docs/IMPLEMENTATION.md`](docs/IMPLEMENTATION.md).

## What this is

A voice-driven canvas: users talk, a server-side agent loop listens (Gradium STT), works out the
topic, researches it (Tavily), and pushes D3 visualizations to a React frontend. Every
visualization has a stable id so the agent can later focus, update, replace or remove it.

## Repo layout (target)

- `server/prompts/` — LLM prompts as `.md` files (embedded; see Prompts below)
- `server/` — Go module. Entrypoint `server/cmd/server`. Packages under `server/internal/`:
  - `agent` — the loop, system prompt, LLM client (Gemini, function calling)
  - `mcp` — MCP tool schemas + handlers (the only way the agent mutates state)
  - `canvas` — per-session state: topics, viz registry, event log; source of truth
  - `speech` — Gradium streaming STT (and optional TTS)
  - `research` — Tavily client (`Searcher` interface; `Mock` + `FakeTavilyServer` for tests/offline)
  - `svggen` — F13 SVG generation (`Generator` interface; deterministic `Mock`; `CheckSafe` sanitizer check)
  - `store` — MongoDB persistence (sessions, topics, visualizations, transcript, asset metadata)
  - `blob` — `BlobStore` interface for SVG bytes; `local` (disk) driver now, `r2` driver later
  - `api` — REST handlers implementing `api/openapi.yaml`
- `web/` — React + TypeScript + Vite. D3 for rendering. `src/viz/<kind>.tsx` = one renderer per viz kind.
- `api/openapi.yaml` — **the FE↔server contract** (REST + WebSocket message schemas). Change it first,
  then server and web, in the same commit. Generate FE types with `openapi-typescript`.

## Core flow

1. Client creates a session with `POST /api/sessions` (empty body = blank canvas; optional seed
   context), routes on the returned session id, then opens `WS /ws/sessions/{sessionId}`.
   Reopening an existing canvas = same id: `GET /api/sessions/{id}` + WS (server sends `canvas.snapshot`).
2. Client streams mic audio frames (binary WS messages, PCM16 mono 16 kHz unless Gradium needs otherwise).
3. Server forwards audio to Gradium STT; receives partial + final transcript segments.
4. Final segments are appended to the session transcript. The agent loop is triggered by
   final segments, debounced (~2–4 s of quiet or N new words), never per partial.
5. Agent turn = LLM call with: system prompt, seed context, the **whole conversation timeline**
   (transcript with `[mm:ss]` stamps, interleaved with `>> canvas:` lines marking each viz the agent
   created/changed/removed, ordered by session `seq`; capped at `agent.Config.TranscriptChars`,
   oldest dropped first), compact canvas state (topics + viz index — **not** full viz data), research
   context files (full for the active topic + the user-focused viz's topic, trimmed for the
   `RecentContextTopics` most recently researched others), and the MCP tools. The timeline lets the
   agent see what it already made and when, so it doesn't create viz too often.
6. Tool handlers mutate `canvas` state and emit events; the WS layer broadcasts them to clients.
7. Only one agent turn runs per session at a time. Segments that arrive mid-turn queue for the next turn.

## MCP tools (agent ↔ canvas contract)

| Tool | Purpose |
| --- | --- |
| `set_topic(title, summary, parent_id?)` | Create or switch the active topic; returns `topic_id` |
| `list_topics()` | Topics discussed so far, status, linked viz ids |
| `research(query, topic_id, max_results?)` | Tavily search; stores results on the topic (dedup by URL); returns condensed findings + source URLs |
| `get_topic_context(topic_id)` | The topic's research context file (Markdown) — for topics not already in the turn input |
| `create_viz(topic_id, kind, title, data, options?)` | Validate spec, assign `viz_id`, broadcast `viz.created` |
| `update_viz(viz_id, patch)` | Partial update (data/title/options) — same id |
| `replace_viz(viz_id, kind, title, data, options?)` | Swap content/kind in place — same id, same slot |
| `get_viz(viz_id, version?)` | Read the latest or a specific historical revision |
| `remove_viz(viz_id)` | Remove from canvas (kept in history) |
| `focus_viz(viz_id)` | Ask FE to bring a viz into focus |
| `get_canvas_state()` | Current topics, displayed viz ids/titles/kinds/placements, focus |
| `generate_svg(topic_id, title, prompt, design_brief?, style?, series?, steps?, viz_id?)` | Create an SVG asset and visualization, or revise an existing visualization in place. Returns `{asset_id, viz_id, version}`. |

Agent behaviour rules live in the system prompt, `server/prompts/system.md`.

## Prompts

All LLM prompts are Markdown files in `server/prompts/`, embedded via `go:embed` (package `prompts`).
Edit the `.md` files; never inline prompt text in Go.
- `system.md` — agent loop system prompt (when/how to act, tool usage rules)
- `turn.md` — per-turn input (`text/template`, data = `prompts.Turn`): context, canvas state, transcript
- `svggen.md` — generator prompt (`text/template`, data = `prompts.SVGGen`): subject, art direction, data, and research
Add a new prompt = new `.md` file + an accessor in `prompts.go` + a render test.

## Data model

```go
type Topic struct {
    ID        string    // "t_" + short id
    Title     string
    Summary   string
    ParentID  string    // optional, for subtopics
    Research  []Finding // Tavily results kept per topic, one per URL (newer replaces older)
    VizIDs    []string
    Status    string    // "active" | "discussed"
    CreatedAt time.Time
}
```

**Topic context file** (per session, per topic): `Topic.ContextFile(maxBytes)` renders `Research`
as Markdown — topic title/summary, then findings grouped by query, newest query first, capped
(`canvas.DefaultContextFileBytes`, `agent.Config.ContextFileBytes`) with older findings dropped and
counted. It is derived, not stored: `Topic.Research` in Mongo is the source of truth. Agent turns
include it under "Research context" so the agent reuses earlier research across turns instead of
re-searching; `get_topic_context` reads any other topic's file.

```go
type Viz struct {
    ID       string          // "v_" + short id, stable for life of the viz
    TopicID  string
    Kind     string          // see viz kinds below
    Title    string
    Data     json.RawMessage // shape depends on Kind; validated server-side
    Options  json.RawMessage
    Sources  []string        // URLs
    Version  int             // bumps on update/replace
    Removed  bool
    CreatedSeq, UpdatedSeq int64 // session event seq of creation / latest change (internal, for the timeline)
}
```

```go
// Per session (one doc per session), shared by all clients. Written by the FE, not the agent.
type CanvasLayout struct {
    Version    int            // bumps on every accepted change
    Placements []VizPlacement // one per placed, non-removed viz
}
type VizPlacement struct {
    VizID      string
    X, Y, W, H float64 // logical canvas px, origin top-left; independent of client zoom/scroll
    Z          int
    Collapsed  bool
}
```

Viz kinds (start small, extend by adding a server-side validator + `web/src/viz/<kind>.tsx`):
`bar`, `comparison_table`, `cards` (e.g. dog breeds with image + attributes), `timeline`,
`tree`, `network`, `map`, `scatter`, `svg` (displays a session asset by `asset_id`).

## Persistence & assets

- **MongoDB** (local via docker compose, `MONGO_URI` / `MONGO_DB`) is the durable store. Collections:
  `sessions`, `topics`, `visualizations` (current version + `version`), `layouts` (one per session),
  `visualization_versions` (archived edit snapshots), `transcript_segments`,
  `events` (per-session log keyed by `seq`, for WS replay), `assets` (metadata only).
  Every document carries `session_id`; index on `(session_id, …)`. In-memory canvas state is a
  cache rebuilt from Mongo when a session is reopened.
- **Assets** are per-session SVG files (user uploads or agent-generated), API under
  `/api/sessions/{id}/assets`. Bytes go through `blob.BlobStore`
  (`Put/Get/Delete/URL`, key = `sessions/{session_id}/assets/{asset_id}.svg`):
  - `STORAGE_DRIVER=local` → `ASSETS_DIR` on disk (docker volume `assets`)
  - `STORAGE_DRIVER=r2` → Cloudflare R2 (S3-compatible; `R2_*` env vars) — not implemented yet
  Callers never touch the driver directly; the FE only uses `content_url`.
  Generated assets store `generation_prompt` and `blob_key` in MongoDB. Each SVG edit saves a new
  asset so earlier visualization versions still reference their original bytes. The frontend can
  list available versions and request a revision through the visualization GET endpoint.
- **SVG safety**: sanitize on write (strip `<script>`, `on*` attributes, `foreignObject`, external
  `href`s), serve with `image/svg+xml`, `nosniff` and a restrictive CSP; FE renders via `<img>`.

## WS protocol

Source of truth: `ClientMessage` / `ServerEvent` in `api/openapi.yaml`.
Envelope `{ type, session_id, seq, at, payload }`; `seq` is monotonic per session — on a gap send
`snapshot.request`, or reconnect with `?after_seq=N` for replay from the `events` collection.

- Server → client: `canvas.snapshot`, `transcript` (partial/final), `topic.set`, `topic.updated`,
  `viz.created|updated|replaced|removed|focus`, `layout.updated`, `asset.created|deleted`, `agent.status`,
  `agent.say`, `error`, `pong`.
- Client → server: binary PCM16 audio frames, `audio.start`, `audio.stop`, `user.focus {viz_id}`,
  `layout.update {placements, reason, client_id}`, `snapshot.request`, `ping`.

### Layout (FE → server)

The FE decides where viz go; the server stores and shares it per session.
1. `viz.created` carries no position (optional `near_viz_id` hint). The FE auto-places the viz and sends
   `layout.update` with `reason: "auto"`.
2. User drags/resizes/collapses → `layout.update` with `reason: "user"` (on drag end, debounced ~250 ms).
3. Server upserts placements by `viz_id` (last write wins), rejects unknown/removed ids (`error`
   `unknown_viz`), bumps `layout.version`, persists, and broadcasts `layout.updated` to all clients
   (sender recognises its own `client_id` and skips the echo). Removing a viz drops its placement and
   emits `layout.updated` with `removed_viz_ids`.
4. `reason: "user"` changes may trigger an agent turn (like `user.focus`); `auto` changes never do.
   The turn prompt shows each viz's placement so the agent can refer to "the chart on the left".

## Conventions

- **Go**: stdlib-first (`net/http`, `log/slog`, `context`). Pass `context.Context` everywhere; cancel
  agent turns and STT streams on session close. Errors wrapped with `fmt.Errorf("...: %w", err)`.
  `gofmt` + `go vet` clean. Table-driven tests next to code.
- **Canvas state is the source of truth.** The frontend only renders what events say; it never invents ids.
  Only MCP tool handlers mutate canvas content. The one FE-written part is the layout (placements), via
  `layout.update` — the agent never sets positions.
- **React**: function components + hooks, TypeScript strict. D3 owns the inside of an SVG via a ref;
  React owns layout. Renderers must handle `update` without remounting (keyed by `viz_id`, animate on `version` change).
- Shared protocol types: keep Go structs and `web/src/ws/protocol.ts` in sync; change both in the same commit.
- Secrets only via env (`.env`, see `.env.example`). Never log API keys or raw audio.
- Model id comes from `AGENT_MODEL` (default `gemini-3-pro`).

## Commands (fill in once scaffolded)

```bash
./run-local.sh                 # server + mongo + web via compose (-s server only, -l logs, -d stop, -w wipe)
docker compose up --build      # same, without the helper; secrets from .env (server only)
```

Mongo is exposed on `127.0.0.1:27017` for Compass/mongosh. Data persists in the `mongo-data`
and `assets` volumes (`docker compose down -v` wipes them).

Docker notes: `server/Dockerfile` builds `./cmd/server` into a distroless image (listens on `$PORT`,
8080 in the container). `web/Dockerfile` runs the Vite dev server on 5173 with `./web` bind-mounted.
`web/vite.config.ts` must proxy `/api` and `/ws` (with `ws: true`) to `process.env.VITE_PROXY_TARGET`
(fallback `http://localhost:8080`). Never pass API keys to the web container or bake them into images.

```bash
go run ./server/cmd/server     # backend on :$PORT
go test ./server/...
npm --prefix web install
npm --prefix web run dev       # frontend (Vite)
```
