#!/usr/bin/env python3
"""Voice a replay transcript with Gradium TTS, one voice per speaker.

Reads a script in the replay format (`[+1.5s] A: text`, see
server/internal/api/replay.go) and writes one WAV with every line spoken by its
speaker's voice, laid out on the script's timeline.

Timing: the replay commits a line `[+Ns]` after the one before it, and a
committed line is a finished utterance, so each clip is placed to *end* at its
line's commit time. A clip that would overlap the previous one is pushed later
(keeping at least --gap of silence). Unstamped lines follow --gap after the
previous clip.

Clips are cached in <out>.clips/ by (voice, text), so editing one line only
re-synthesises that line.

Usage (from the repo root, with GRADIUM_API_KEY in .env):
    tools/voice/run.sh transcripts/campfire-demo-transcript.txt -o demo.wav
    tools/voice/run.sh script.txt --voice A=9QHzSiOYUD-RzEzM --voice B:fr=WWHSNJCSTm77dyGd
    tools/voice/run.sh --list-voices en
    tools/voice/run.sh --play out.wav            # play into the virtual mic (BlackHole)
    tools/voice/run.sh --play out.wav --monitor  # …and hear it too (headphones only: echo cancellation)
"""

from __future__ import annotations

import argparse
import asyncio
import hashlib
import io
import json
import os
import re
import sys
import wave
from dataclasses import dataclass
from pathlib import Path

import gradium
from gradium import voices as gvoices

# Default catalog voice per speaker: three clearly different people.
DEFAULT_VOICES = {
    "A": "9QHzSiOYUD-RzEzM",  # Jeremy (en): composed, tech-savvy American man
    "B": "jtEKaLYNn6iif5PR",  # Sydney (en): enthusiastic female interviewer
    "C": "PqjKPYFyGNsg1YU-",  # Elena (es): warm, engaging Spanish woman
}
# Extra speakers (D, E, …) cycle through these so no two share a voice.
SPARE_VOICES = [
    "Abqwk2RWxlBEyv0j",  # Kimberly (en, British)
    "J2qsArcdozbto5Hn",  # Kevin (en, Australian)
    "c8BzreHTk1GG2R4z",  # Cameron (en, low-pitched)
    "4nAcNUlNhEA_Kyjo",  # Alexandra (en)
]

STAMP = re.compile(r"^\[\+(\d+(?:\.\d+)?)s\]\s*")
SPEAKER = re.compile(r"^([A-Za-z][\w .'-]{0,30}?):\s+(.*)$")


@dataclass
class Line:
    n: int
    speaker: str
    text: str
    stamp: float | None  # seconds after the previous line's commit
    lang: str = "en"
    voice: str = ""
    pcm: bytes = b""  # PCM16 mono at the clip's sample rate
    rate: int = 0
    start: float = 0.0


def parse(script: str) -> list[Line]:
    lines: list[Line] = []
    speaker = "A"
    for i, raw in enumerate(script.splitlines(), 1):
        s = raw.strip().removesuffix("\\").strip()
        if not s or s.startswith("#"):
            continue
        stamp = None
        if m := STAMP.match(s):
            stamp = float(m.group(1))
            s = s[m.end():]
        if m := SPEAKER.match(s):
            speaker, s = m.group(1).strip(), m.group(2).strip()
        if s:
            lines.append(Line(i, speaker, s, stamp, lang=guess_lang(s)))
    return lines


_FR = {"où", "est", "je", "le", "la", "les", "un", "une", "à", "fait", "vendredi", "prends", "trouve", "que", "ce"}
_ES = {"el", "una", "por", "ejemplo", "clase", "de", "historia", "primer", "viaje", "en", "del", "los", "las", "y"}
_EN = {"the", "and", "is", "it", "so", "what", "we", "our", "to", "of", "a", "in", "that", "this", "i", "you"}


