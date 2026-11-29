# Frontend integration

The React app calls `/api` and `/ws` on its own origin. In development Vite proxies both to Go.
See the [OpenAPI spec](../api/openapi.yaml) for message and payload schemas and the
[web README](../web/README.md) for the client code layout.

## Session ownership

The server sets a host-only, HttpOnly `dc_owner` cookie when a client first creates a session.
Same-origin browser requests carry it automatically. Other clients need to retain the cookie
and send it with session requests, document requests, and the WebSocket upgrade. The session
list contains only the caller's canvases. An unknown session ID and a session owned by a
different cookie both return `404` on these routes. Sessions created before ownership was
recorded are also inaccessible through these routes.

## REST

| Call | Use |
| --- | --- |
| `POST /api/sessions` | Create a canvas. Omit the body for a blank canvas, or send `{ title?, context?: { text?, urls? } }`. The `201` response includes the session `id` and `ws_url`. Creation also starts a background sweep for old, empty canvases. |
| `GET /api/sessions/{id}` | Look up an existing canvas. The React route for reopening it is `/c/{id}`. Connect to the returned `ws_url` for state. |
| `GET /api/sessions?nonempty=true` | Recent canvases, newest first, with `items` and `next_cursor`. Use `limit` and `cursor` for pagination. The session rail requests `nonempty=true` to omit canvases with no topics or visualizations. |
| `GET /api/sessions/{id}/canvas` | Read the full canvas snapshot, the same payload as `canvas.snapshot`. |
| `DELETE /api/sessions/{id}` | Delete the canvas and its state, transcript, events, and asset bytes. Returns `204` or `404` if the session is unknown. |
| `POST /api/sessions/{id}/documents` | Upload `multipart/form-data` with `file` and optional `note`. Returns `202` with a `Document` in `reading` status. See supported formats and status handling below. |
| `GET /api/sessions/{id}/documents` | List documents in the order they were added. |
| `GET /api/sessions/{id}/visualizations/{vizId}` | Get the current visualization, or pass `?version=N` to read an earlier revision. Append `/versions` to the path to list available version numbers. |
| `GET /api/sessions/{id}/assets/{assetId}/content` | Read image bytes when the asset URL points to the Go server. Use the supplied `content_url`, which may also point directly to R2. |

REST errors use `{ "error": { "code", "message" } }`.

### Document uploads

Accept PDF, PNG, JPEG, WebP, Word (`.docx`), plain text, Markdown, CSV/TSV, JSON, HTML,
and `.vtt` or `.srt` subtitles. The limit is 15 MiB per file. Common rejection codes include
`too_large` (413), `unsupported_document` (415), and `session_ended` (409).

The web client uploads dropped files one request at a time and tracks byte progress separately
from reading progress. A `document.updated` event can arrive before the upload response, so
the client matches an initial reading event by name until it knows the document ID. Subsequent
events use `Document.id` and report `ready` with a summary or `failed` with a status detail.
A ready document's summary becomes session context for later turns.

The server saves supported pictures as session assets before starting the document turn.
Their IDs and URLs are in `Document.images` and `asset.created` events. The agent can include
those assets in an infographic or show them as standalone image slides. It plans 2–8 opening
slides while a separate model call summarizes the document. The slides arrive through the usual
visualization events and can finish after reading status becomes ready.

## Session WebSocket

Connect to the session's `ws_url`, usually `/ws/sessions/{id}`. A new connection gets
`canvas.snapshot`, followed by events. A reconnect with `?after_seq=N` replays events after
the last persisted sequence number the client received.

Each frame has `{ type, session_id, seq, at, payload, ephemeral? }`. Apply snapshots as full
replacements. Persisted events advance `seq` by one. Send `{"type":"snapshot.request"}` on a
gap. Ephemeral frames, such as partial transcripts and per-client replies, reuse the current
sequence and are excluded from gap detection.

| Event | Handling |
| --- | --- |
| `canvas.snapshot` | Restore topics, visualizations and saved placements. |
| `transcript` | A partial (`final:false`) can be replaced by a later partial or final with the same ID. Finals are persisted. Segment times are `start_ms` and `end_ms`. |
| `transcript.replay.status` | Private playback progress with `state`, `completed` and `total`. An agent turn or drawing job can continue after playback finishes. |
| `topic.set` / `topic.updated` | Active topic and topic details. |
| `viz.created` | Register the visualization. The React canvas first shows a pending preview for a slide awaiting content. It places renderable slides and reports layout with `reason:"auto"`. |
| `viz.updated` / `viz.replaced` | Apply the complete new visualization by the same ID. A replacement can change the kind. Keep the slide's position and key across revisions. |
| `viz.removed` | Remove the slide and its preview. |
| `viz.focus` | Focus an existing slide or hold a single request until its first picture. A turn that launches multiple slides names its lead this way. The React canvas queues automatic moves during a slide's ten-second dwell. Selecting a slide in the overview moves the camera immediately. |
| `layout.updated` | Apply saved positions and stacking order. Ignore an echo with your own `client_id`. |
| `agent.status` | Agent state (`thinking`, `researching`, `visualizing`, `idle`) and optional detail. |
| `document.updated` | Apply the latest `{ document }` upload state. |
| `asset.created` | Image metadata and `content_url`. The React canvas renders from visualization events, which carry the asset URL once the slide or illustration slot is ready. |
| `error` / `pong` | Error with `code` and `message`, or a reply to `ping`. |

