# CLAUDE.md — agent context for Discussion Canvas

Read this before changing code. Keep it current when architecture or conventions change.
Building a piece of the system? Pick a work package in [`docs/IMPLEMENTATION.md`](docs/IMPLEMENTATION.md).

## What this is

A voice-driven canvas: users talk, a server-side agent loop listens (Gradium STT), works out the
topic, researches it (Tavily), and pushes SVG visualizations to a React frontend. Every
visualization has a stable id so the agent can later focus, update, replace or remove it.

## Repo layout (target)

- `server/prompts/` — LLM prompts as `.md` files (embedded; see Prompts below)
- `server/` — Go module. Entrypoint `server/cmd/server`. Packages under `server/internal/`:
  - `agent` — `Loop` per session: `Listen(ctx, speech.Stream)` / `Notify(line)` → debounced
    (2.5 s quiet or ≥ 25 words), single-flight turns, ≤ 8 model steps, 60 s timeout, `agent.status`
    events. Models: `Gemini` (genai, function calling), `Scripted` / `ModelFunc` for tests.
  - `mcp` — tool registry (schemas + handlers; the only way the agent mutates state)
  - `canvas` — `Engine` per session (via `Manager`): state + persist + gapless `seq` events +
    `Subscribe(afterSeq)`; source of truth
  - `speech` — STT: `Transcriber` → `Stream` (`Write` audio, `Results()` partial/final `Segment`s, `Close`).
    `Gradium` (live) and `Script` (replays a transcript file). No speaker attribution.
    `go run ./cmd/stt -o talk.txt talk.wav` (from `server/`) turns audio into a transcript file.
  - `research` — Tavily client (`Searcher` interface; `Mock` + `FakeTavilyServer` for tests/offline)
  - `svggen` — F13 SVG generation (`Generator` interface; deterministic `Mock`; `CheckSafe` sanitizer check)
  - `store` — MongoDB persistence (sessions, topics, visualizations, transcript, asset metadata)
  - `blob` — `BlobStore` interface for SVG bytes; `local` (disk) driver now, `r2` driver later
  - `api` — REST handlers implementing `api/openapi.yaml`
- `web/` — React + TypeScript + Vite. No charting library: visualizations arrive as SVG from the
  viz API and are displayed via `<img>`. `src/viz/` holds that display component.
- `api/openapi.yaml` — **the FE↔server contract** (REST + WebSocket message schemas). Change it first,
  then server and web, in the same commit. Generate FE types with `openapi-typescript`.

## Core flow

1. Client creates a session with `POST /api/sessions` (empty body = blank canvas; optional seed
   context), routes on the returned session id, then opens `WS /ws/sessions/{sessionId}`.
   Reopening an existing canvas = same id: `GET /api/sessions/{id}` + WS (server sends `canvas.snapshot`).
