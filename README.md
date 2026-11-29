# Campfire · Discussion Canvas

Campfire listens to a live discussion and builds a shared visual canvas as the conversation
develops. It can research questions, draw illustrated comparisons, charts and maps, and revisit
or revise a slide when the conversation returns to it.

[![Campfire demo: a conversation drawn live on the canvas (8× speed)](demo/demo-preview.gif)](demo/DEMO.mp4)

**▶ [Watch the full demo video with sound](demo/DEMO.mp4)** (2 min). The preview above runs at 8× speed.

## Run locally

Install Docker with Compose. From the repo root, create `.env` if you don't already have one,
then fill in the keys for the features you want.

```bash
test -f .env || cp .env.example .env
```

| Setting | Enable |
| --- | --- |
| `GEMINI_API_KEY` | Agent turns and document analysis. Required for the main app to generate slides. |
| `GRADIUM_API_KEY` | Live microphone transcription. Replay and file uploads work without it. |
| `TAVILY_API_KEY` | Live web research. An empty key selects fixture results. |
| `F13_API_KEY` | Espresso illustrations. Accepts a single key or a comma-separated list. An empty key selects placeholder SVGs. |

```bash
./run-local.sh
```

Open the web URL printed by the script (usually [localhost:5173](http://localhost:5173)).
The server defaults to port 8080, and MongoDB defaults to localhost port 27017. The script
chooses another port when one is busy and allows the selected web origin on the session
WebSocket. MongoDB and local image assets persist in named Docker volumes.

- `./run-local.sh -l` starts the stack and follows the logs.
- `./run-local.sh -s` starts the server and MongoDB.
- `./run-local.sh -b` also starts the [agent test bench](server/cmd/transcript-sim/README.md)
  (usually [localhost:8090](http://localhost:8090)). The bench can run a scripted dog-breed
  conversation with mock providers and an in-memory store without API keys.
- `./run-local.sh -d` stops the stack and keeps its data. `./run-local.sh -w` deletes the named
  MongoDB and local asset volumes.

### Start a conversation

- **Speak live.** Allow microphone access and start talking. The upper-right control pauses
  and resumes listening. The lower-right overview opens any slide, and the left edge opens
  recent canvases from the same browser profile and host.
- **Replay a transcript.** Open [Replay mode](http://localhost:5173/?replay=1) and play the demo
  conversation, or paste a script from [transcripts/](transcripts/) such as the
  [Campfire demo transcript](transcripts/campfire-demo-transcript.txt). The dialog closes once
  playback starts; reload the page to replay again. The mic stays off and each line appears as a
  subtitle while the agent works. Lines stamped `[+1.5s]` play at that time; unstamped text is
  paced at speaking speed.
- **Drop a document.** Drop a PDF, Word document, image, or [supported text file](docs/frontend-integration.md#rest)
  anywhere on the canvas. The agent prepares 2–8 opening slides and saves a summary as session
  context. Supported pictures extracted from the file can appear on the slides.

### Run the app on the host

Use the Go version in [server/go.mod](server/go.mod) and the Node major version in
[web/Dockerfile](web/Dockerfile). Have MongoDB running at `MONGO_URI`; to start only MongoDB
in Docker, run `docker compose up -d mongo` from the repo root.

```bash
# Terminal 1, from the repo root
(
  set -a
  . ./.env
  set +a
  cd server
  go run ./cmd/server
)

# Terminal 2, from the repo root
npm --prefix web ci
npm --prefix web run dev
```

Vite proxies `/api` and `/ws` to `http://localhost:8080` by default. If the Go server listens
elsewhere, set `VITE_PROXY_TARGET` in the Vite terminal. If Vite uses a different port, add
its host and port to `WS_ORIGINS` in the server environment.

### Agent timing

The agent acts about 1.2 s after speech pauses, or after 25 new words that end a sentence. It
doesn't wait for a speaker to finish: a turn that starts mid-sentence works from the live
partial, and a person talking for 6 s without a pause starts an early turn. Tune this with the
`AGENT_*` settings in [.env.example](.env.example). Set `AGENT_WAIT_FOR_SPEAKER=1` to hold
drawing until the sentence ends.

### Record a demo

[tools/voice](tools/voice/README.md) voices a replay transcript with Gradium TTS (one voice
per speaker) and plays the result into a live canvas through Chrome's fake microphone while
recording the screen. It needs `GRADIUM_API_KEY` and the local stack.

```bash
tools/voice/run.sh transcripts/campfire-demo-transcript.txt -o tools/voice/out/demo.wav
tools/voice/run.sh record tools/voice/out/demo.wav
```

## How it works

1. The React client creates or reopens a session and connects to its WebSocket. Live audio goes
   to Gradium for transcription. Replay sends final transcript segments through the same agent loop.
2. The Go server batches speech and gives Gemini the conversation, canvas state, and existing
   research. The agent uses in-process MCP tools to research with Tavily and create or edit slides.
3. The canvas engine persists session state and sequenced events in MongoDB. React renders
   structured infographics with D3 and applies arriving illustrations as they finish. Each slide
   keeps its ID across revisions. Image bytes live on local disk or in Cloudflare R2.

## Development

```bash
(cd server && go test ./...)
npm --prefix web run build
```

Set `MONGO_TEST_URI` when running the Go tests to include the MongoDB store tests.

- `(cd server && go run ./cmd/stt -o talk.txt talk.wav)` turns an audio file into a replay
  transcript with Gradium.
- [localhost:8080/dev/mic](http://localhost:8080/dev/mic) streams your microphone straight into
  a running server (`DEV_PAGES=false` turns the dev pages off).

- [Frontend integration](docs/frontend-integration.md) covers session, upload, audio, replay,
  and visualization events in the running app.
- [OpenAPI specification](api/openapi.yaml) defines REST and WebSocket message schemas.
- [Implementation map](docs/IMPLEMENTATION.md) and [architecture notes](CLAUDE.md) explain the
  work packages, code paths, and repo conventions.
- [Web development](web/README.md) covers the infographic gallery and test-bench renderer.
