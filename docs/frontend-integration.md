# Frontend integration (sessions, live canvas, mic audio)

Short guide to the endpoints the web app needs. Full schemas: `api/openapi.yaml`.
In dev, call everything same-origin through the Vite proxy (`/api`, `/ws`); no CORS needed.

## Flow

```
POST /api/sessions            → { id, ws_url, … }               once per new canvas
WS   ws_url                   → canvas.snapshot, then events     while the canvas is open
     audio.start → PCM frames → audio.stop                       while the mic is on
     transcript.replay.start → transcript.replay.status          while a script plays
GET  /api/sessions/{id}/assets/{assetId}/content                 each image asset
```

## REST

| Call | Use |
| --- | --- |
| `POST /api/sessions` | New canvas. Body optional: `{}` = blank, or `{ title?, context?: { text?, urls? } }`. `201` → `Session` (`id`, `title`, `status`, `context`, `ws_url`, counts). Also collects leftovers in the background: untitled canvases with nothing on them, untouched for 30 min and with nobody connected, are deleted (≤ 25 per call). The response never waits for it, and the canvas it just created is never a candidate. |
| `GET /api/sessions/{id}` | Reopen a canvas (route on the id; e.g. `/c/{id}`). `404` if unknown. |
| `GET /api/sessions?limit=20&cursor=&nonempty=` | Earlier canvases, newest first → `{ items: SessionSummary[], next_cursor }` (`null` on the last page). Client: `listSessions()` in `web/src/session/api.ts`. Open one = `GET /api/sessions/{id}` + WS. Untitled canvases take their first topic's title. `nonempty=true` leaves out canvases with no topics and no visualizations — the session rail asks for it, since every page load creates one. |
| `GET /api/sessions/{id}/canvas` | Full snapshot (same payload as `canvas.snapshot`), for resync. |
| `POST /api/sessions/{id}/documents` | Drag-and-drop a file onto the canvas: `multipart/form-data` with `file` (+ optional `note`). PDF, images (PNG/JPEG/WebP), `.docx`, text, Markdown, CSV/TSV, JSON, HTML, `.vtt`/`.srt`; ≤ 15 MB. `202` → `Document` (`id` `d_…`, `name`, `mime_type`, `size_bytes`, `status:"reading"`, `images`). Pictures in the document (the image itself, `.docx` media, JPEG/RGB bitmaps in a PDF) are stored as session assets before the agent starts — `images[]` gives each `asset_id` + `content_url`, and each also arrives as `asset.created`. The agent may show them unchanged: as a slide (`kind:"svg"` viz whose `data.content_url` is a PNG/JPEG — render it with `<img>` like any other) or inside an infographic (an icon slot whose `content_url` is the picture). The agent then summarises it and opens the discussion with 2–8 slides (ordinary `viz.*` events; the first gets `viz.focus`). Progress arrives as `document.updated`. Errors: `413 too_large`, `415 unsupported_document`, `409 session_ended`. `GET` on the same path lists the session's documents. |
| `DELETE /api/sessions/{id}` | Delete a canvas and everything on it (topics, visualizations, layout, transcript, events, assets and their bytes). `204`, `404` if unknown. Not undoable. Stops the session's agent loop and audio, and clients still on its WebSocket go quiet until they reload. Client: `deleteSession()` in `web/src/session/api.ts`, from the × in the session rail. |

Errors: `{ "error": { "code", "message" } }` with 400 / 404 / 409.

## WebSocket `ws_url` (e.g. `/ws/sessions/{id}`)

**On connect** the first frame is `canvas.snapshot`; render from it, then apply events.
Every frame: `{ type, session_id, seq, at, payload, ephemeral? }`.

**Ordering.** Track the last non-ephemeral `seq`. Each persisted event is exactly `last + 1`;
on a jump, send `{"type":"snapshot.request"}`. After a disconnect, reconnect with
`?after_seq=<last>` to get only what you missed. **Ignore `ephemeral: true` frames for this.**

**Events to handle**