2. Client streams mic audio frames (binary WS messages, PCM16 LE mono **24 kHz**, Gradium's native rate).
3. Server forwards audio to Gradium STT; receives partial + final transcript segments.
4. Final segments are appended to the session transcript. The agent loop is triggered by
   final segments, debounced (~2–4 s of quiet or N new words), never per partial.
5. Agent turn = LLM call with: system prompt, seed context, recent transcript window,
   compact canvas state (topics + viz index — **not** full viz data), and the MCP tools.
6. Tool handlers mutate `canvas` state and emit events; the WS layer broadcasts them to clients.
7. Only one agent turn runs per session at a time. Segments that arrive mid-turn queue for the next turn.

## MCP tools (agent ↔ canvas contract)

| Tool | Purpose |
| --- | --- |
| `set_topic(title, summary, parent_id?)` | Create or switch the active topic (reuses one with the same title); returns `topic_id` |
| `list_topics()` | Topics discussed so far, status, linked viz ids |
| `research(query, topic_id, max_results?)` | Search; stores findings on the topic; returns condensed findings (snippet ≤ 300 chars) + URLs |
| `generate_svg(topic_id, title, prompt, style?, unit?, series?, steps?)` | svggen → safety check → blob + asset → new `svg` viz (topic research passed in); returns `{viz_id, asset_id}` |
| `replace_viz(viz_id, topic_id, title, prompt, style?, unit?, series?, steps?)` | Redraw in place — same id, same slot, version bump |
| `update_viz(viz_id, title?, subtitle?)` | Retitle in place |
| `create_viz(topic_id, title, asset_id, caption?)` | Show an existing session asset (e.g. an upload) as a viz |
| `remove_viz(viz_id, reason?)` | Remove from canvas (kept in history) |
| `focus_viz(viz_id)` | Ask FE to bring a viz into focus |
| `get_canvas_state()` | Current topics, displayed viz ids/titles/versions, focus (never full viz data) |

Implemented in `server/internal/mcp` (each tool also declares the `agent.status` shown while it runs).

Agent behaviour rules live in the system prompt, `server/prompts/system.md`.

## Prompts

All LLM prompts are Markdown files in `server/prompts/`, embedded via `go:embed` (package `prompts`).
Edit the `.md` files; never inline prompt text in Go.
- `system.md` — agent loop system prompt (when/how to act, tool usage rules)
- `turn.md` — per-turn input (`text/template`, data = `prompts.Turn`): context, canvas state, transcript
Add a new prompt = new `.md` file + an accessor in `prompts.go` + a render test.

## Data model

```go
type Topic struct {
    ID        string    // "t_" + short id
    Title     string
    Summary   string
    ParentID  string    // optional, for subtopics
    Research  []Finding // Tavily results kept per topic
    VizIDs    []string
    Status    string    // "active" | "discussed"
    CreatedAt time.Time
}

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

Viz kinds: `svg` only — `Data` is `{asset_id, content_url}` and the picture itself is generated by
`svggen` (chart / card / diagram styles). There are no data-driven kinds and no per-kind renderers;
to change how something looks, change the SVG the generator emits.

## Persistence & assets

- **MongoDB** (local via docker compose, `MONGO_URI` / `MONGO_DB`) is the durable store. Collections:
  `sessions`, `topics`, `visualizations` (current version + `version`), `layouts` (one per session),
  `transcript_segments`,
  `events` (per-session log keyed by `seq`, for WS replay), `assets` (metadata only).
  Every document carries `session_id`; index on `(session_id, …)`. In-memory canvas state is a
  cache rebuilt from Mongo when a session is reopened.
- **Assets** are per-session SVG files (user uploads or agent-generated), API under
  `/api/sessions/{id}/assets`. Bytes go through `blob.BlobStore`
  (`Put/Get/Delete/URL`, key = `sessions/{session_id}/assets/{asset_id}.svg`):
  - `STORAGE_DRIVER=local` → `ASSETS_DIR` on disk (docker volume `assets`)
  - `STORAGE_DRIVER=r2` → Cloudflare R2 (S3-compatible; `R2_*` env vars) — not implemented yet
  Callers never touch the driver directly; the FE only uses `content_url`.
- **SVG safety**: sanitize on write (strip `<script>`, `on*` attributes, `foreignObject`, external
  `href`s), serve with `image/svg+xml`, `nosniff` and a restrictive CSP; FE renders via `<img>`.

## Gradium STT notes

- WS `wss://api.gradium.ai/api/speech/asr`, header `x-api-key: $GRADIUM_API_KEY`. Not documented in the
  examples repo; taken from the Python SDK (`gradium` on PyPI) plus recordings of the live API. The
  protocol is summarised at the top of `server/internal/speech/wire.go`.
- Setup **must** include a language, sent as `json_config: "{\"language\":\"en\"}"` (`en`, `fr`, `any`,
  `"en,fr"`, …); without it the server rejects the session (close 1011).
- `input_format: "pcm"` = PCM16 LE mono 24 kHz, base64 in `{"type":"audio"}` messages, ~80 ms per chunk.
- Output is **one word per `text`** (`start_s` only), then `end_text` (`stop_s`), about 1 s after the word.
  `step` arrives every 80 ms in audio time with `vad[]` = inactivity probability per `horizon_s`
  (0.5/1/2/3 s) — select by horizon, not index.
- Gotchas the segmenter (`speech/segmenter.go`) handles; keep them in mind if you change it:
  - a word's `start_s` is the previous word's stop, so it includes any silence before it — use the
    VAD onset for utterance start times;
  - `flushed` can arrive **before** the last words' text, so don't close utterances on `flushed`;
    close them at pause time + model delay, taking words that ended before the pause;
  - the model needs audio after the last word or it truncates it ("beagle" → "be"); `Close` sends
    1.2 s of silence before `end_of_stream` (pcm only — `cmd/stt` converts WAV to pcm for this).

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
- **React**: function components + hooks, TypeScript strict. React owns all DOM — no library
  mutates it from a ref. A viz is keyed by `viz_id` and swaps its `content_url` when `version`
  changes, so it updates without remounting.
- Shared protocol types: keep Go structs and `web/src/ws/protocol.ts` in sync; change both in the same commit.
- Secrets only via env (`.env`, see `.env.example`). Never log API keys or raw audio.
- Model id comes from `AGENT_MODEL` (default `gemini-3-pro`).

## Commands (fill in once scaffolded)

```bash
docker compose up --build      # server + mongo + web; secrets from .env (server only)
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
# from server/: run a conversation through the agent loop and print canvas events
go run ./cmd/transcript-sim -script cmd/transcript-sim/testdata/dogs.txt   # or -audio talk.wav
go run ./cmd/stt -o talk.txt talk.wav                                       # audio → transcript file
npm --prefix web install
npm --prefix web run dev       # frontend (Vite)
```