def guess_lang(text: str) -> str:
    """Rough per-line language guess (en/fr/es), enough to pick a voice."""
    words = re.findall(r"[\wàâçéèêëîïôûùüÿñáíóú']+", text.lower())
    score = {
        "fr": sum(w in _FR for w in words) + 2 * bool(re.search(r"[àâçèêëîïôûù]| [?:!]", text)),
        "es": sum(w in _ES for w in words) + 2 * bool(re.search(r"[ñ¿¡]|ó", text)),
        "en": sum(w in _EN for w in words),
    }
    best = max(score, key=score.get)
    return best if score[best] > score["en"] else "en"  # ties (and no clues) stay English


def assign_voices(lines: list[Line], overrides: dict[str, str]) -> None:
    """Speaker → voice: --voice overrides, then defaults, then spares.

    `SPEAKER:LANG=uid` overrides a speaker's voice for lines in that language
    only (e.g. a French voice for B's French line)."""
    used = set(overrides.values()) | set(DEFAULT_VOICES.values())
    spares = (v for v in SPARE_VOICES if v not in used)
    base: dict[str, str] = {}
    for ln in lines:
        if ln.speaker not in base:
            base[ln.speaker] = (
                overrides.get(ln.speaker)
                or DEFAULT_VOICES.get(ln.speaker)
                or next(spares, None)
                or sys.exit(f"no spare voice left for speaker {ln.speaker}; pass --voice {ln.speaker}=<uid>")
            )
        ln.voice = overrides.get(f"{ln.speaker}:{ln.lang}") or base[ln.speaker]
    dupes = {v for v in base.values() if list(base.values()).count(v) > 1}
    if dupes:
        print(f"warning: speakers share a voice: {sorted(dupes)}", file=sys.stderr)


def read_wav(data: bytes) -> tuple[bytes, int]:
    with wave.open(io.BytesIO(data)) as w:
        if w.getsampwidth() != 2 or w.getnchannels() != 1:
            raise ValueError(f"unexpected wav: {w.getnchannels()} ch, {8 * w.getsampwidth()} bit")
        return w.readframes(w.getnframes()), w.getframerate()


def trim_silence(pcm: bytes, rate: int, threshold: int = 300, pad_s: float = 0.05) -> bytes:
    """Cut leading/trailing near-silence so placement follows the speech."""
    import array

    a = array.array("h", pcm)
    if sys.byteorder == "big":
        a.byteswap()
    loud = [i for i in range(0, len(a), 64) if abs(a[i]) > threshold]
    if not loud:
        return pcm
    pad = int(pad_s * rate)
    lo, hi = max(0, loud[0] - pad), min(len(a), loud[-1] + 64 + pad)
    return pcm[2 * lo : 2 * hi]


async def synth(client, ln: Line, cache: Path, sem: asyncio.Semaphore) -> None:
    key = hashlib.sha1(f"{ln.voice}\n{ln.text}".encode()).hexdigest()[:16]
    f = cache / f"{ln.n:03d}-{ln.speaker}-{key}.wav"
    if not f.exists():
        async with sem:
            # Gradium limits concurrent sessions per account (2 on small plans,
            # and a running server's STT holds one), so back off and retry.
            for attempt in range(6):
                try:
                    r = await client.tts({"voice_id": ln.voice, "output_format": "wav"}, ln.text)
                    break
                except Exception as e:  # concurrency limit, network, worker hiccup
                    if attempt == 5:
                        raise RuntimeError(f"line {ln.n} ({ln.speaker}): {e}") from e
                    await asyncio.sleep(min(2 ** attempt, 10))
        f.write_bytes(r.raw_data)
        print(f"  synthesised line {ln.n} {ln.speaker} [{ln.lang}]", file=sys.stderr)
    pcm, ln.rate = read_wav(f.read_bytes())
    ln.pcm = trim_silence(pcm, ln.rate)