Send control messages as JSON text frames. Only audio uses binary frames.

| Message | When |
| --- | --- |
| `{"type":"audio.start","sample_rate":24000,"encoding":"pcm16le","channels":1,"language":"en","mic_id":"m_…"}` | Start audio. One mic owns the session. On reconnect the same `mic_id` can reclaim it. |
| Binary PCM16LE frames | Between `audio.start` and `audio.stop`. |
| `{"type":"audio.stop"}` | Release the mic slot. Final segments can still arrive as the stream closes. |
| `{"type":"transcript.replay.start","script":"[+0.5s] A: Hello\n[+1.5s] B: Hi"}` | Play a script. Audio and replay share the session's input slot. |
| `{"type":"transcript.replay.stop"}` | Cancel the remaining segments of the replay started by this connection. |
| `{"type":"layout.update","reason":"auto"\|"user","placements":[{viz_id,x,y,w,h,z?,collapsed?}],"client_id":"…"}` | Send placements after auto-placement or drag end. The React client waits 250 ms for changes to settle. |
| `{"type":"snapshot.request"}` | Resync after a sequence gap. |
| `{"type":"ping"}` | Optional keepalive. |

The protocol also supports `user.focus` for clients that track the user's slide explicitly.
The React canvas keeps camera navigation local. The agent bench has its own focus control.

## Rendering slides

- **Standalone image** (`kind:"svg"`). Render `data.content_url` as an `<img>`. A stored document
  picture can use the same kind. An SVG job may expose a `pending_asset_id` while it draws.
- **Infographic** (`kind:"infographic"`). Render the structured `data` once the layout and items
  arrive. D3 computes geometry and React renders SVG. An item's `icon_id` and the optional
  `hero_icon_id` refer to entries in `data.icons`. Pending slots display skeletons. Each completed
  slot updates independently in `viz.updated` and loads its URL through SVG `<image>`. A failed
  slot falls back to a monogram. The overall slide can become ready with individual failed slots.
  Brand icons from Simple Icons use the same slot and asset URL as generated illustrations.

The [agent test bench](../server/cmd/transcript-sim/README.md) also renders HTML pages.
An HTML announcement can emit `page.title` before the HTML and its images arrive.

## Transcript replay

Open **Replay mode** from the mic corner or visit `/?replay=1` for a fresh canvas with the mic
off. The page opens with one dialog: pick a demo conversation, paste a script (a paste starts it
at once), or type one and select **Play**. Replay appends final segments through the same agent
loop as live speech, and the canvas shows them as subtitles. The dialog closes for good as soon as
the server reports playback; a script the server rejects keeps the dialog up with the reason.

A `[+Xs]` stamp delays a line relative to the previous scripted line and commits its text
as one segment. The server paces unstamped text at about 0.45 seconds per word, with a
minimum 1.5 seconds per segment. Long lines are split into segments of up to 15 words and
90 characters, preferring sentence and clause breaks. A closed connection cancels pending
segments. Reload `/?replay=1` for another run.

## Mic audio

Use [`MicStreamer`](../web/src/audio/mic.ts) with its [AudioWorklet](../web/src/audio/pcm-worklet.js).
Microphone access requires a secure context such as `http://localhost` or HTTPS.

```ts
const mic = new MicStreamer(ws)
await mic.start({ language: 'en', onLevel, onBacklog, onState })
mic.attach(newWs) // Call as soon as the replacement socket is created.
mic.stop()
```

The worklet captures at the device rate and resamples to mono 24 kHz PCM16LE. The client
sends 1,920 samples (3,840 bytes, 80 ms) per frame, including silence so Gradium can detect
pauses. On a socket drop, the client buffers up to ten seconds of audio. When the replacement
socket opens, it resends `audio.start` with the same `mic_id` and sends buffered frames ahead of
live audio. When the buffer fills, it drops the oldest audio and reports the count as `droppedMs`.

For a standalone mic check, open `/dev/mic` on the Go server. It creates a session, or joins
one with `?session=s_…`, and shows transcript and agent events. Set `DEV_PAGES=false` to disable
the page.
