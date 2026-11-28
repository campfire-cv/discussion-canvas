# Frontend integration (sessions, live canvas, mic audio)

Short guide to the endpoints the web app needs. Full schemas: `api/openapi.yaml`.
In dev, call everything same-origin through the Vite proxy (`/api`, `/ws`); no CORS needed.

## Flow

```
POST /api/sessions            → { id, ws_url, … }               once per new canvas
WS   ws_url                   → canvas.snapshot, then events     while the canvas is open
     audio.start → PCM frames → audio.stop                       while the mic is on
GET  /api/sessions/{id}/assets/{assetId}/content                 each SVG (<img src>)
```

## REST

| Call | Use |
| --- | --- |
| `POST /api/sessions` | New canvas. Body optional: `{}` = blank, or `{ title?, context?: { text?, urls? } }`. `201` → `Session` (`id`, `title`, `status`, `context`, `ws_url`, counts). |
| `GET /api/sessions/{id}` | Reopen a canvas (route on the id; e.g. `/c/{id}`). `404` if unknown. |
| `GET /api/sessions?limit=20&cursor=` | Session list, newest first → `{ items, next_cursor }`. |
| `GET /api/sessions/{id}/canvas` | Full snapshot (same payload as `canvas.snapshot`), for resync. |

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
| `topic.set` / `topic.updated` | Active topic / topic details. |
| `viz.created` | Add a card; place it, then send `layout.update` (`reason:"auto"`). Image = `data.content_url`. |
| `viz.updated` / `viz.replaced` | Same `id`: update in place (new `content_url` when `version` changes). |
| `viz.removed` | Remove the card. |
| `viz.focus` | Scroll/zoom to the viz. |
| `layout.updated` | Apply placements; skip if `client_id` is yours. |
| `agent.status` | Show `thinking` / `researching` / `visualizing` / `idle` (+ `detail`). |
| `error` | Show `message`. Codes: `audio_busy`, `audio_not_started`, `audio_format`, `stt_unavailable`, `unknown_viz`, `invalid_message`, `agent_failed`. |
| `pong` | Reply to your `ping`. |

**Messages to send** (JSON text frames)

| Message | When |
| --- | --- |
| `{"type":"audio.start","sample_rate":24000,"encoding":"pcm16le","channels":1,"language":"en"}` | Mic on. One mic per session; others get `audio_busy`. |
| binary frames | Mic audio between start and stop (below). |
| `{"type":"audio.stop"}` | Mic off / mute. Last transcript lines still arrive after it. |
| `{"type":"user.focus","viz_id":"v_…"}` (or `null`) | User is looking at a viz. |
| `{"type":"layout.update","reason":"auto"\|"user","placements":[{viz_id,x,y,w,h,z?,collapsed?}],"client_id":"…"}` | After auto-placing, and on drag/resize end (≤ 1 per 250 ms). |
| `{"type":"snapshot.request"}` | Seq gap. |
| `{"type":"ping"}` | Optional keepalive (the server also pings). |

## Mic audio

- `getUserMedia({ audio: { channelCount: 1, echoCancellation: true, noiseSuppression: true } })`.
- `new AudioContext({ sampleRate: 24000 })` + an AudioWorklet: Float32 → Int16 little-endian.
- Send **1920 samples (3840 bytes, 80 ms) per binary frame**. Keep sending through silence:
  the server uses pauses to end sentences. Mute = `audio.stop`, not "stop sending".
- If `ws.bufferedAmount` keeps growing, warn the user (connection too slow).
- About 48 KB/s upload.

## Dev setup

- `docker compose up --build`, or `go run ./server/cmd/server` with Mongo running.
- No mic or Gradium key? Set `STT_DRIVER=script` and
  `STT_SCRIPT=server/cmd/transcript-sim/testdata/dogs.txt`: `audio.start` then replays that transcript.
- Without `GEMINI_API_KEY` transcripts work but the agent never acts.