| `type` | Do |
| --- | --- |
| `canvas.snapshot` | Replace all state. |
| `transcript` | `final:false` (ephemeral): show/replace the live caption with that `id`. `final:true`: append the line (replaces the partial with the same `id`). Times in `start_ms`/`end_ms`. |
| `transcript.replay.status` | Private, ephemeral playback progress with `state`, `completed`, and `total`. The agent can continue drawing after playback finishes. |
| `topic.set` / `topic.updated` | Active topic / topic details. |
| `viz.created` | Add a card; place it, then send `layout.update` (`reason:"auto"`). For `kind:"svg"`, if `status:"generating"`, show a placeholder keyed by `viz.pending_asset_id` (`a_…`); once ready, image = `data.content_url` (with `data.asset_id === pending_asset_id`). For `kind:"infographic"` or `kind:"html"`, initially `data:{}` with `status:"generating"` (title already shown). |
| `page.title` | Emitted as soon as the agent decides on a new HTML page/drawing title (`{ viz_id, topic_id, title, subtitle? }`), before the `<div>` structure and F13 images arrive. |
| `viz.updated` / `viz.replaced` | Same `id`: update in place. For `kind:"svg"`, show a redraw placeholder keyed by `pending_asset_id` while `status:"generating"`, then swap `content_url` when `version` changes. For `kind:"html"`, render `data.html` (root `<div>`) immediately, show a placeholder for each `<img data-asset-id="a_…">` whose entry in `data.images` has `status:"generating"`, and replace it with the SVG as it flips to `ready` (or `failed`). |
| `asset.created` | An individual F13 SVG asset finished generating (`asset.id` matches `viz.pending_asset_id`, `data.icons[].asset_id`, or `data.images[].asset_id`) and is ready at `asset.content_url`. |
| `viz.removed` | Remove the card. |
| `viz.focus` | Scroll/zoom to the viz. Also sent once per turn that launched several visualizations, naming the batch's lead (the first the agent asked for). The viz may still be `generating`: hold the request in a one-slot queue, honour it on that viz's first picture, and let it outrank the other pictures arriving meanwhile. Drop the held request if the viz is removed or fails with nothing drawn. Give a slide the camera for at least 10 s before another may take it, and queue the pictures that arrive inside that window rather than jumping to each (`web/src/canvas/atoms.ts`). `highlight` is unused — see `api/openapi.yaml`. |
| `layout.updated` | Apply placements; skip if `client_id` is yours. |
| `agent.status` | Show `thinking` / `researching` / `visualizing` / `idle` (+ `detail`, e.g. `reading notes.pdf` during a document turn). |
| `document.updated` | A dropped document: `{ document }` with `status` `reading` → `ready` (+ Markdown `summary`) or `failed` (+ `status_detail`). Same `id` each time; also in `Session.context[].document`. |
| `error` | Show `message`. Codes include `audio_busy`, `audio_not_started`, `audio_format`, `stt_unavailable`, `replay_invalid`, `replay_busy`, `replay_failed`, `unknown_viz`, `invalid_message`, `agent_failed`. |
| `pong` | Reply to your `ping`. |

**Messages to send** (JSON text frames)

| Message | When |
| --- | --- |
| `{"type":"audio.start","sample_rate":24000,"encoding":"pcm16le","channels":1,"language":"en","mic_id":"m_…"}` | Mic on. One mic per session; others get `audio_busy`. Same `mic_id` after a reconnect = take the mic back. |
| binary frames | Mic audio between start and stop (below). |
| `{"type":"audio.stop"}` | Mic off / mute. Last transcript lines still arrive after it. |
| `{"type":"transcript.replay.start","script":"[+0.5s] A: Hello\n[+1.5s] B: Hi"}` | Play the script in this session. A `[+Xs]` delay is relative to the previous line and commits the line as written; a line without one is paced as speech — split into ≤ 15-word pieces, each held for as long as it takes to say (0.45 s per word, at least 1.5 s). |
| `{"type":"transcript.replay.stop"}` | Stop pending lines in the replay started by this connection. |
| `{"type":"user.focus","viz_id":"v_…"}` (or `null`) | User is looking at a viz. |
| `{"type":"layout.update","reason":"auto"\|"user","placements":[{viz_id,x,y,w,h,z?,collapsed?}],"client_id":"…"}` | After auto-placing, and on drag/resize end (≤ 1 per 250 ms). |
| `{"type":"snapshot.request"}` | Seq gap. |
| `{"type":"ping"}` | Optional keepalive (the server also pings). |

