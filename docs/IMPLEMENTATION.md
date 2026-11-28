# Implementation plan

This file is for agents (human or AI) building Discussion Canvas. It's split into **work packages
(WPs)** that can be done in parallel. Each WP lists the files it owns, the interfaces it must
implement or use, and how to know it's done.

## Before you start

1. Read [`CLAUDE.md`](../CLAUDE.md) (architecture, conventions) and
   [`api/openapi.yaml`](../api/openapi.yaml) (the FE↔server contract). This plan does not repeat them.
2. Pick **one** WP. Work on a branch named `wp<N>-<short-name>` off `main` and open a PR that
   closes only that WP.
3. **Stay inside your WP's files.** If you need a change in a shared contract (WP0 types,
   `openapi.yaml`, an interface owned by another WP), make the smallest change possible, say so in the PR
   description, and keep it backwards compatible.
4. **Code against interfaces, test with mocks.** No WP needs real API keys to finish. Real clients
   get a test against a fake server (see `research.FakeTavilyServer` for the pattern).
5. Prompts go in `server/prompts/*.md`, never in Go strings.

### Done means (every WP)

- `gofmt`/`go vet` clean, `go test ./server/...` passes (or `npm --prefix web run build && npm --prefix web test`).
- Table-driven tests for the logic you added; no network in unit tests.
- New env vars are added to `.env.example` with a comment. Secrets are never logged.
- Wire JSON matches `api/openapi.yaml` exactly (snake_case, same field names, same enums).
- `CLAUDE.md` is updated if you changed architecture or conventions.

## What exists already

| Package | State |
| --- | --- |
| `server/internal/research` | `Searcher` interface, `SearchRequest/Result`, `Finding`, Tavily wire types, `Mock` (fixtures), `FakeTavilyServer`. **No real HTTP client yet.** |
| `server/internal/svggen` | `Generator` interface, `Request/Result`, `Mock` (chart/card/diagram), `CheckSafe`. **No F13 client yet.** |
| `server/internal/blob` | `BlobStore` interface, `AssetKey`, `MemStore`. **No local-disk or R2 driver yet.** |
| `server/prompts` | `system.md`, `turn.md`, `prompts.System()`, `prompts.RenderTurn()` |
| `api/openapi.yaml` | Full REST + WS contract |
| `docker-compose.yml` | server + mongo + web (Dockerfiles expect `server/cmd/server`, `web/package.json`) |

Nothing else exists: no `cmd/server`, no canvas/store/agent/speech/api packages, no web app.

## Dependency graph

```
                 ┌──────────────► WP1 store (Mongo)  ─────────┐
                 ├──────────────► WP2 blob local + svgsafe ───┤
WP0 foundations ─┼──────────────► WP3 Tavily client ──────────┤
 (types, ids,    ├──────────────► WP4 F13 SVG generator ──────┼─► WP6 canvas engine + tools ─► WP7 agent loop ─┐
  config, main)  ├──────────────► WP5 speech (STT) ───────────┤                                                ├─► WP11 integration
                 │                                            └─► WP8 HTTP API + WebSocket ────────────────────┤
                 │                                                                                             │
 (no Go deps) ───┴─► WP9 web shell ───► WP10 SVG viz component ─────────────────────────────────────────────────┘
```

- **WP0 must land first** (small, about half a day). Everything Go depends on its types.
- WP1–WP5, WP9, WP10 can run **fully in parallel** after WP0. WP9/WP10 can start immediately (they only need `openapi.yaml`).
- WP6 needs only the *interfaces* from WP1/WP2/WP4 (use `MemStore`, in-memory store, `svggen.Mock`).
- WP7 and WP8 need WP6's interface; they can start once WP6's interface is set, with a stub behind it.

---

## WP0 — Foundations (Go)

**Owns:** `server/go.mod`, `server/cmd/server/main.go`, `server/internal/config/`, `server/internal/ids/`, `server/internal/canvas/types.go`, `server/internal/canvas/events.go`.

