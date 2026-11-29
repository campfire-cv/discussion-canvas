# Campfire web client

The React and TypeScript app renders the live canvas. For a local server and its configuration,
follow the [root README](../README.md#run-locally). The web client uses Vite and calls the Go
server through the same-origin `/api` and `/ws` proxy.

Run these commands from the repo root.

```bash
npm --prefix web ci
npm --prefix web run dev
npm --prefix web run build
npm --prefix web run lint
```

Vite defaults to port 5173 and proxies to `http://localhost:8080`. Set `VITE_PROXY_TARGET`
before starting Vite to use a different backend.

| Path | Responsibility |
| --- | --- |
| [`src/session/`](src/session/) | Session routing, WebSocket reconnects, document uploads |
| [`src/ws/`](src/ws/) | Wire types, event handling, layout synchronization |
| [`src/audio/`](src/audio/) | Microphone capture, PCM worklet, reconnect buffering |
| [`src/canvas/`](src/canvas/) | Jotai state, layout, pan and zoom, camera focus |
| [`src/viz/`](src/viz/) | D3 layout, React SVG rendering, standalone images and slide thumbnails |
| [`src/ui/`](src/ui/) | Session rail, document drop overlay, slide overview, replay and subtitles |

Open `/fixtures.html` on the Vite server to inspect infographic layouts with fixture data.
After changing `src/viz/`, rebuild and commit the Go test bench's embedded renderer.

```bash
npm --prefix web run build:bench
```

For the event flow and payloads, see the [frontend integration guide](../docs/frontend-integration.md).