def layout(lines: list[Line], gap: float, lead_in: float) -> float:
    """Set each line's start time; returns the total length."""
    commit = 0.0  # replay commit time of the previous line
    prev_end = lead_in - gap
    for ln in lines:
        dur = len(ln.pcm) / 2 / ln.rate
        if ln.stamp is None:
            ln.start = prev_end + gap
            commit = ln.start + dur
        else:
            commit += ln.stamp
            ln.start = max(commit - dur, prev_end + gap, lead_in)
        prev_end = ln.start + dur
    return prev_end + 1.0


def resample(pcm: bytes, src: int, dst: int) -> bytes:
    if src == dst:
        return pcm
    import array

    a = array.array("h", pcm)
    n = int(len(a) * dst / src)
    out = array.array("h", [0]) * n
    for i in range(n):
        x = i * src / dst
        j = int(x)
        k = min(j + 1, len(a) - 1)
        out[i] = int(a[j] + (a[k] - a[j]) * (x - j))
    return out.tobytes()


def mix(lines: list[Line], total: float, rate: int) -> bytes:
    buf = bytearray(int(total * rate) * 2)
    for ln in lines:
        pcm = resample(ln.pcm, ln.rate, rate)
        at = int(ln.start * rate) * 2
        buf[at : at + len(pcm)] = pcm  # clips never overlap (layout keeps a gap)
    return bytes(buf)


def audio_devices() -> list[str]:
    """CoreAudio device names in ffmpeg's audiotoolbox index order."""
    import subprocess

    r = subprocess.run(
        ["ffmpeg", "-hide_banner", "-f", "lavfi", "-i", "anullsrc", "-t", "0.01",
         "-f", "audiotoolbox", "-list_devices", "true", "-"],
        capture_output=True, text=True,
    )
    return [m.group(1).strip() for m in re.finditer(r"\[\d+\]\s+(.+?), \S+$", r.stderr, re.M)]


def play(wav: Path, countdown: int, device: str, monitor: bool) -> None:
    """Play the WAV into a virtual audio device (BlackHole by default) that the
    browser uses as its microphone, so the live canvas hears clean audio.
    `--monitor` also plays it on the speakers so you can follow along."""
    import shutil
    import subprocess
    import time

    if not shutil.which("ffmpeg"):
        sys.exit("ffmpeg is needed for --play (brew install ffmpeg)")
    names = audio_devices()
    idx = next((i for i, n in enumerate(names) if device.lower() in n.lower()), None)
    if idx is None:
        sys.exit(
            f"no audio device matching {device!r}; found: {', '.join(names) or 'none'}\n"
            "install the virtual mic with `brew install blackhole-2ch` (asks for your password), "
            "then pick 'BlackHole 2ch' as the microphone in the browser"
        )
    for n in range(countdown, 0, -1):
        print(f"playing {wav.name} into {names[idx]!r} in {n}…", file=sys.stderr)
        time.sleep(1)
    print(f"playing {wav} into {names[idx]!r} — Ctrl-C to stop", file=sys.stderr)
    procs = [subprocess.Popen(
        ["ffmpeg", "-hide_banner", "-loglevel", "error", "-re", "-i", str(wav),
         "-ac", "2", "-f", "audiotoolbox", "-audio_device_index", str(idx), "-"],
        stdin=subprocess.DEVNULL,
    )]
    if monitor:
        print("warning: --monitor plays the same audio on the speakers, and the browser's echo "
              "cancellation (on for the canvas mic) treats the virtual mic as echo and mutes it. "
              "Use headphones, or leave --monitor off.", file=sys.stderr)
    if monitor and shutil.which("afplay"):
        procs.append(subprocess.Popen(["afplay", str(wav)]))
    try:
        procs[0].wait()
    except KeyboardInterrupt:
        pass
    finally:
        for p in procs:
            p.terminate()


async def list_voices(lang: str | None) -> None:
    client = gradium.GradiumClient()
    for v in await gvoices.get(client, include_catalog=True):
        if lang and v.get("language") != lang:
            continue
        print(f"{v['uid']}  {v.get('language', '?'):3} {v.get('name', ''):12} {(v.get('description') or '')[:80]}")