## D3 infographics

`kind: "infographic"` carries structured JSON in `viz.data`. After the initial empty
placeholder, render the layout as soon as `layout` and `items` arrive. D3 lays out the data
and React renders SVG. Use the visualization id as the React key and apply each version from
`canvas.snapshot`, `viz.updated` or `viz.replaced`.

An item's `icon_id` refers to an entry in `data.icons`. The lead illustration arrives first,
then each remaining slot updates independently as F13 finishes it. Show its slot while
generating and load the latest `content_url` through SVG `<image>` once ready. The asset can
be PNG or SVG. A failed icon keeps
its own error state while the rest of the infographic stays visible. The overall visualization
becomes ready when all slots have completed, including any individual failures.

## Transcript replay in the React client

Select **Replay** on the canvas or open `/?replay=1` for a fresh session with the microphone
off. Paste the script and select **Play**. Each line goes through the same server agent loop as a
final speech segment. **Stop** and a closed connection both cancel pending lines. The canvas keeps
the transcript and visualizations generated so far. Select **New replay** to start a fresh canvas.

## Mic audio

Use `web/src/audio/mic.ts` (`MicStreamer`) with its worklet `web/src/audio/pcm-worklet.js`:

```ts
const mic = new MicStreamer(ws);            // ws = the session WebSocket
await mic.start({ language: 'en', onLevel, onBacklog, onState }); // permission prompt, then audio.start
mic.attach(newWs);                          // after you reconnect (with ?after_seq): the mic resumes
mic.stop();                                 // audio.stop; the last lines still arrive
```

**Reconnects.** The mic survives a dropped socket: it keeps capturing and buffers up to 10 s
(`maxBufferMs`); pass the new socket to `mic.attach()` as soon as you create it. On open it
re-sends `audio.start` with the same `mic_id` and flushes the buffer, so nothing said during the
drop is lost (beyond 10 s the oldest audio is dropped; `onState('live', { droppedMs })` says how
much). `onState` reports `live` / `buffering` / `idle` for a "reconnecting…" badge. The sentence
cut by the drop arrives as two transcript lines; times continue.

What it does (if you write your own):
- `getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true } })`.
- `AudioContext` at the **device rate**; the AudioWorklet resamples to 24 kHz and converts to
  Int16 LE. (Don't use `new AudioContext({ sampleRate: 24000 })`: Firefox refuses to connect a
  mic stream to it.)
- Sends **1920 samples (3840 bytes, 80 ms) per binary frame**, through silence too: the server uses
  pauses to end sentences. Mute = `audio.stop`, not "stop sending".
- Warns when `ws.bufferedAmount` keeps growing (connection too slow). About 48 KB/s upload.
- On a socket drop: buffers frames, then on the new socket sends `audio.start` with the same
  `mic_id` and the buffered frames before live ones.
- Needs a secure context: `http://localhost` works; any other host needs https.

Try it before the app exists: open **`/dev/mic`** on the server (e.g. `http://localhost:8080/dev/mic`).
It creates a session (or joins `?session=s_…`), streams your mic and shows captions, transcript,
agent status and the SVGs. Disable with `DEV_PAGES=false`.

From a terminal instead of a browser: `tools/mic` (see its README).

## Dev setup

- `docker compose up --build`, or `go run ./server/cmd/server` with Mongo running.
- No mic or Gradium key? Set `STT_DRIVER=script` and
  `STT_SCRIPT=server/cmd/transcript-sim/testdata/dogs.txt`: `audio.start` then replays that transcript.
- Without `GEMINI_API_KEY` transcripts work but the agent never acts.
