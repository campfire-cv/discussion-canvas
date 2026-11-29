# voice — speak a replay transcript with Gradium TTS

Turns a replay script (`[+1.5s] A: …`, the format `transcripts/*.txt` and
`/?replay=1` use) into one WAV, each speaker in a different Gradium catalog
voice, laid out on the script's timeline (each line ends at its replay commit
time; overlaps are pushed later).

```bash
tools/voice/run.sh transcripts/campfire-demo-transcript.txt -o tools/voice/out/campfire-demo.wav
tools/voice/run.sh --list-voices fr                       # catalog voices for a language
tools/voice/run.sh script.txt --voice A=c8BzreHTk1GG2R4z  # pick a speaker's voice
tools/voice/run.sh script.txt --voice B:fr=WWHSNJCSTm77dyGd  # B's French lines only
```

`run.sh` makes `.venv` on first use and reads `GRADIUM_API_KEY` from the repo's
`.env`. Defaults: A = Jeremy, B = Sydney, C = Elena (es); more speakers get
spare voices. Output is 24 kHz PCM16 mono (the STT's rate), plus
`<name>.cues.json` (start/end per line) and `<name>.clips/` (per-line cache —
an edited line is the only one re-synthesised). Gradium allows 2 sessions per
account here, so requests run one at a time with retries.

## Play it into the canvas in Chrome and record the screen

With the local stack running:

```bash
tools/voice/run.sh record tools/voice/out/campfire-demo.wav
```

Opens a new live canvas in your installed Chrome with Chrome's fake microphone
fed from the WAV (`--use-file-for-fake-audio-capture`), so the canvas hears
it through its own mic code: no virtual device, no frontend change. The page is
recorded with Playwright and the WAV is muxed in, aligned to when the page
opened the mic. Writes `<wav>.mp4` and prints the canvas URL.

Options: `-o out.mp4`, `--lead-in 20` (silence first, so the speech starts
20 s into the video), `--tail 60` (seconds to keep recording after the audio
so the last drawings land; default 45), `--size 1920x1080` (default 1440x900),
`--headless`, `--url` (another canvas), `--keep-webm`, `--separate-audio` (a
video-only MP4 plus `<out>.wav`, padded so both start at 0:00 for editing). First run downloads
Playwright's small ffmpeg (~1.4 MB) for video capture.

## Play it into the live canvas through a virtual mic

One-time setup (installs an audio driver, asks for your password):

```bash
brew install blackhole-2ch
```

Then open the live canvas, pick **BlackHole 2ch** as the microphone (Chrome:
the mic icon in the address bar, or Settings → Privacy → Microphone), and run:

```bash
tools/voice/run.sh --play tools/voice/out/campfire-demo.wav
```

ffmpeg plays the WAV in real time into BlackHole, which the browser hears as a
clean mic input. Set it as the macOS input (System Settings → Sound → Input)
and toggle the canvas mic off/on so Chrome reopens it. `--monitor` also plays
it locally — **headphones only**: the canvas mic has echo cancellation on, and
with the same audio coming out of the speakers it cancels the BlackHole input
to silence.
`--device NAME` targets another device, `--list-devices` shows them,
`--countdown N` sets the delay before it starts (default 3 s). `--play` after
a generate run does both in one go.

Check a WAV offline without the canvas:
`(cd server && go run ./cmd/stt -lang en,fr,es -o out.txt ../tools/voice/out/campfire-demo.wav)`.