async def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("script", nargs="?", help="replay transcript (.txt)")
    ap.add_argument("-o", "--out", help="output WAV (default: <script>.wav)")
    ap.add_argument("--voice", action="append", default=[], metavar="SPK[:LANG]=UID",
                    help="voice for a speaker, or for its lines in one language")
    ap.add_argument("--rate", type=int, default=24000, help="output sample rate (default 24000, the STT's)")
    ap.add_argument("--gap", type=float, default=0.35, help="min silence between lines, s")
    ap.add_argument("--lead-in", type=float, default=0.5, help="silence before the first line, s")
    ap.add_argument("--concurrency", type=int, default=1, help="parallel TTS requests (Gradium caps sessions per account)")
    ap.add_argument("--play", action="store_true",
                    help="play the WAV into the virtual mic afterwards; with a .wav as the script, just play it")
    ap.add_argument("--device", default="BlackHole", help="output device to play into (substring; default BlackHole)")
    ap.add_argument("--monitor", action="store_true", help="also play it on the speakers (the canvas mic's echo cancellation then mutes it; use headphones)")
    ap.add_argument("--list-devices", action="store_true", help="list audio devices and exit")
    ap.add_argument("--countdown", type=int, default=3, help="seconds before --play starts")
    ap.add_argument("--list-voices", nargs="?", const="", metavar="LANG", help="list catalog voices and exit")
    args = ap.parse_args()

    if args.play and args.script and args.script.lower().endswith(".wav"):
        return play(Path(args.script), args.countdown, args.device, args.monitor)
    if args.list_devices:
        return print("\n".join(f"[{i}] {n}" for i, n in enumerate(audio_devices())))
    if not os.environ.get("GRADIUM_API_KEY"):
        sys.exit("GRADIUM_API_KEY is not set (put it in .env or the environment)")
    if args.list_voices is not None:
        return await list_voices(args.list_voices or None)
    if not args.script:
        ap.error("script is required")

    src = Path(args.script)
    out = Path(args.out) if args.out else src.with_suffix(".wav")
    overrides = {}
    for v in args.voice:
        k, _, uid = v.partition("=")
        if not uid:
            ap.error(f"--voice {v!r}: want SPEAKER=UID or SPEAKER:LANG=UID")
        overrides[k.strip()] = uid.strip()

    lines = parse(src.read_text(encoding="utf-8"))
    if not lines:
        sys.exit(f"{src}: no lines")
    assign_voices(lines, overrides)

    cache = out.with_suffix(".clips")
    cache.mkdir(parents=True, exist_ok=True)
    client = gradium.GradiumClient()
    sem = asyncio.Semaphore(args.concurrency)
    await asyncio.gather(*(synth(client, ln, cache, sem) for ln in lines))

    total = layout(lines, args.gap, args.lead_in)
    with wave.open(str(out), "wb") as w:
        w.setnchannels(1)
        w.setsampwidth(2)
        w.setframerate(args.rate)
        w.writeframes(mix(lines, total, args.rate))

    cues = [{"line": ln.n, "speaker": ln.speaker, "voice": ln.voice, "lang": ln.lang,
             "start_s": round(ln.start, 2), "end_s": round(ln.start + len(ln.pcm) / 2 / ln.rate, 2),
             "text": ln.text} for ln in lines]
    out.with_suffix(".cues.json").write_text(json.dumps(cues, ensure_ascii=False, indent=1))
    for c in cues:
        print(f"{c['start_s']:7.2f}s  {c['speaker']} [{c['lang']}] {c['text'][:70]}")
    print(f"wrote {out} ({total:.1f}s, {args.rate} Hz) and {out.with_suffix('.cues.json')}")
    if args.play:
        play(out, args.countdown, args.device, args.monitor)


if __name__ == "__main__":
    try:
        asyncio.run(main())
    except KeyboardInterrupt:
        print("\nstopped", file=sys.stderr)
        sys.exit(130)
