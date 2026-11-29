# F13 Espresso API specification

Discussion Canvas uses Espresso to draw SVGs for the `generate_svg` MCP tool. The server adapter
implements [`svggen.Generator`](../server/internal/svggen/svggen.go). For illustrated comparisons,
Gemini plans the rows and text, Espresso draws each row's icon, and the server assembles one SVG
asset. The MCP handler owns the asset and visualization lifecycle.

Provider reference is the supplied *F13 Espresso API* guide (`f13-espresso-api.pdf`, pp. 1–6).

## HTTP request

| Setting | Value |
| --- | --- |
| `F13_BASE_URL` | Defaults to `https://ls-espresso-openai-yezmxbhcwq-ew.a.run.app/v1` |
| Generation | `POST {F13_BASE_URL}/chat/completions` |
| Credential and model check | `GET {F13_BASE_URL}/models` |
| Authentication | `Authorization: Bearer <selected key>` |
| Content type | `application/json` |
| `model` | `espresso`, the model supported by this endpoint |

Set `F13_API_KEY` to one key or a comma-separated list. Requests and retries are assigned to
distinct keys in round-robin order. Whitespace around entries, empty entries, and duplicates are
ignored. When there are no keys, the server uses `svggen.Mock`. Calls originate on the server.
Each key has its own queue, 550 ms request spacing, and `F13_MAX_CONCURRENT` limit. The provider
guide gives keys a 48-hour lifetime and documents a limit of two requests per second shared by
keys for the same email.

Send one `user` message with string content. Espresso uses only the last `user` message, with a
limit of 8,000 characters. Requests are stateless. Type of illustration is conveyed in the text.
Use the embedded `server/prompts/svggen.md` template to render that message. Validate
`svggen.Request` first and count the rendered text before sending it.

| Input | Mapping |
| --- | --- |
| `Title`, `Prompt` | `Prompt` is the main text for drawings and maps, with `Title` as the fallback. For `StyleChart` and `StyleDiagram`, the template names the format and includes the title and any prompt. |
| `DesignBrief` | Art direction for the composition, subject-specific visuals and labels, palette, and typography. |
| `StyleChart` or auto with `Series` | Ask for a chart and pass labels, exact values and `Unit`. |
| `StyleDiagram` | Ask for a diagram. Include ordered `Steps` when supplied, or use finding titles when steps are absent. |
| `StyleCard` or auto without `Series` | Ask for a compact illustration using the requested content. The wording selects the illustration format. |
| `Findings` | Include relevant factual extracts as context. Condense snippets to fit the limit and keep source URLs in local result metadata. |
| `Width`, `Height` | Include as layout hints when supplied. Derive stored dimensions from the returned SVG. |

Espresso produces one picture per request and chooses the format from the wording. For a standalone
illustration, name one drawable subject and include only the view, pose, color, or identifying
details that matter. For a chart, diagram, or map, name that format and supply its essential data,
steps, or places. The guide's examples use short prompts such as “a red bicycle,” “cross-section of
a volcano,” and “map of Iceland with Reykjavík marked” (pp. 7–11).

## Illustrated comparisons

Send the subjects, traits, and request for illustrations in `generate_svg.prompt`, with `style`
omitted. Gemini selects an illustrated table and supplies its columns, ordered rows, and individual
drawing prompts. It can choose a table, row, 2×2 grid, circle, or triangle and can omit the visible
heading. The composer runs the row requests concurrently. The F13 client spaces starts on each key
550 ms apart. The renderer embeds the icons and places the facts as SVG text.

`generate_svg` runs in the background: it creates (or marks) the visualization with
`status: "generating"`, returns `{viz_id, version, status: "generating"}` immediately, and emits
`viz.replaced` with `status: "ready"` when the SVG is stored (or `viz.updated` with `status: "failed"`
and `status_detail` on error).

The transcript simulator enables the composer with `GEMINI_API_KEY` and `F13_API_KEY`, using
`gemini-3.6-flash` for composition. Explicit charts and diagrams with structured data continue to
use the single-request path.

Keep the title, prompt, design brief, labels, values, and steps intact when shortening optional context. Return
a validation error if the required text alone exceeds the limit. Keep session and topic IDs local.

```json
{
  "model": "espresso",
  "messages": [
    { "role": "user", "content": "Draw a horizontal bar chart titled Survey votes. Use these counts: Yes 42, No 18, Abstain 5." }
  ]
}
```

Espresso also accepts top-level `labels` (default `false`) and `language` (default `en`) for
drawings, and `photo` (default `false`) for drawings and diagrams. The adapter never sends `photo`:
every illustration is an SVG (photo requests took 13–25 s and returned 1.4–2.4 MB PNGs). It sends plain text and requests one non-streaming completion. Espresso rejects
tools, streaming, multiple completions, non-text message parts, and non-text response formats.
Sampling settings such as `temperature` and `max_tokens` are ignored by the provider.

## D3 infographic illustrations

`generate_infographic` publishes the layout and item data for D3 first. It then launches every
illustration request at once, the lead first so it takes the first request slot; it does not wait
for the lead before starting the rest. Each illustration gets its
own Espresso request and updates its slot as soon as it is ready. The browser receives those
updates over the session WebSocket. Every slot is a sanitized SVG. Edits reuse matching assets.

When the agent passes `hero_prompt`, the hero's Espresso request starts before the layout is
planned (planning takes 6–9 s), and its slot is published as soon as both the layout and the
drawing exist. The planner is told about it and plans only the remaining illustrations.

