# mic — stream your microphone into a session from the terminal

Uses the real API (`POST /api/sessions` + the session WebSocket), so it tests the same path as
the browser. Prints live captions, final transcript lines, topics and visualizations.

The server now checks the session owner cookie on WebSocket upgrades. The terminal client
currently omits that cookie. Use `/dev/mic` on the Go server for a microphone check.

```bash
# 1. start the server with speech-to-text (repo root)
docker compose up --build            # or: (cd server && go run ./cmd/server) with Mongo running
                                     # needs GRADIUM_API_KEY in .env (GEMINI_API_KEY for the agent)
# 2. stream your mic
cd tools/mic
go run . -server http://localhost:8080            # new session; Ctrl-C to stop
go run . -session s_abc123                        # join an existing session
go run . -list                                    # microphones; then -device N
go run . -o talk.txt                              # also save the transcript ("[+12.3s] text")
go run . -wav talk.wav                            # play a PCM16 mono 24 kHz WAV instead (tests)
```

- macOS asks once for microphone access for your terminal app (System Settings → Privacy &
  Security → Microphone).
- Audio: the default (or chosen) mic, converted by miniaudio to PCM16 mono 24 kHz and sent in
  80 ms frames, silence included. Ctrl-C sends `audio.stop` and waits for the last lines.
- Its own Go module because capture uses cgo (`github.com/gen2brain/malgo`, miniaudio), which
  the distroless server image can't have. Needs a C compiler (Xcode Command Line Tools on macOS).
