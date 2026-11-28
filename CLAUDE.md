# CLAUDE.md — agent context for Discussion Canvas

Read this before changing code. Keep it current when architecture or conventions change.

## What this is

A voice-driven canvas: users talk, a server-side agent loop listens (Gradium STT), works out the
topic, researches it (Tavily), and pushes D3 visualizations to a React frontend. Every
visualization has a stable id so the agent can later focus, update, replace or remove it.

## Repo layout (target)

- `server/` — Go module. Entrypoint `server/cmd/server`. Packages under `server/internal/`:
  - `agent` — the loop, system prompt, LLM client (Anthropic, tool use)
  - `mcp` — MCP tool schemas + handlers (the only way the agent mutates state)
  - `canvas` — per-session state: topics, viz registry, event log; source of truth
  - `speech` — Gradium streaming STT (and optional TTS)
  - `research` — Tavily client
- `web/` — React + TypeScript + Vite. D3 for rendering. `src/viz/<kind>.tsx` = one renderer per viz kind.

## Core flow

1. Client opens `WS /ws/session/{id}` (creates the session if new; optional seed context in the first `session.start` message).
2. Client streams mic audio frames (binary WS messages, PCM16 mono 16 kHz unless Gradium needs otherwise).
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
| `set_topic(title, summary, parent_id?)` | Create or switch the active topic; returns `topic_id` |
| `list_topics()` | Topics discussed so far, status, linked viz ids |
| `research(query, topic_id, max_results?)` | Tavily search; stores results on the topic; returns condensed findings + source URLs |
| `create_viz(topic_id, kind, title, data, options?)` | Validate spec, assign `viz_id`, broadcast `viz.created` |
| `update_viz(viz_id, patch)` | Partial update (data/title/options) — same id |
| `replace_viz(viz_id, kind, title, data, options?)` | Swap content/kind in place — same id, same slot |
| `remove_viz(viz_id)` | Remove from canvas (kept in history) |
| `focus_viz(viz_id)` | Ask FE to bring a viz into focus |
| `get_canvas_state()` | Current topics, displayed viz ids/titles/kinds, focus |

Rules for the agent (encode in the system prompt):
- Don't act on every utterance. Act when a topic is new, clearly shifts, or a question can be answered visually.
- Prefer `update_viz`/`replace_viz` over creating near-duplicates. Check `get_canvas_state` first.
- Research before visualizing factual content; carry source URLs into the viz spec.
- When the conversation returns to an earlier topic, `focus_viz` the existing viz instead of re-creating it.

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

Viz kinds (start small, extend by adding a server-side validator + `web/src/viz/<kind>.tsx`):
`bar`, `comparison_table`, `cards` (e.g. dog breeds with image + attributes), `timeline`,
`tree`, `network`, `map`, `scatter`.

## WS protocol (server → client events)

JSON envelope: `{ "type": string, "session_id": string, "seq": number, "payload": {...} }`.
`seq` is monotonic per session so clients can detect gaps and request `canvas.snapshot`.

- `transcript.partial` / `transcript.final`
- `topic.set`
- `viz.created` / `viz.updated` / `viz.replaced` / `viz.removed` / `viz.focus`
- `agent.status` (`idle` | `thinking` | `researching`)
- `canvas.snapshot` (full state; sent on connect/reconnect)

Client → server: `session.start {context?}`, binary audio frames, `audio.stop`, `canvas.snapshot.request`,
`user.focus {viz_id}` (so the agent knows what the user is looking at).

## Conventions

- **Go**: stdlib-first (`net/http`, `log/slog`, `context`). Pass `context.Context` everywhere; cancel
  agent turns and STT streams on session close. Errors wrapped with `fmt.Errorf("...: %w", err)`.
  `gofmt` + `go vet` clean. Table-driven tests next to code.
- **Canvas state is the source of truth.** The frontend only renders what events say; it never invents ids.
  Only MCP tool handlers mutate canvas state.
- **React**: function components + hooks, TypeScript strict. D3 owns the inside of an SVG via a ref;
  React owns layout. Renderers must handle `update` without remounting (keyed by `viz_id`, animate on `version` change).
- Shared protocol types: keep Go structs and `web/src/ws/protocol.ts` in sync; change both in the same commit.
- Secrets only via env (`.env`, see `.env.example`). Never log API keys or raw audio.
- Model id comes from `AGENT_MODEL` (default `claude-opus-5-5`).

## Commands (fill in once scaffolded)

```bash
docker compose up --build      # full local stack; secrets from .env (server only)
```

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
