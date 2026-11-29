# CLAUDE.md — agent context for Discussion Canvas

Read this before changing code. Keep it current when architecture or conventions change.
Building a piece of the system? Pick a work package in [`docs/IMPLEMENTATION.md`](docs/IMPLEMENTATION.md).

## What this is

Campfire is a voice-driven canvas. A server-side agent loop reads live speech (Gradium STT)
or replayed transcripts, researches the topic (Tavily), and publishes visualizations to React.
Dropped documents can also start an agent turn. Every visualization keeps a stable id across
updates so the agent can focus, replace, or remove it later.

## Repo layout

- `server/prompts/` — LLM prompts as `.md` files (embedded; see Prompts below)
- `server/` — Go module. Entrypoint `server/cmd/server`. Packages under `server/internal/`:
  - `agent` — `Loop` per session: `Listen(ctx, speech.Stream)` / `OnSegment(seg)` → debounced
    (1.2 s quiet or ≥ 25 words; `AGENT_QUIET_MS` / `AGENT_MIN_WORDS`). The agent does **not** wait
    for a speaker to finish: a turn started mid-sentence shows the live partial under "Still speaking"
    and tells the agent to act on it now. `AGENT_WAIT_FOR_SPEAKER=1` (`Config.WaitForSpeaker`) brings
    back the old holding: partial words restart a pending turn's quiet timer for ≤ 10 s
    (`AGENT_MAX_HOLD_MS`), the "Still speaking" section says research only, don't draw yet.
    Batching (`agent/batching.go`; Gradium punctuates, rules apply once a line ended in `.?!`):
    the word trigger waits for a sentence end; a line without end punctuation waits 2× quiet,
    a question ½×; filler-only input ("yeah", "okay") starts no turn.
    An utterance running ≥ 6 s with no pause (`AGENT_LONG_SPEECH_MS`) starts an early turn from the
    partial if the agent is idle — an ordinary turn with every tool; with `AGENT_WAIT_FOR_SPEAKER=1`
    it gets research/read tools only and is cancelled (`superseded`) as soon as that sentence is final. Single-flight turns, ≤ 8 model steps, 60 s timeout, `agent.status`
    events. A step's tool calls run in parallel (≤ `MaxParallelTools`), except `set_topic`s,
    calls on the same `viz_id`, and new viz with the same topic + title, which keep model order.
    Each turn logs `agent turn` (trigger, waited_ms, per-step model/tool ms; `Config.OnTurn` hook).
    Models: `Gemini` (genai, function calling; `AGENT_THINKING`, default `low`; `default` = the model's own), `Scripted` for tests.
  - `mcp` — tool registry (schemas + handlers; the only way the agent mutates state)
  - `canvas` — `Engine` per session (via `Manager`): state + persist + gapless `seq` events +
    `Subscribe(afterSeq)`; source of truth
  - `speech` — STT: `Transcriber` → `Stream` (`Write` audio, `Results()` partial/final `Segment`s, `Close`).
    `Gradium` (live) and `Script` (replays a transcript file). No speaker attribution.
    Gradium finals carry `LatencyMs` (audio received → final emitted); each stream logs
    `transcript latency` p50/p90/max when it ends.
    `go run ./cmd/stt -o talk.txt talk.wav` (from `server/`) turns audio into a transcript file.
  - `research` — Tavily client (`Searcher` = /search, `Extractor` = /extract; `Mock` + `FakeTavilyServer` for tests/offline). Spec: `docs/tavily-api.md`
  - `svggen` — F13 SVG generation (`Generator` interface; deterministic `Mock`; `CheckSafe` sanitizer check)
  - `store` — MongoDB persistence (sessions, topics, visualizations, transcript, asset metadata)
  - `blob` — `BlobStore` interface for SVG bytes; `local` (disk), `r2` (Cloudflare R2 via S3-compatible API), and `mem` drivers
  - `api` — REST handlers implementing `api/openapi.yaml`; `Live` (`ws.go`) serves
    `WS /ws/sessions/{id}`: snapshot or `after_seq` replay, event fan-out, one agent `Loop` per
    session (kept 60 s after the last client leaves), one mic owner per session (a reconnect with
    the same `audio.start` `mic_id` takes its stream over), audio → `Loop.StartListening`.
    Browser side: `web/src/audio/mic.ts` buffers ≤ 10 s while the socket is down; `attach(newWs)` resumes.
    Documents: `POST /api/sessions/{id}/documents` (`api/documents.go`, multipart `file` + `note`)
    takes a dropped file — PDF/images go to the model as attachments, `.docx`/text formats are
    extracted to text — records it as a session context entry (`canvas.DocumentRef`, status
    reading → ready/failed, `document.updated` events) and calls `Live.ReadDocument`. The loop
    (`agent/document.go`) runs a document turn ahead of pending speech: a no-tools summary call
    (`prompts/document-summary.md`; the summary becomes the entry's text, so later turns see it under
    Session context — the bytes are not kept) in parallel with an agent turn whose prompt holds the
    document and asks for 2–8 slides (`DocumentTurnTimeout`, default 2 min).
    Pictures in the document (`api/docimages.go`: the image itself, `.docx` `word/media`, JPEG and
    8-bit RGB/grey Flate bitmaps in a PDF — no PDF library, vector art isn't found; ≤ 12, ≥ 48 px,
    deduped) are stored as session assets (`origin: document`, `document_id`) **before** the turn,
    listed on `DocumentRef.Images`, attached to both model calls and named by asset id in the prompt.
    Sessions: `GET /api/sessions` lists canvases newest first (`nonempty=true` leaves out the ones
    with no topics and no viz), `DELETE /api/sessions/{id}` removes one with everything on it
    (children first, then the session doc, on a context detached from the request; stops its live
    loop and drops the cached engine), and `POST /api/sessions` collects leftovers — see Housekeeping.
    The host-only `dc_owner` cookie identifies the caller for the listing, session and document
    routes, and WebSocket upgrade (`api/owner.go`). Only its SHA-256 is persisted on the session.
- `web/` — React + TypeScript + Vite. Standalone SVG assets display via `<img>`.
  `src/viz/` uses D3 to lay out infographic JSON and React to render the SVG, including F13 images.
  `src/ui/SessionRail.tsx` is the left-edge hairline that expands on hover into the recent canvases,
  each row with an × that deletes it. The list (`nonempty`) is prefetched on mount at
  `priority: 'low'`, so the browser orders it behind `POST /api/sessions` and the WS handshake
  without the rail holding it back on a timer; hover refetches it when stale (30 s).
  Dropping files anywhere on the window uploads them: `src/ui/FileDropOverlay.tsx` veils the page
  while a file-carrying drag is over it (window-level `dragenter`/`dragover`/`drop`, counted, with a
  900 ms `dragover` heartbeat so a swallowed `dragleave` can't strand the overlay) and hands the
  files to `src/session/uploads.ts`, which posts them to `POST /api/sessions/{id}/documents` one at
  a time (`session/documents.ts`, `XMLHttpRequest` for upload progress) — each one starts an agent
  turn, so they must not race. `src/ui/UploadStatus.tsx` prints one self-clearing line per *stage*
  in the bottom-left corner — counts, never file names or a server's error text (failures go to the
  console): `uploading 2 documents 40%` (by bytes), then `reading 2 documents…` and `2 documents
  read` / `1 document upload failed`, the last two from the `document.updated` events (matched by
  `Document.id`, or by name for the `reading` event, which the server emits inside the upload
  request and so can beat its own 202).
- `api/openapi.yaml` — **the FE↔server contract** (REST + WebSocket message schemas). Change it first,
  then server and web, in the same commit. Generate FE types with `openapi-typescript`.

## Core flow

1. Client creates a session with `POST /api/sessions` (empty body = blank canvas; optional seed
   context), routes on the returned session id, then opens `WS /ws/sessions/{sessionId}`.
   Reopening an existing canvas = same id: `GET /api/sessions/{id}` + WS (server sends `canvas.snapshot`).
2. Client streams mic audio frames (binary WS messages, PCM16 LE mono **24 kHz**, Gradium's native rate).
3. Server forwards audio to Gradium STT; receives partial + final transcript segments.
4. Final segments are appended to the session transcript. The agent loop is triggered by
   final segments, debounced (1.2 s after speech stops, or N new words), never per partial;
   partials only delay a pending turn while someone is still talking.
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
| `set_topic(title, summary, parent_id?)` | Create or switch the active topic (reuses one with the same title); returns `topic_id`. Usually not needed first: research/draw tools take `topic` (a title) instead of `topic_id`, finding or creating it (`mcp/topic_title.go`), which saves a model step |
| `list_topics()` | Topics discussed so far, status, linked viz ids |
| `research(query, topic_id, max_results?, recency?, news?, deep?)` | Tavily search (`recency` = day/week/month/year, `news` = news sources, `deep` = advanced depth); stores results on the topic (dedup by URL); returns condensed findings + source URLs |
| `read_url(urls, topic_id, focus?)` | Tavily extract of known pages (user-mentioned or seed-context URLs); with `focus` only the relevant passages; stored on the topic like findings. Offered only when `mcp.Deps.Extractor` is set |
| `get_topic_context(topic_id)` | The topic's research context file (Markdown) — for topics not already in the turn input |
| `create_viz(topic_id, kind, title, data, options?)` | Validate spec, assign `viz_id`, broadcast `viz.created`. Only kinds the canvas draws (`infographic`, `svg`, `html`); older kinds still load from the store but the agent can't create them |
| `update_viz(viz_id, patch)` | Partial update (data/title/options) — same id |
| `replace_viz(viz_id, kind, title, data, options?)` | Swap content/kind in place — same id, same slot |
| `get_viz(viz_id, version?)` | Read the latest or a specific historical revision |
| `remove_viz(viz_id)` | Remove from canvas (kept in history) |
| `focus_viz(viz_id)` | Ask FE to bring a viz into focus. A turn that launched more than one viz also emits this by itself, for the first viz it launched — see Focus below |
| `show_image(topic_id, title, asset_id, caption?)` | Put a stored picture (from a dropped document) on the canvas as a slide of its own, unchanged: an `svg`-kind viz whose data points at the asset (PNG/JPEG too). Ready at once. Offered when `mcp.Deps.Assets` can read assets; agent-drawn assets are refused |
| `get_canvas_state()` | Current topics, displayed viz ids/titles/kinds/placements, focus |
| `start_page(topic_id, title, kind?, subtitle?, hero_prompt?)` | Announce a pending slide before research finishes and return its `viz_id`. For an infographic, `hero_prompt` starts the lead illustration while research runs. Pass the returned id to the drawing tool to fill that slide. A page the turn announced but never filled (research failed, model moved on) is removed when the turn ends (`agent/unfilled.go`) rather than left spinning. |
| `generate_svg(topic_id, title, prompt, design_brief?, style?, series?, steps?, viz_id?, edit?)` | Create or revise an SVG visualization **in the background**: returns `{viz_id, version, status: "generating"}` at once; the job publishes `viz.replaced` (`status: ready`) or `viz.updated` (`status: failed`). For illustrated comparisons, Gemini plans the table, Espresso draws each icon, and the server assembles the SVG. With `viz_id` + `edit` (the user's request, e.g. "add the French Bulldog") the planner edits the comparison stored in the viz data (`comparison`) instead of starting over: other rows stay, unchanged icons are reused (`SVGComposer` icon cache), and added/changed rows are highlighted in the accent colour. |
| `generate_infographic(topic_id, title, prompt, design_brief?, hero_prompt?, viz_id?, edit?)` | Publish structured JSON for D3, then draw every F13 illustration at once (lead first in launch order), publishing each as it finishes. All illustrations are SVG (F13 `photo` is not used). Edits reuse unchanged assets and keep the visualization id. Stored pictures go on the page unchanged: `hero_asset_id` leads with one, `images` (`asset_id` + `caption`) offers them to the planner as `document_images`, whose icons carry the prompt `asset:a_…` and are bound to the asset instead of drawn (`mcp/document_images.go`; an `asset:` icon the page wasn't given is dropped). An icon may name a brand's Simple Icons slug (`logo`): the job fetches the real logo (`internal/logo`, `LOGO_URL`, default `https://cdn.simpleicons.org`, `off` to disable; padded, sanitized, stored as an asset with prompt `logo:<slug>`) instead of calling F13, and draws the icon's `prompt` when the brand has none. With `hero_prompt` the lead illustration starts drawing at once, in parallel with layout planning (`Plan.SetHero`), instead of waiting for the plan. Logs `infographic planned` (ms, revised) and `infographic layout published` (plan_ms). At most 20 new drawings per page, hero included (`Plan.CapIllustrations`); F13 runs ≤ `F13_MAX_CONCURRENT` (6) requests at once per key and heroes move ahead of item requests (`svggen.Request.Priority`); the rest is FIFO, except that retries go first, oldest request (so oldest slide) first. |

Implemented in `server/internal/mcp`; the agent loop sets `agent.status` (researching / visualizing) per tool call.

Infographic item icons can specify a Simple Icons slug. The server fetches the logo through
`internal/logo` and stores it as a session SVG asset. `LOGO_URL=off` disables lookup; missing
or unavailable logos fall back to the icon's drawing prompt.

**Async SVG generation.** Drawing takes up to a minute, so `generate_svg` doesn't block the agent
turn: the handler creates a placeholder viz (`Engine.CreatePendingViz`, data `{}`) or flags an
existing one (`Engine.MarkVizGenerating`), returns, and a goroutine bounded by
`mcp.Deps.BackgroundContext` draws it (`runSVGJob` in `mcp/svg_asset.go`), then
`ReplaceVizIfVersion` (or `FailViz`); a viz edited or removed meanwhile wins and the drawing is
discarded. The turn ends and the loop keeps listening. The turn prompt marks such viz
`generating for Ns` / `failed: reason`, and a repeat `generate_svg` for a generating viz (same
`viz_id`, or same topic + title) returns the running job instead of starting another. Each status
change is a new viz version (versions are immutable in the store). On engine load a viz left
`generating` by a dead process shows as `failed`. Without `BackgroundContext` (tests) the tool blocks.

Agent behaviour rules live in the system prompt, `server/prompts/system.md`.

## Prompts

All LLM prompts are Markdown files in `server/prompts/`, embedded via `go:embed` (package `prompts`).
Edit the `.md` files; never inline prompt text in Go.
- `system.md` — agent loop system prompt (when/how to act, tool usage rules)
- `turn.md` — per-turn input (`text/template`, data = `prompts.Turn`): context, canvas state, transcript; a dropped document on its turn
- `document-summary.md` — reads and summarises a dropped document (`text/template`, data = `prompts.Document`)
- `svggen.md` — generator prompt (`text/template`, data = `prompts.SVGGen`): subject, art direction, data, and research
- `svg-composition.md` — Gemini planning rules for illustrated SVG comparisons
- `infographic.md` — Gemini planning rules for D3 layouts and F13 icon prompts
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
    Status, StatusDetail string // "generating" | "failed" (+ reason) | "ready"/"" — see Async SVG generation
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

The React canvas displays `svg` and `infographic` visualizations. A standalone SVG uses
`{asset_id, content_url}`. An infographic uses `{layout, items, icons}` with optional description,
unit, `series` and `hero_icon_id`. D3 draws `bar`/`range` as real charts on one shared axis
(items carry `value`, `low`/`high`, or per-series `values`), `comparison` as a criteria matrix
(items carry `facts`), `map` as pins at real `lat`/`lon` over OpenStreetMap tiles (Web
Mercator, attribution shown; `route` joins them in order; the server geocodes each item's
`address` with Nominatim — `internal/geocode`, `GEOCODER_URL`, `off` to disable — before
publishing, keeping the planner's guess when the lookup fails or lands > 10 km away), and the hero as a large header
illustration. Items reference F13 asset
slots by `icon_id`. Dev gallery: `web/fixtures.html` on the Vite dev server. Once planned, the layout and slot statuses
arrive as `viz.updated` events under the same visualization id. The React canvas loads each drawing
as an SVG `<image>` when its slot is ready. Pending slots display skeletons, and failed slots
fall back to monograms. Live canvas pages use a common base width and
alternate infographic treatments in creation order. Standalone drawings retain their aspect
ratio, and infographic heights follow their content. The page heading (`ui/CanvasHeading.tsx`) has
three states: the app name as a corner watermark on a blank canvas, with the waveform
(`ui/Waveform.tsx`, its one placement) filling the middle; then, as `topic.set` arrives, the
waveform fades out for good and the topic title writes itself across the middle a word at a time;
then the title flies to the corner and the app name fades out under it. That last step waits for
the title's **moment** (`ui/titleMoment.ts`, `titleMomentAtom`): the agent names the topic and calls
`start_page` in one tool step, so `topic.set` and the first `viz.created` arrive milliseconds apart
and the title would never be read. A title arriving to an empty canvas therefore keeps the middle
of the page for ~4.5 s, and `InfiniteCanvas`'s `veiled` prop holds the content behind it (items are
still placed and the camera still flies — only the paint waits, and the canvas background stays
up). A session reopened onto work already drawn gets no moment.
A new visualization supplies the heading for its page, and the heading
moves to the top when the SVG or infographic layout is available. The standalone test bench
renders SVGs, existing `html` pages, and structured infographics with progressive icon updates;
its infographics use the same React/D3 renderer, bundled into
`server/cmd/transcript-sim/static/` by `npm --prefix web run build:bench` (re-run and commit after
changing `web/src/viz/`). The infographic planner gets one revision round when its plan is invalid
or reads as text (`infographic.Plan.Critique`: comparison without facts, no hero illustration).

## Persistence & assets

- **MongoDB** (local via docker compose, `MONGO_URI` / `MONGO_DB`) is the durable store. Collections:
  `sessions`, `topics`, `visualizations` (current version + `version`), `layouts` (one per session),
  `visualization_versions` (archived edit snapshots), `transcript_segments`,
  `events` (per-session log keyed by `seq`, for WS replay), `assets` (metadata only).
  Every document carries `session_id`; index on `(session_id, …)`. In-memory canvas state is a
  cache rebuilt from Mongo when a session is reopened.
- **Housekeeping.** Every load of a blank canvas creates a session, so `POST /api/sessions` sweeps
  in the background (`sessionHandlers.collectEmpty`): untitled canvases with no topics and no viz,
  `updated_at` older than 30 min, at most 25 per call, oldest first — never the one just created,
  never one with content, never one that is live (`Live.IsLive`, true while a client is connected
  and 60 s after). `Store.EmptySessionIDs` finds them; the API decides and calls `DeleteSession`.
- **Assets** are per-session SVG or PNG images, API under
  `/api/sessions/{id}/assets`. Bytes go through `blob.BlobStore`
  (`Put/Get/Delete/URL`, key = `sessions/{session_id}/assets/{asset_id}.{svg,png}`):
  - `STORAGE_DRIVER=local` → `ASSETS_DIR` on disk (docker volume `assets`)
  - `STORAGE_DRIVER=r2` → Cloudflare R2 (S3-compatible SigV4 client; `R2_*` env vars; `URL()` uses `R2_PUBLIC_BASE_URL` when set, otherwise falls back to `/api/sessions/{sid}/assets/{aid}/content`)
  Callers never touch the driver directly; the FE only uses `content_url`.
  Generated assets store `generation_prompt` and `blob_key` in MongoDB. Each SVG edit saves a new
  asset so earlier visualization versions still reference their original bytes. The frontend can
  list available versions and request a revision through the visualization GET endpoint.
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
- A dropped connection (network, or Gradium ending the session) is survived: pending words are
  flushed as finals, audio is buffered (≤ 30 s), and the stream reconnects with backoff
  (0.25 → 8 s, 6 attempts); times continue from the audio already sent. pcm only.
- Times continue across streams too: start each stream with `Loop.StartListening`, which sets
  `StreamOptions.OffsetMs = Engine.TranscriptEndMs()`.

## WS protocol

Source of truth: `ClientMessage` / `ServerEvent` in `api/openapi.yaml`. Frontend quick guide:
[`docs/frontend-integration.md`](docs/frontend-integration.md) — keep it in sync with the spec.
Envelope `{ type, session_id, seq, at, payload, ephemeral? }`; `seq` is monotonic and gapless per
session across persisted events — on a gap send `snapshot.request`, or reconnect with
`?after_seq=N` for replay from the `events` collection. `ephemeral: true` events (partial
transcripts, one per word) are live-only: not stored, not replayed, they reuse the latest `seq`
and must be ignored for gap detection.

- Server → client: `canvas.snapshot`, `transcript` (partial/final), `transcript.replay.status`, `topic.set`, `topic.updated`,
  `viz.created|updated|replaced|removed|focus`, `layout.updated`, `asset.created|deleted`, `agent.status`,
  `agent.say`, `document.updated`, `error`, `pong`.
- Client → server: binary PCM16 audio frames, `audio.start`, `audio.stop`, `transcript.replay.start {script}`,
  `transcript.replay.stop`, `user.focus {viz_id}`,
  `layout.update {placements, reason, client_id}`, `snapshot.request`, `ping`.
- Replies meant for one client (`pong`, per-message `error`s such as `audio_busy`,
  `unknown_viz`, `invalid_message`) are sent only to it, `ephemeral: true`. STT is chosen with
  `STT_DRIVER` (gradium | script | off); allowed browser origins with `WS_ORIGINS` (which
  `run-local.sh` widens to the port the web container got, so a busy 5173 still connects).
- React **Replay** (`/?replay=1`) opens a canvas with the mic off and one dialog over it
  (`ui/TranscriptReplay.tsx`): a demo conversation, a paste (which plays at once) or a typed script
  plus Play. It is a one-shot — the first `playing` status closes it for good, and only a reload
  brings it back; a rejected script (`replay_invalid`/`replay_busy`) keeps it up with the reason.
  The waveform fills the middle of a replay canvas as it does a live one, drawn from a stand-in
  level (`Waveform` `simulate`) since there is no mic, and retiring on the same cue — the first
  topic title. The dialog sits in the lower half so the strip keeps the middle.
  Timed scripts run on the live
  server and append final segments through `Loop.AddSegment`. Replay and audio share a session input
  slot. Disconnecting cancels future lines. Progress replies are private and ephemeral.
  While a script plays, each committed line goes up as a subtitle across the foot of the canvas
  (`ui/ReplaySubtitles.tsx`, fed by the session's own `transcript` events); the band is reserved from the camera through `cameraBottomInsetAtom`,
  which shortens the view every fit and flight works in, so a focused slide is framed above the
  words rather than behind them. Nothing reserves it on the live canvas.
  A `[+1.5s]`-stamped line is committed exactly as written; an unstamped one is paced as speech
  (`api/replay_pace.go`): split at sentence, then clause, then word boundaries into pieces of
  ≤ 15 words / 90 chars, each committed as its own final segment and each given the time it takes
  to say (`speechWordTime`, 0.45 s a word — the knob for how fast replay reads, floored at 1.5 s
  a piece). So a pasted conversation plays at about its original speed, every piece is a
  readable subtitle, and the agent sees utterance-sized segments like the live transcriber's
  instead of one paragraph.

### Focus — which viz the camera is on

Drawing is asynchronous and a turn often launches two or three visuals, so the jobs finish in an
order nobody chose. Without a signal the canvas lands on whichever drew first, which is not the one
answering the question just asked.

1. **The server names the lead.** A turn that launched more than one viz emits `viz.focus` for the
   first one in the model's call order — the prompt already orders a batch "immediate question
   first" (`agent/lead.go`, declared from a `defer` in `executeTurn` so it goes out once per turn,
   however the turn ends). A single-viz turn names nothing: there is only one picture coming.
2. **The FE holds a focus it cannot honour yet.** `viz.focus` usually names a viz that has not
   drawn, so `pendingFocusAtom` (`web/src/canvas/atoms.ts`) keeps it — one slot, not a stack, since
   the camera can only be in one place and a second request supersedes the first. It is spent on
   that viz's first picture, and cleared if the viz is removed, fails with nothing drawn, or a
   snapshot replaces the canvas.
3. **A held focus outranks arrivals.** A picture arriving unclaimed takes the camera
   (`focusArrivalAtom`); while a focus is held, only the viz it names does, so the rest of the batch
   takes its places on the canvas quietly.
4. **Each slide gets ten seconds before the camera moves on.** Drawings land seconds apart, so the
   camera used to jump to each as it arrived and nothing could be read. A slide flown to holds the
   camera for `MIN_DWELL_MS` (10 s, from the start of the flight); a picture arriving inside that
   window joins `focusQueue` and is flown to when the window closes, each one then holding the
   camera for its own ten seconds. The queue is ids, looked up again at the front and skipped if the
   slide has left the canvas; re-fitting the slide already in view (a layout or an illustration
   landing on it) does not restart its dwell. `viz.focus` for a viz already on the canvas, and the
   awaited lead's arrival, go to the **front** of the queue — next, but not by cutting a slide
   short. Deliberate moves skip the queue and empty it (`focusItemAtom`): a tile picked in the
   overview, the slide a snapshot opens on, the first picture on a blank canvas. Removing the slide
   in view hands the camera on at once, since there is nothing left to read.

`user.focus` is **not** sent by the React canvas (only by the test bench), so `user_focus` in the
turn prompt always reads "(nothing in particular)". Deliberate: with free pan and zoom there is no
reliable reading of which slide a user is on. `agent_focus` is in `get_canvas_state`, not the turn
prompt. The `highlight` array on `viz.focus` is dead weight from the old `cards` kind — nothing
sends it and the FE ignores it.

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

FE side: `canvas/atoms.ts` flags `layoutDueAtom` whenever it places, re-sizes or (via
`commitMoveAtom`, on drag end) moves something; `ws/useLayoutSync.ts` waits 250 ms for the canvas to
settle and sends **every** placement in one message (`placementsOf`, `z` = array index), stamped with
the per-tab `ws/clientId.ts`. Inbound `layout.updated` from another tab goes to `applyLayoutAtom`
(`x`/`y` and z-order; sizes come from the content, never from a stored `w`/`h`). `canvas.snapshot`
restores positions from `layout.placements` and only cascades the viz that have none — so a drag
survives a reload.

## Git workflow — many people (and agents) work on this repo at once

- **Commit and push to `main` early and often** — small, self-contained commits, pushed as soon as
  they build and tests pass. Don't sit on local work; long-lived local changes cause painful conflicts.
- Before every push: `git pull --rebase origin main`, re-run `(cd server && go test ./...)` (and the web build
  if you touched `web/`), then `git push origin main`. If the push is rejected, pull --rebase again and retry.
- Stage only the files you changed (`git add <paths>`, never `git add -A`) — the working tree may hold
  other people's or other agents' uncommitted work.
- Never force-push `main`. Resolve conflicts by rebasing, keeping both sides' intent.
- Contract changes (`api/openapi.yaml`, `web/src/ws/protocol.ts`, Go protocol structs) land in one
  commit and get pushed immediately so others build against the new shape.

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
- F13 accepts one key or a comma-separated list in `F13_API_KEY`. Requests and retries are queued
  in round-robin order. Each key has its own queue, 550 ms request spacing, and concurrency limit.
  A lead drawing still waiting after `F13_HEDGE_AFTER_MS` (20 s by default) can also start on a free
  slot on a second key. The first successful response wins.
- Model id comes from `AGENT_MODEL` (default `gemini-3.8-flash`; client uses Gemini API v1, so preview-only models 404).

## Commands

```bash
./run-local.sh                 # server + mongo + web via compose (-s server only, -l logs, -b +test bench, -d stop, -w wipe)
docker compose up --build      # same stack without the helper
```

Mongo is exposed on `127.0.0.1:27017` for Compass/mongosh. Data persists in the `mongo-data`
and `assets` volumes (`docker compose down -v` wipes them).

Docker notes: `server/Dockerfile` builds `./cmd/server` into a distroless image (listens on `$PORT`,
8080 in the container). `web/Dockerfile` runs the Vite dev server on 5173 with `./web` bind-mounted.
`web/vite.config.ts` must proxy `/api` and `/ws` (with `ws: true`) to `process.env.VITE_PROXY_TARGET`
(fallback `http://localhost:8080`). Never pass API keys to the web container or bake them into images.

```bash
# From the repo root. See README.md for loading .env before starting the backend.
(cd server && go run ./cmd/server)
(cd server && go test ./...)
(cd server && go run ./cmd/transcript-sim -script cmd/transcript-sim/testdata/dogs.txt)
(cd server && go run ./cmd/transcript-sim -serve :8090)  # browser bench
(cd server && go run ./cmd/stt -o talk.txt talk.wav)     # audio → transcript file
tools/voice/run.sh transcripts/campfire-demo-transcript.txt -o tools/voice/out/demo.wav  # transcript → voices (Gradium TTS)
tools/voice/run.sh record tools/voice/out/demo.wav  # play it into a live canvas in Chrome, record an MP4
# Live microphone into a running server: http://localhost:8080/dev/mic
npm --prefix web ci
npm --prefix web run dev       # frontend (Vite)
```