- `config`: load all env vars from `.env.example` into a typed `Config` (stdlib only). Defaults
  as in `.env.example`; `Validate()` lists what's missing per feature (e.g. no `TAVILY_API_KEY` →
  research uses the mock, with a warning).
- `ids`: `NewSession() "s_…"`, `NewTopic() "t_…"`, `NewViz() "v_…"`, `NewAsset() "a_…"`,
  `NewSegment()`. Random, URL-safe, ~10 chars. Matching regexes from the spec (`ids.ValidViz(s)`).
- `canvas/types.go`: Go structs for `Session`, `SessionContext`, `Topic`, `Viz`, `Asset`,
  `TranscriptSegment`, `CanvasSnapshot`. JSON tags must match `openapi.yaml`. `Viz.Data` and
  `Viz.Options` are `json.RawMessage`. Reuse `research.Finding`.
- `canvas/events.go`: `Event{Type, SessionID, Seq, At, Payload}` plus a constant per `ServerEvent`
  type and a payload struct per event (`VizCreated{Viz, NearVizID}`, `VizFocus{VizID, Highlight}`,
  `LayoutUpdated{Version, Placements, RemovedVizIDs, Reason, ClientID}`, …). `CanvasSnapshot.Layout` is a
  `CanvasLayout{Version, Placements}` (see CLAUDE.md "Layout").
  Same for `ClientMessage` types.
- `cmd/server/main.go`: loads config, `slog` JSON logger, `GET /api/health` → `{"status":"ok"}`,
  graceful shutdown on SIGINT/SIGTERM. Wiring of later WPs is left as clearly marked TODOs.

**Accept:** `docker compose up --build server` serves `/api/health`. Round-trip JSON tests: marshal
each type and compare to a golden JSON that matches the spec examples.

---

## WP1 — Persistence (MongoDB)

**Owns:** `server/internal/store/`. **Uses:** WP0 types.

```go
type Store interface {
    CreateSession(ctx, *canvas.Session) error
    GetSession(ctx, id string) (*canvas.Session, error)              // ErrNotFound
    ListSessions(ctx, limit int, cursor string) ([]canvas.Session, string, error)
    UpdateSession(ctx, *canvas.Session) error
    DeleteSession(ctx, id string) error                             // cascades all session docs

    UpsertTopic(ctx, *canvas.Topic) error
    ListTopics(ctx, sessionID string) ([]canvas.Topic, error)
    UpsertViz(ctx, *canvas.Viz) error                                // optimistic: fails if stored version > v.Version
    ListViz(ctx, sessionID string, includeRemoved bool) ([]canvas.Viz, error)
    GetLayout(ctx, sessionID string) (*canvas.CanvasLayout, error)   // empty layout if none
    PutLayout(ctx, sessionID string, *canvas.CanvasLayout) error
    AppendSegment(ctx, *canvas.TranscriptSegment) error
    ListSegments(ctx, sessionID string, sinceSeq int64) ([]canvas.TranscriptSegment, error)
    PutAsset(ctx, *canvas.Asset) error; GetAsset(...); ListAssets(...); DeleteAsset(...)

    NextSeq(ctx, sessionID string) (int64, error)                    // atomic $inc on sessions.seq
    AppendEvent(ctx, canvas.Event) error
    EventsAfter(ctx, sessionID string, afterSeq int64, limit int) ([]canvas.Event, error)
}
```

