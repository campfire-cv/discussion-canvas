# Discussion Canvas

A live, voice-driven canvas. Start a discussion (with or without seed context), talk, and an
agent listens in, figures out what you're discussing, researches it, and keeps a canvas of
live-generated SVG visualizations in sync with the conversation.

> Status: empty scaffold. Only docs and config exist so far — see [CLAUDE.md](CLAUDE.md) for the
> architecture and conventions to build against, and [docs/IMPLEMENTATION.md](docs/IMPLEMENTATION.md)
> for the work-package plan to hand to agents.

## How it works

```
 Browser (React)                              Go server
 ┌──────────────────────┐   mic audio (WS)   ┌───────────────────────────────────────────┐
 │ Mic capture          │ ─────────────────▶ │ Gradium STT  ──▶ transcript segments       │
 │                      │                    │                        │                   │
 │ Canvas               │   canvas events    │                        ▼                   │
 │  ├─ viz#v_a1 (focus) │ ◀───────────────── │ Agent loop (LLM + MCP tools)               │
 │  ├─ viz#v_b2         │       (WS)         │  ├─ set_topic / list_topics                │
 │  └─ viz#v_c3         │                    │  ├─ research          ──▶ Tavily            │
 │                      │   agent voice      │  ├─ create/replace/update/remove_viz        │
 │ Topic / history rail │ ◀───────────────── │  ├─ focus_viz                              │
 └──────────────────────┘  (optional TTS)    │  └─ get_canvas_state                       │
                                             │ Session store: topics, research, viz specs │
                                             └───────────────────────────────────────────┘
```

1. **Start a canvas** — empty, or with context (text, links, a prompt such as "we're choosing a dog breed").
2. **Listen** — browser streams mic audio to the server; Gradium transcribes it in real time.
3. **Agent loop** — on each meaningful chunk of transcript the agent decides whether to act, using MCP tools to:
   1. decide / update the current **topic**
   2. **research** it with Tavily
   3. build a **visualization spec** (e.g. breeds of dogs → comparison chart of size, energy, shedding)
   4. **push** it to the frontend
   5. as the conversation moves on, pick up **new topics** and add more visualizations
   6. track **which topics were discussed and what is displayed**
   7. address every visualization by **id** to **focus**, **update**, **replace** or **remove** it

## Stack

| Layer | Tech |
| --- | --- |
| Frontend | React + TypeScript (Vite); renders SVG returned by the viz API |
| Backend | Go — HTTP + WebSocket server, agent loop, in-process MCP tool server |
| LLM | Google Gemini (function calling) |
| Research | [Tavily](https://tavily.com) search API |
| Speech | [Gradium](https://gradium.ai) streaming STT (and optional TTS) |
| Database | MongoDB (local container) |
| Asset storage | SVG files per session via a blob connector — local disk now, Cloudflare R2 later |

## API

The frontend ↔ server contract is [`api/openapi.yaml`](api/openapi.yaml) (OpenAPI 3.1): REST for
sessions, canvas state and per-session SVG assets, plus schemas for the WebSocket messages.
`POST /api/sessions` with an empty body starts a blank canvas; everything else is keyed by session id.

## Planned layout

```
server/            Go module
  cmd/server/      main: HTTP + WS entrypoint
  prompts/         LLM prompts as .md files (embedded with go:embed)
  internal/agent/  agent loop, prompt, LLM client
  internal/mcp/    MCP tool definitions + handlers
  internal/canvas/ session state: topics, viz registry, event log
  internal/speech/ Gradium STT/TTS clients
  internal/research/ Tavily client
web/               React + Vite app
  src/canvas/      canvas layout, focus handling
  src/viz/         SVG viz display (asset_id → content_url)
  src/ws/          WebSocket client + protocol types
```

## Getting started

```bash
cp .env.example .env   # fill in GEMINI_API_KEY, TAVILY_API_KEY, GRADIUM_API_KEY
```

### Run with Docker Compose

```bash
./run-local.sh        # starts Docker/colima if needed, builds, waits for /api/health
./run-local.sh -s     # server + mongo only
./run-local.sh -l     # start, then follow logs
./run-local.sh -d     # stop (-w also wipes the mongo + assets volumes)
```

It creates `.env` from `.env.example` on first run, skips `web` until `web/package.json` exists,
and moves to the next free host port if one is busy (e.g. 8080 → 8081). Plain
`docker compose up --build` works too.

- Server: http://localhost:8080 (`SERVER_PORT`) — gets all secrets from `.env`.
- MongoDB: `mongodb://localhost:27017` (`MONGO_PORT`, bound to localhost); data in the `mongo-data` volume.
- SVG assets: `assets` volume (`STORAGE_DRIVER=local`).
- Web (Vite dev server, live reload from `./web`): http://localhost:5173 (`WEB_PORT`) — gets no secrets;
  proxies `/api` and `/ws` to the server via `VITE_PROXY_TARGET`.

> The web Dockerfile expects `web/package.json` with a `dev` script; until then only server + mongo run.

### Run without Docker

`go run ./server/cmd/server` and `npm --prefix web run dev` (once scaffolded).
