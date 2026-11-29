# transcript-sim

Runs a conversation through a session's real agent loop (`agent.Loop` + MCP tools + canvas engine)
without the mic / WebSocket path. Three inputs:

| Mode | Command (from `server/`) | What it does |
| --- | --- | --- |
| Script | `go run ./cmd/transcript-sim -script cmd/transcript-sim/testdata/dogs.txt [-fast]` | Plays a timed transcript, prints every canvas event as JSON |
| Audio | `go run ./cmd/transcript-sim -audio talk.wav [-lang en]` | Live Gradium STT on a WAV file (`GRADIUM_API_KEY`) |
| **Test bench** | `go run ./cmd/transcript-sim -serve :8090` | Browser page: new session, type/play lines, watch the agent work |

## Test bench (`-serve`)

```bash
cd server
set -a; . ../.env; set +a                       # Load API keys
MONGO_URI= STORAGE_DRIVER=local ASSETS_DIR=/tmp/dc-assets \
  go run ./cmd/transcript-sim -serve :8090
open http://localhost:8090/
```

Or in Docker (from the repo root; same overrides are set in `docker-compose.yml`):

```bash
./run-local.sh -b                      # whole stack + bench → http://localhost:8090
docker compose up --build bench        # bench only (BENCH_PORT=8092 … if 8090 is taken)
```

The `bench` service is behind the `bench` compose profile, so plain `docker compose up` doesn't start it.
It builds this command from `server/Dockerfile` (`--build-arg CMD=transcript-sim`), reads keys from
`.env`, and shares the `assets` volume. `run-local.sh` moves to the next free port if 8090 is taken.

The overrides keep the bench self-contained: `MONGO_URI=` → in-memory store (sessions vanish when the
process exits; drop the override to use Mongo). `STORAGE_DRIVER=local` keeps the bench images on disk.

Backends are picked per key; anything unset falls back to an offline fake, so it also runs with no keys:

| Env var | Set | Unset |
| --- | --- | --- |
| `GEMINI_API_KEY` | Gemini (`AGENT_MODEL`, default `gemini-3.8-flash`) | offline scripted model (reacts to the *Dogs* script) |
| `F13_API_KEY` | real SVGs (+ Gemini planner for comparisons), accepts comma-separated keys | `svggen.Mock` placeholder SVGs |
| `TAVILY_API_KEY` | Tavily search | `research.Mock` (example.org results) |
| `MONGO_URI` | MongoDB | in-memory store |

### Using the page

1. **New session**: optional title + seed context → `POST /api/sessions`.
2. **Conversation**: type a line, <kbd>Enter</kbd> sends it (<kbd>Tab</kbd> switches speaker). Each line is
   appended as a *final* transcript segment and handed to `Loop.OnSegment`, exactly like an STT
   segment. The default quiet window is 1.2 s, adjusted by sentence punctuation. The 25-word
   trigger waits for a sentence boundary. **Flush turn now** runs a pending turn immediately.
3. **Play a script**: pick a preset (dogs, Japan trip, laptop comparison, topic hopping, smoke test,
   small talk) or paste your own — one line each, optional `[+2s] A:` prefix (same format as `-script`).
4. **Watch**:
   - *Canvas* — renders SVGs, HTML pages, and structured infographics. Infographic icons appear as
     they finish drawing. Click a visualization to send user focus or expand it for a larger view.
   - *Agent* tab — per turn: the full turn input, each model step (text output, latency), every tool
     call with args and its result/error.
   - *Timeline* — transcript interleaved with `>> canvas:` changes and tool calls.
   - *Topics* and raw *Events* (with seq-gap detection). **Replay** reconnects from seq 0.

After changing the shared infographic renderer in `web/src/viz/`, run
`npm --prefix web run build:bench` from the repo root and commit the updated embedded bundle.

### Bench endpoints

| | |
| --- | --- |
| `POST /api/sessions` `{title?, context?: {text, urls}}` | create session + loop |
| `POST /api/sessions/{id}/lines` `{speaker?, text}` | append a final segment, trigger the loop |
| `POST /api/sessions/{id}/flush` | run the pending turn now |
| `POST /api/sessions/{id}/focus` `{viz_id\|null}` | user focus (`Loop.OnUserFocus`) |
| `GET /api/sessions/{id}/events?after_seq=N` | SSE: canvas `ServerEvent`s + `event: trace` agent steps |
| `GET /api/sessions/{id}/trace` | all recorded agent steps |
| `GET /api/sessions/{id}/assets/{assetId}/content` | Image bytes (shared `api` handler) |

Agent steps are captured by wrapping the `agent.Model` (`trace.go`), so the loop itself is unchanged.
The results of a turn's last tool calls only show up if the model is called again. A turn that hits
`MaxSteps` can end before that call.