- Two implementations: `store.Mongo` (driver `go.mongodb.org/mongo-driver/v2`) and `store.Mem`
  (for other WPs' tests). Shared conformance test suite runs against both. Mongo tests are skipped
  unless `MONGO_TEST_URI` is set.
- Collections and indexes as in CLAUDE.md "Persistence & assets". `EnsureIndexes(ctx)` on startup.
- Cursor pagination is opaque (base64 of `created_at|id`).

**Accept:** conformance suite green on `Mem` and on Mongo from `docker compose up mongo`.

---

## WP2 — Blob local driver + SVG sanitizer

**Owns:** `server/internal/blob/local.go`, `server/internal/blob/factory.go`, `server/internal/svgsafe/`.

- `blob.Local{Dir}`: implements `BlobStore` on disk. Atomic writes (temp file + rename). Reject
  keys with `..`, absolute paths or backslashes. `URL()` returns `/api/sessions/{sid}/assets/{aid}/content`
  (the API serves the bytes).
- `blob.New(cfg)`: picks a driver from `STORAGE_DRIVER` (`local` | `mem` | `r2`). `r2` returns
  "not implemented" for now; leave the R2 driver as a documented stub (S3-compatible, `R2_*` vars).
- `svgsafe.Sanitize([]byte) ([]byte, Info, error)`: parse with `encoding/xml`, drop `<script>`,
  `<foreignObject>`, `on*` attributes, any `href`/`xlink:href` not starting with `#`, `javascript:` and
  `data:` URLs (except `data:image/png|jpeg`), `<!ENTITY>`/DOCTYPE. Enforce `ASSET_MAX_BYTES`.
  `Info` returns width/height (from `width`/`height` or `viewBox`) and sha256. Output must pass
  `svggen.CheckSafe`.

**Accept:** malicious corpus in `svgsafe/testdata/` (XSS vectors, XXE, billion laughs, oversize)
all neutralized; the `svggen/testdata/out/*.svg` outputs come through unchanged.

---

## WP3 — Tavily research client

**Owns:** `server/internal/research/tavily.go`.

- `research.Tavily{APIKey, BaseURL, HTTP *http.Client}` implements `Searcher` → `POST {BaseURL}/search`
  with `Authorization: Bearer`, body `SearchRequest.ToTavily()`, response through `FromTavily`.
- Map 401 → `ErrUnauthorized`, 429 → `ErrRateLimited`. Retry 429/5xx up to 2× with jittered
  backoff while respecting `ctx`. Timeout 15 s.
- `research.New(cfg)`: `Tavily` if `TAVILY_API_KEY` is set, else `Mock` (log a warning).

**Accept:** tests against `FakeTavilyServer` cover success, auth failure, rate limit plus retry,
context cancel, and domain filters.

---

## WP4 — F13 SVG generator

**Owns:** `server/internal/svggen/f13.go`, `server/prompts/svggen.md`.

- F13 is an **OpenAI-compatible** endpoint (`F13_BASE_URL`, e.g. `…/v1`, key `F13_API_KEY`).
  Call `POST {base}/chat/completions` with the system prompt from `prompts/svggen.md` and a user
  message describing the `svggen.Request` (title, prompt, style, series/steps, condensed findings,
  width). Model comes from a new env var `F13_MODEL` (confirm the right value with whoever runs the F13 service).
- Extract the first `<svg …>…</svg>` from the reply, then run it through `svgsafe.Sanitize` (WP2) and
  `CheckSafe`. On failure, retry once with the error in the prompt, then fall back to `svggen.Mock`
  and log it.
- Fill `Result` (Name from slugged title, Alt, Width/Height, Sources from findings).
- `svggen.New(cfg)`: `F13` if `F13_API_KEY` is set, else `Mock`.

**Accept:** tests with an `httptest` fake of `/chat/completions` cover a good SVG, SVG wrapped in
markdown fences, unsafe SVG (sanitized or rejected), garbage (falls back to Mock), and timeout.

---

## WP5 — Speech (Gradium STT, optional TTS)

**Owns:** `server/internal/speech/`. **Status: done** (except reconnect-on-drop and TTS).

```go
type Transcriber interface {
    Start(ctx context.Context, opts StreamOptions) (Stream, error)
}
type Stream interface {
    Write(audio []byte) error          // PCM16LE mono 24 kHz (Gradium native rate)
    Results() <-chan Segment           // partial + final; closed when stream ends
    Close() error                      // pad silence, end stream, wait for finals
}
type Segment struct { ID, Text string; StartMs, EndMs int64; Final bool } // no speakers
```

- `speech.Gradium` (`gradium.go` + `segmenter.go`, wire client in `wire.go` with the protocol
  recorded at the top): live STT. Gradium sends single words; the segmenter groups them into
  utterances using its VAD (see CLAUDE.md "Gradium STT notes"). Partials share the ID of their final.
- `speech.Script` (`script.go`): mock `Transcriber` that ignores audio and replays a transcript file
  (`speech/testdata/dogs.txt`) as partials then finals at each line's time.
  **This is how everything else is developed and demoed without a mic or key** (`STT_DRIVER=script`,
  `STT_SCRIPT=…`).
- Transcript file format (`transcript.go`: `ReadTranscript`, `WriteFinal`): one final per line,
  `[+12.3s] text`, time = segment start from the beginning of the audio; `#` comments and blank
  lines ignored; no speaker prefix. `go run ./cmd/stt -o talk.txt talk.wav` writes it from audio
  (several inputs: `-o dir/`), so recorded conversations can be replayed through the agent.
- Not done: reconnect on drop (a dropped connection currently flushes pending words as finals and
  ends the stream); TTS (`agent.say` audio) is optional and out of scope unless time allows.

**Accept:** `Script` drives a test that receives the expected finals in order; the `Gradium` client is
tested against an `httptest` WebSocket fake built from the recorded message shapes, and the
segmenter against a timeline recorded from the live API (`speech/testdata/gradium_timeline.txt`).

---

## WP6 — Canvas engine + agent tools

**Owns:** `server/internal/canvas/engine.go`, `server/internal/canvas/validate.go`, `server/internal/mcp/`.
**Status: basic cut done** — `canvas.Engine`/`Manager` and all tools in the CLAUDE.md table, svg-only.
Not done: `UpdateLayout`/`layout.updated` (store has no layout methods yet), engine eviction,
`svgsafe` (generated SVGs are checked with `svggen.CheckSafe` and rejected if unsafe), the optional
external MCP server.
**Uses:** `store.Store`, `blob.BlobStore`, `svggen.Generator`, `research.Searcher`.

- `canvas.Engine`: one per active session (`Manager.Get(ctx, sessionID)` loads from store on first
  use, evicts when idle). Holds state in memory, applies operations under a mutex, persists through
  `Store`, assigns `seq` and appends to the `events` collection, then publishes to subscribers:
  `Subscribe(afterSeq) (<-chan canvas.Event, unsubscribe)`. Snapshot via `Snapshot()`.
- `validate.go`: validate `Viz.Data` per kind against the shapes in `openapi.yaml` (required fields,
  item caps; e.g. ≤ 50 rows). Errors must be readable by the LLM so it can fix its call.
- `mcp`: a tool registry, `Tool{Name, Description, InputSchema json.RawMessage, Handler}`, with
  `Call(ctx, sessionID, name, args json.RawMessage) (json.RawMessage, error)`. Tools from the CLAUDE.md
  table, plus:
  - `generate_svg(topic_id, title, prompt, style?, series?, steps?)` → `svggen.Generate` →
    `svgsafe` → `blob.Put` → `Store.PutAsset` (origin `agent`) → `create_viz` kind `svg`. Returns
    `{asset_id, viz_id}`.
  - `research` stores findings on the topic and returns condensed findings (title, url, snippet ≤ 300 chars).
- `Engine.UpdateLayout(ctx, LayoutUpdate)`: validates viz ids, upserts placements, bumps version,
  persists via `PutLayout`, emits `layout.updated`. `remove_viz` drops the placement in the same op.
- Tool results are compact JSON; never echo full viz data back to the model.
- Optional: also expose the registry as a real MCP server (`github.com/modelcontextprotocol/go-sdk`,
  streamable HTTP at `/mcp`) so external agents and Claude Code can drive a canvas. Same handlers.

**Accept:** tests with `store.Mem`, `blob.MemStore`, `svggen.Mock`, `research.Mock` cover every tool
(happy path plus a validation error), seq monotonic under concurrency (`-race`), replace keeps the id
and slot, remove keeps history, and snapshot equals the replayed events.

---

## WP7 — Agent loop (Gemini)

**Owns:** `server/internal/agent/`. **Uses:** `mcp` registry, `prompts`, `canvas.Engine`.
**Status: done** for transcript triggers (`Loop.Listen` wires a `speech.Stream` in;
`cmd/transcript-sim` runs a file or audio through it). `user.focus` / `layout.update` /
context-added triggers just need `Loop.Notify(...)` calls from the WS layer (WP8).

- `agent.Model` interface: `Generate(ctx, system string, history []Message, tools []mcp.Tool) (Response, error)`
  where `Response` has text and/or tool calls. Implementations: `Gemini` (`google.golang.org/genai`,
  function calling, `AGENT_MODEL`, `GEMINI_API_KEY`) and `Scripted` (replays canned tool calls, for tests).
- `agent.Loop` per session:
  - triggered by final transcript segments, user context additions, `user.focus` and
    `layout.update` with `reason: "user"`; debounced
    (2.5 s quiet **or** ≥ 25 new words, configurable)
  - single-flight: one turn at a time; inputs that arrive mid-turn get batched into the next turn
  - turn = `prompts.System()` + `prompts.RenderTurn(...)` (last ~40 transcript lines, compact
    canvas state) → tool calls → execute via `mcp.Call` → feed results back → repeat, **max 8 steps,
    60 s timeout**
  - emit `agent.status` (`thinking`/`researching`/`visualizing`/`idle`) through the engine
  - tool errors go back to the model, not to the user; a hard failure emits an `error` event (`retryable`)
- Keep per-session conversation memory small: system + current turn only. Long-term memory is the
  canvas state and topic list, not chat history.

**Accept:** with `Scripted` plus mocks, a test feeds the `dogs.txt` script and asserts topic set →
research → viz created; a later "back to breeds" focuses the existing viz instead of creating a
new one; debounce and single-flight are covered by tests using a fake clock.

---

## WP8 — HTTP API + WebSocket

**Owns:** `server/internal/api/`, wiring in `server/cmd/server/main.go`.
**Uses:** `store`, `canvas.Manager`, `blob`, `svgsafe`, `speech`, `agent`.

- REST: every operation in `openapi.yaml`, with Go 1.22+ `http.ServeMux` patterns, JSON errors in the
  spec's `Error` shape, request size limits, and a CORS allowlist for `localhost:5173`.
- Assets: multipart and raw `image/svg+xml` upload → `svgsafe` → blob → store → `asset.created`.
  Content endpoint sets `Content-Type`, `nosniff`, `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'`,
  `ETag`/304. Deleting a referenced asset returns 409.
- WS `/ws/sessions/{id}` (`github.com/coder/websocket`): on connect send `canvas.snapshot` (or replay
  `after_seq`), fan out engine events, handle `ClientMessage`s, ping/pong. Binary frames → `speech.Stream`
  (started on `audio.start`, closed on `audio.stop`/disconnect); finals → `Store.AppendSegment` +
  `transcript` event + agent trigger. `layout.update` → `Engine.UpdateLayout`. Multiple clients per session are allowed; one audio source at a time (409/`error`).
- Optional: `kin-openapi` request validation in tests against `api/openapi.yaml`.

**Accept:** `httptest` tests for each endpoint (status codes and bodies validated against the spec);
a WS test with `speech.Script` + `agent.Scripted` gets snapshot → transcript → topic.set →
viz.created in seq order; reconnect with `after_seq` replays only the missed events.

---

## WP9 — Web app shell

**Owns:** `web/` except `web/src/viz/`.

- Vite + React + TypeScript strict. `npm run gen:api` = `openapi-typescript ../api/openapi.yaml -o src/api/schema.ts`;
  never hand-write wire types. `vite.config.ts` proxies `/api` and `/ws` (`ws: true`) to
  `process.env.VITE_PROXY_TARGET ?? "http://localhost:8080"` (see CLAUDE.md Docker notes).
- Routes: `/` (list sessions + "New blank canvas" + "New with context") → `POST /api/sessions` →
  `/s/:sessionId`.
- `src/ws/`: typed client; applies events to a reducer (`useReducer` or Zustand) keyed by viz id; tracks
  `seq`; on a gap sends `snapshot.request`; auto-reconnects with `after_seq`.
- Mic: `AudioWorklet` → downsample to 24 kHz PCM16LE → binary frames every ~40 ms; mute/unmute;
  live partial transcript strip.
- Canvas: free-form board placed from `layout.placements`; a new viz without a placement is auto-placed
  (next to `near_viz_id` or in free space) and reported with `layout.update` (`reason: auto`); drag/resize/
  collapse sends `layout.update` (`reason: user`) on drag end; apply `layout.updated` from other clients
  (skip your own `client_id`). `viz.focus` scrolls to the viz, enlarges and highlights it;
  clicking a viz sends `user.focus`. Topic rail lists topics (active/discussed) and clicking one filters or
  scrolls. Agent status pill. Assets drawer with upload (drag and drop SVG) and an "add to canvas" action.
- **Mock mode** (`VITE_MOCK=1`): an in-browser fake server (MSW) that replays a recorded event
  fixture (`src/dev/fixtures/dogs.json`), so FE work never blocks on the backend.

**Accept:** `npm run build` passes; in mock mode a full fixture plays out (topics appear, viz created,
updated, replaced, focused, removed); Vitest covers the reducer (gap → snapshot, replace keeps the slot).

---

## WP10 — SVG viz component

**Owns:** `web/src/viz/`.

- **No charting library.** Every viz is an SVG produced server-side by `svggen` (F13) and served as a
  session asset, so there is exactly one component, not one per kind.
- `<VizCard>`: signature `({ viz, focused, highlight }: VizProps) => JSX`. Renders
  `<img src={content_url} alt={alt}>` — never `innerHTML`, so the SVG cannot execute script.
  `ResizeObserver` for size; the SVG scales to the placement box.
- On `version` change the `content_url` changes: swap the `src`, keyed by `viz_id` so the component
  updates without remounting. Cross-fade the old and new image rather than flashing empty.
- `focused` enlarges and highlights the card; `highlight` is a no-op for now (it was for emphasising
  rows/nodes inside a data-driven chart — keep the prop so the signature is stable).
- Show `sources` as a footer of favicon links. Chrome around the SVG (title, sources, focus ring) is
  ordinary React + CSS: light and dark themes via CSS variables.
- A missing or failed asset shows an inline error card, not a crash.
- Gallery page `/dev/gallery` renders fixture viz in both themes, with an "update" button that swaps
  `content_url` to check the transition.

**Accept:** gallery renders in both themes; Vitest + Testing Library smoke test (renders, survives a
`version`/`content_url` swap without remount, handles a broken asset url).

---

## WP11 — Integration, demo, CI

**Owns:** `.github/workflows/`, `scripts/`, `docs/DEMO.md`.

- CI: `go vet`, `go test -race ./server/...` (with a Mongo service container), `npm ci && npm run build && npm test`,
  plus an OpenAPI lint (`@redocly/cli lint api/openapi.yaml`).
- `scripts/demo.sh`: `docker compose up` with `STT_DRIVER=script` and the mock research/SVG
  generators, so the whole flow runs with **no API keys**.
- End-to-end test (Playwright, mock-free backend with script STT + scripted model): open `/`, new blank
  canvas, script plays, assert a `cards` viz for dog breeds appears and is later focused.

**Accept:** CI green on a PR; `scripts/demo.sh` shows a working canvas at http://localhost:5173.

---

## Open questions (resolve in the WP that hits them)

- **Gradium** wire protocol and supported sample rates (WP5).
- **F13** model name and any non-OpenAI extensions (WP4).
- **Auth**: none for now (local only). If deployed, add an auth layer in WP8 before exposing anything.
- **R2**: signed vs public URLs for `content_url` (later; the driver stub is in WP2).
