# Implementation map

The original work-package numbers map to the running Campfire app below. Read the
[architecture notes](../CLAUDE.md) for runtime behavior and conventions, the
[OpenAPI spec](../api/openapi.yaml) for wire schemas, and the
[frontend integration guide](frontend-integration.md) for the routes the app uses.

| Work package | Where to work | Current implementation |
| --- | --- | --- |
| WP0 · Foundations | [`server/cmd/server/`](../server/cmd/server/), [`config`](../server/internal/config/), [`ids`](../server/internal/ids/), [`canvas` types](../server/internal/canvas/types.go) | Loads env configuration, wires providers and routes, serves health checks, and shuts down on SIGINT or SIGTERM. |
| WP1 · Persistence | [`store`](../server/internal/store/) | MongoDB in the main server and memory-backed storage in tests and the default bench. Stores session state, research, visualization revisions, layout, transcript, assets, and event history. |
| WP2 · Blob storage and SVG safety | [`blob`](../server/internal/blob/), [`svgsafe`](../server/internal/svgsafe/) | Local disk, Cloudflare R2, and in-memory blobs. R2 can use a public base URL or serve bytes through the Go API. |
| WP3 · Tavily research | [`research`](../server/internal/research/), [Tavily API notes](tavily-api.md) | Search and URL extraction, with fixture and fake-server implementations for offline use and tests. Research stays with its topic. |
| WP4 · Illustration generation | [`svggen`](../server/internal/svggen/), [`infographic`](../server/internal/infographic/), [`logo`](../server/internal/logo/), [F13 API notes](f13-api.md) | Espresso draws standalone SVGs and infographic illustrations. Item icons can use Simple Icons logos. The SVG engine uses a mock when no F13 key is configured. |
| WP5 · Speech | [`speech`](../server/internal/speech/), [`cmd/stt`](../server/cmd/stt/) | Gradium streaming transcription and a script driver. `cmd/stt` converts recordings to transcript files. Live audio input is mono PCM16LE at 24 kHz. |
| WP6 · Canvas state and tools | [`canvas`](../server/internal/canvas/), [`mcp`](../server/internal/mcp/) | The engine persists state and publishes ordered events. MCP handlers own agent mutations, including background illustration jobs and stable-ID revisions. |
| WP7 · Agent loop | [`agent`](../server/internal/agent/), [`prompts`](../server/prompts/) | One loop per live session. Batches speech, schedules document turns, calls Gemini with tool schemas, and chooses a lead slide when a turn launches several. Prompts are embedded Markdown. |
| WP8 · HTTP and WebSocket | [`api`](../server/internal/api/), [`api/openapi.yaml`](../api/openapi.yaml) | Sessions, snapshots, document uploads, visualization versions, asset content and the session WebSocket. The running server's route registrations determine which REST paths are available. |
| WP9 · Web app | [`web/src/session/`](../web/src/session/), [`web/src/ws/`](../web/src/ws/), [`web/src/canvas/`](../web/src/canvas/), [`web/src/ui/`](../web/src/ui/) | Session routing and reconnects, mic and replay controls, document upload, shared layout, slide overview and camera focus. |
| WP10 · Visualization rendering | [`web/src/viz/`](../web/src/viz/), [`web/fixtures.html`](../web/fixtures.html) | Standalone images and React SVG infographics using D3 layouts. The fixture gallery and the test bench use the same infographic renderer. |
| WP11 · Local integration and demos | [`run-local.sh`](../run-local.sh), [`docker-compose.yml`](../docker-compose.yml), [`transcript-sim`](../server/cmd/transcript-sim/README.md), [`transcripts/`](../transcripts/) | Compose stack, browser replay and an agent bench with per-turn traces. |

## Change and verify

- Change [`api/openapi.yaml`](../api/openapi.yaml), the Go wire structs, and
  [`web/src/ws/protocol.ts`](../web/src/ws/protocol.ts) together when changing the contract.
- Keep prompts in [`server/prompts/`](../server/prompts/), add a render test for each new prompt,
  and document new environment variables in [`.env.example`](../.env.example).
- Run `(cd server && go test ./...)` for server checks. Set `MONGO_TEST_URI` to include the Mongo
  store suite. Run `npm --prefix web run build` for frontend changes and
  `npm --prefix web run build:bench` after changing the shared visualization renderer.
- Use the [bench](../server/cmd/transcript-sim/README.md) for a scripted run without provider keys.
  Test the browser's mic or replay flow separately when changing the live session WebSocket.

The original [agent-loop and Mongo work order](tasks/agent-loop-mongo.md) records the scope of the
first backend implementation. Use the linked source packages for the current interfaces.
