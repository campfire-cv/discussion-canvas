# Tavily Search API specification

Discussion Canvas uses Tavily Search for the `research(query, topic_id, max_results?)` MCP tool.
The server adapter implements [`research.Searcher`](../server/internal/research/research.go).
The MCP handler passes the search query to the adapter, records successful findings on the topic,
and returns `{topic_id, query, findings}` to the agent. Each returned finding has a title, source URL,
and snippet of at most 300 characters.
The `Finding` schema remains in [`api/openapi.yaml`](../api/openapi.yaml).

## HTTP request

Send `POST https://api.tavily.com/search` with `Content-Type: application/json` and
`Authorization: Bearer <TAVILY_API_KEY>`. `research.Tavily` takes an injectable `BaseURL` and
`*http.Client` for tests. Server wiring selects `research.Mock` when the key is unset and emits the
existing configuration warning. Send the search query and options to Tavily. Keep the topic ID,
session ID, and transcript in Discussion Canvas. [Tavily Search reference](https://docs.tavily.com/documentation/api-reference/endpoint/search)

| JSON field | Discussion Canvas behavior |
| --- | --- |
| `query` | Required nonblank search text. |
| `max_results` | The MCP argument is optional and accepts `1` through `20` when supplied. The Go adapter resolves zero to `5` and sends that value explicitly. Tavily currently defaults to `10` when the field is omitted. |
| `search_depth` | The Go adapter accepts `basic` (default) and `advanced`. The MCP tool uses `basic`. |
| `topic` | The Go adapter accepts `general` (default) and `news`. The MCP tool uses `general`. |
| `include_answer` | Optional boolean for Go callers, default `false`. |
| `include_domains`, `exclude_domains` | Optional Go caller filters, limited to 300 and 150 domains respectively. Include filtering uses Tavily's default `restrict` mode. |

Validate input before sending the request. Use `SearchRequest.ToTavily()` and explicitly send the
resolved `max_results`. `auto_parameters`, `include_images`, and `include_raw_content` stay at their
provider defaults of `false`. A `basic` request uses one API credit and `advanced` uses two.
[Tavily Search reference](https://docs.tavily.com/documentation/api-reference/endpoint/search)

```json
{
  "query": "official Berlin population statistics 2024",
  "max_results": 5,
  "search_depth": "basic",
  "topic": "general"
}
```

## HTTP response and mapping

```json
{
  "query": "official Berlin population statistics 2024",
  "answer": null,
  "results": [
    {
      "title": "Berlin population statistics",
      "url": "https://www.statistik-berlin-brandenburg.de/",
      "content": "Official population statistics for Berlin.",
      "score": 0.91
    }
  ],
  "response_time": "0.42",
  "request_id": "example-request"
}
```

On HTTP `200`, use `FromTavily` to map results in provider order. Copy `query`, `title`, `url`, and
`score`, map `content` to `snippet`, and stamp all findings with the same server retrieval time in
UTC. `SearchResult.Sources()` gives the corresponding URLs in order. Return `answer` only when
requested. An empty results array is a successful search. The decoder must tolerate absent or null
`answer` and unused provider metadata. In particular, ignore `response_time` (shown as both numeric
and quoted in the reference) and `images` (which can contain objects) when decoding the fields
used by `FromTavily`. [Tavily Search reference](https://docs.tavily.com/documentation/api-reference/endpoint/search)

## Errors and retry policy

| Condition | Adapter behavior |
| --- | --- |
| `401` | Return `research.ErrUnauthorized`. |
| `429` | Retry within the budget. Return `research.ErrRateLimited` if the last response is `429`. |
| `5xx` | Retry within the budget, then return an upstream error if still failing. |
| `400`, `422`, `432`, `433`, `434` or other non-retryable HTTP status | Return an upstream error with the status. `432` and `433` are usage limits. `434` is a flex capacity response for freshness options this adapter omits. |
| Transport error or invalid success body | Return a wrapped error without partial findings. |

The Discussion Canvas budget is 15 seconds total, including at most two retries with jittered
backoff. Honor `Retry-After` when present on a retryable response. If the indicated wait cannot fit
the remaining budget, return the last status error. Propagate caller cancellation during the
request and backoff. Classify failures by status and headers. Log safe metadata such as status and
request ID and keep credentials, query text, and response bodies out of error logs. A configured
provider failure goes back to the MCP caller before any findings are persisted.
[Tavily Search reference](https://docs.tavily.com/documentation/api-reference/endpoint/search), [Tavily rate limits](https://docs.tavily.com/documentation/rate-limits)

## Acceptance

- Use `research.FakeTavilyServer` for authentication, request validation, explicit result limits,
  domain filters and finding order. Include the omitted and zero limit cases.
- Use `httptest` responses for the provider response variants, empty results, malformed JSON,
  `429` with `Retry-After`, recovery from `5xx`, and exhausted retries. Exercise cancellation
  during both the HTTP request and backoff.
- Verify that the MCP handler returns source URLs and condensed snippets, persists findings only
  for a successful search, and takes the offline mock path without credentials.