Espresso slows every drawing down when many run at once: one alone took 9–10 s, six at once
12–23 s each, a dozen or more 28–99 s each. So the client (`svggen.F13`) keeps at most
`F13_MAX_CONCURRENT` requests in flight per key (default 6) and queues the rest. A hero
(`svggen.Request.Priority = PriorityHero`, also used for a standalone `generate_svg` drawing)
takes the next free slot on its key ahead of queued item drawings. Within a key's queue, requests
with the same priority start first in, first out by `Generate` call. A retry goes ahead of every
fresh request on its key, including heroes, because its slide is already waiting for it. Retries
go oldest first by the ticket their `Generate` call took.
**Hedging.** A `PriorityHero` request still unanswered after `F13_HEDGE_AFTER_MS` (default
20 s) is also sent on another key that has a free slot right then (never queued); the first success
wins and the other is cancelled. One drawing once took 126 s alone; ordinary illustrations are
never hedged, since duplicate load slows Espresso for everyone.
An infographic starts at most
`infographic.MaxDrawnIllustrations` (20) new drawings, hero included; over that it keeps the hero
and shows its items without drawings (`Plan.CapIllustrations`). Drawings reused by an edit are free.

## HTTP response and asset handling

Read the SVG string from `choices[0].message.content` on HTTP `200`. Treat a missing choice, empty content,
refusal, or invalid SVG as an unusable SVG
completion. Accept raw SVG or a single Markdown `svg` fence containing only that document.
Reject extra prose and multiple documents.

```json
{
  "object": "chat.completion",
  "model": "espresso",
  "choices": [
    {
      "index": 0,
      "message": {
        "role": "assistant",
        "content": "<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"120\" height=\"80\" viewBox=\"0 0 120 80\"><rect x=\"10\" y=\"10\" width=\"84\" height=\"12\"/><rect x=\"10\" y=\"30\" width=\"36\" height=\"12\"/><rect x=\"10\" y=\"50\" width=\"10\" height=\"12\"/></svg>",
        "refusal": null
      },
      "finish_reason": "stop"
    }
  ]
}
```

1. Bound the HTTP body with room for JSON escaping. Enforce the configured `ASSET_MAX_BYTES` limit
   on the decoded SVG and run `svgsafe.Sanitize` and `svggen.CheckSafe` before returning bytes.
2. Return `svggen.Result` with the sanitized SVG, a slugged `.svg` filename, alt text derived from
   the request, dimensions from the sanitized SVG (`width` and `height` or `viewBox`), and source
   URLs from `Request.Findings`, along with the exact prompt submitted to Espresso.
3. The MCP handler stores the validated bytes and the asset's prompt and blob key. It creates or
   revises the `svg` visualization and returns `{asset_id, viz_id, version}`. Each revision
   references its own asset URL, which the frontend renders as an image.

## Errors and deadlines

Espresso errors use `{ "error": { "message", "type", "param", "code" } }`. Classify using
HTTP status and provider code and surface an actionable message to the MCP caller. Log status,
code and timing without credentials, prompts, raw SVG, or response bodies.

| HTTP status | Provider code | Caller action |
| --- | --- | --- |
| `400` | `invalid_request`, `invalid_json` | Fix the request or adapter encoding. |
| `401` | `invalid_api_key` | Replace the invalid or expired key. |
| `404` | `model_not_found` | Check the model and base URL. |
| `413` | `request_too_large` | Shorten the request. |
| `415` | `unsupported_media_type` | Set `Content-Type: application/json`. |
| `422` | `unsupported_request` | MCP returns `error_code: "unsupported_request"` and asks the agent to simplify the prompt. |
| `429` | `rate_limit_exceeded` | Expose `Retry-After` when present so a later call can wait. The provider can rate-limit bursts and concurrent calls. |
| `502`, `504` | `generation_failed`, `timeout` | Return an upstream failure so the caller can decide whether to try again. |

Espresso documents a client timeout of up to 300 seconds. Apply that timeout as a ceiling and honor
any earlier caller deadline. Transient HTTP `408`/`429`/`5xx` responses (respecting `Retry-After`
when it fits the remaining deadline) and transport errors are retried automatically up to twice with
exponential backoff; non-retryable `4xx` responses (such as `401` and `422`) fail immediately.

The agent can make one new `generate_svg` call after `unsupported_request`. It names one drawable
subject or a specific supported format, preserves required values and steps, and drops optional
design details. For a revision it keeps the same `viz_id`. Espresso receives the rewritten prompt
as a fresh, complete request. If it rejects that request too, the agent can use a native canvas
visualization when suitable.

For an HTTP `200` completion that fails SVG validation, make one local `svggen.Mock` attempt while
the caller context is active. Log that fallback and apply the same asset checks. Surface provider
HTTP errors, transport errors, and cancellation to the caller.

## Acceptance

- An `httptest` server verifies the configured endpoint, bearer header, model, and one bounded
  user message with chart values or diagram steps intact.
- Cover raw and fenced SVG, metadata extraction, malformed or oversized output, and the local
  fallback. Verify that every published asset passes the shared SVG checks.
- Exercise `401`, `422`, `429` with `Retry-After`, `502`, `504`, and caller cancellation. Check that
  terminal failures send one request, retries rotate credentials, and missing credentials use the
  offline generator.
- Verify that a `422 unsupported_request` reaches the agent as a coded failure and that a separate
  tool call with a simpler prompt can recover without creating a visualization for the failed call.
