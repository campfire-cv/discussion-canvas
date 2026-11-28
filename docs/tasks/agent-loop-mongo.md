# Task: basic agent loop + MongoDB storage

> **Status (2026-11-28): items 1–5 are done on `main`** (`internal/canvas/engine.go`, `internal/mcp`,
> `internal/agent`, `cmd/transcript-sim`). Don't re-implement them; rebase onto `main` first.

Branch: `wp-agent-loop-mongo` (already checked out). Commit to this branch only; don't merge or
push to `main` or `f13-svggen-mocks`.

## Read first

- `CLAUDE.md`: architecture and conventions (Go stdlib-first, `context` everywhere, `slog`, wrapped errors)
- `docs/IMPLEMENTATION.md`: sections **WP0**, **WP1**, **WP6**, **WP7**. This task is a *basic* cut of those.
- `api/openapi.yaml`: JSON field names and enums the Go types must match
- Existing code to reuse: `server/internal/research` (`Searcher`, `Mock`), `server/internal/svggen`
  (`Generator`, `Mock`), `server/internal/blob` (`MemStore`), `server/prompts` (`System()`, `RenderTurn()`)

## Scope

1. **WP0, minimal**: `internal/config` (env → struct), `internal/ids` (`s_`/`t_`/`v_`/`a_` ids),
   `internal/canvas/types.go` + `events.go` (Session, Topic, Viz, Asset, TranscriptSegment, Event
   envelope, with JSON tags matching openapi), `cmd/server/main.go` with `GET /api/health` and graceful shutdown.
2. **WP1 store**: the `store.Store` interface from IMPLEMENTATION.md, with `store.Mem` and `store.Mongo`
   (`go.mongodb.org/mongo-driver/v2`), `EnsureIndexes`, atomic `NextSeq`, and a shared conformance test
   suite. Mongo tests run only when `MONGO_TEST_URI` is set (`docker compose up -d mongo` →
   `MONGO_TEST_URI=mongodb://localhost:27017`).
3. **Minimal WP6**: `canvas.Engine` (in-memory state + persist via `Store` + seq'd events +
   `Subscribe`) and an `mcp` tool registry with: `set_topic`, `list_topics`, `research`,
   `create_viz`, `update_viz`, `replace_viz`, `remove_viz`, `focus_viz`, `get_canvas_state`.
   Basic per-kind validation only for `bar`, `cards`, `comparison_table`; other kinds just need to be
   non-empty JSON objects.
4. **WP7 agent loop, basic**: `agent.Model` interface, `agent.Scripted` (test double), and `agent.Gemini`
   (`google.golang.org/genai`, function calling, `GEMINI_API_KEY`, `AGENT_MODEL`). The `agent.Loop` has
   debounce (2.5 s quiet or ≥ 25 new words), single-flight per session, max 8 tool steps, a 60 s
   timeout, and emits `agent.status`. Prompts come from `server/prompts` only.
5. **Dev entrypoint**: `go run ./cmd/transcript-sim -script path.txt` reads lines like
   `[+2.0s] we should get a dog` (parse with `speech.ReadTranscript`; no speaker prefix; files can be
   produced from audio with `go run ./cmd/stt`), feeds them to a session's loop as final segments, and prints
   emitted events. It uses `research.Mock` and `store.Mem` unless `TAVILY_API_KEY` / `MONGO_URI` are set.
   Add `server/cmd/transcript-sim/testdata/dogs.txt`.

## Out of scope

HTTP REST API beyond `/api/health`, WebSocket, speech/Gradium, F13 client, `generate_svg`, frontend.

## Done when

- `cd server && gofmt -l . && go vet ./... && go test -race ./...` is clean (with and without `MONGO_TEST_URI`).
- A test with `agent.Scripted` + mocks feeds `dogs.txt` and asserts topic set → research → viz
  created, and that "back to the breeds" focuses the existing viz instead of creating a new one.
- Debounce and single-flight are tested with a fake clock.
- New env vars are in `.env.example`; `CLAUDE.md` updated if conventions changed.
- Small, focused commits on `wp-agent-loop-mongo`, then push the branch.
