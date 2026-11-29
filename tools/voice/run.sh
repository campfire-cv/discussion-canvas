#!/usr/bin/env bash
# Voice a replay transcript with Gradium TTS (voice.py), or with `record` first,
# play a WAV into the canvas in Chrome and record the screen (record.py).
# Creates the venv on first run and loads GRADIUM_API_KEY from the repo's .env.
set -euo pipefail
here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"
if [[ ! -x "$here/.venv/bin/python" ]]; then
  python3 -m venv "$here/.venv"
  "$here/.venv/bin/pip" install -q -r "$here/requirements.txt"
fi
# record.py drives the installed Chrome; Playwright only needs its ffmpeg for video.
if [[ "${1:-}" == record && ! -f "$here/.venv/.pw-ffmpeg" ]]; then
  "$here/.venv/bin/playwright" install ffmpeg && touch "$here/.venv/.pw-ffmpeg"
fi
if [[ -z "${GRADIUM_API_KEY:-}" && -f "$root/.env" ]]; then
  set -a; source "$root/.env"; set +a
fi
script=voice.py
if [[ "${1:-}" == record ]]; then shift; script=record.py; fi
exec "$here/.venv/bin/python" "$here/$script" "$@"
