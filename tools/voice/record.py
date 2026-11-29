#!/usr/bin/env python3
"""Play a WAV into the live canvas in Chrome and record the screen to an MP4.

Chrome is started with its fake capture device fed from the WAV
(`--use-file-for-fake-audio-capture`), so the canvas's own microphone code
hears the recording exactly as if someone were talking — no virtual audio
device, no frontend change, no echo cancellation fighting the speakers. The
page is recorded with Playwright, and the WAV is muxed in afterwards, aligned
to the moment the page opened the microphone.

Usage (from the repo root, with the local stack running):
    tools/voice/run.sh record tools/voice/out/campfire-demo.wav
    tools/voice/run.sh record demo.wav -o demo.mp4 --tail 60 --size 1920x1080
    tools/voice/run.sh record demo.wav --lead-in 20   # speech starts 20 s into the video
"""

from __future__ import annotations

import argparse
import shutil
import subprocess
import sys
import tempfile
import time
import wave
from pathlib import Path

from playwright.sync_api import sync_playwright

# Notes when the page's microphone stream opens: Chrome's fake device starts
# playing the file at that moment, so it is where the audio goes in the video.
MIC_PROBE = """
(() => {
  const md = navigator.mediaDevices;
  if (!md || !md.getUserMedia) return;
  const orig = md.getUserMedia.bind(md);
  md.getUserMedia = async (c) => {
    const s = await orig(c);
    if (c && c.audio && window.__micAt === undefined) window.__micAt = Date.now();
    return s;
  };
})();
"""


def wav_seconds(path: Path) -> float:
    with wave.open(str(path)) as w:
        return w.getnframes() / w.getframerate()


def main() -> None:
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("wav", help="audio to play into the canvas (WAV, PCM)")
    ap.add_argument("-o", "--out", help="output MP4 (default: <wav>.mp4)")
    ap.add_argument("--url", default="http://localhost:5173/", help="canvas URL (default: a new live canvas)")
    ap.add_argument("--lead-in", type=float, default=0,
                    help="seconds of silence before the audio starts (the video opens on the blank canvas)")
    ap.add_argument("--tail", type=float, default=45, help="seconds to keep recording after the audio ends")
    ap.add_argument("--size", default="1440x900", help="viewport and video size, WxH")
    ap.add_argument("--headless", action="store_true", help="don't show the Chrome window")
    ap.add_argument("--separate-audio", action="store_true",
                    help="write a video-only MP4 plus <out>.wav, padded so both start at 0:00 (for editing)")
    ap.add_argument("--keep-webm", action="store_true", help="keep Playwright's raw video next to the MP4")
    args = ap.parse_args()

    wav = Path(args.wav).resolve()
    if not wav.exists():
        sys.exit(f"{wav}: not found")
    if not shutil.which("ffmpeg"):
        sys.exit("ffmpeg is needed (brew install ffmpeg)")
    out = Path(args.out) if args.out else wav.with_suffix(".mp4")
    w, h = (int(v) for v in args.size.lower().split("x"))
    tmp = Path(tempfile.mkdtemp(prefix="canvas-rec-"))
    if args.lead_in > 0:
        # Silence first, in the same file: Chrome's fake mic starts the file when
        # the page opens the microphone, so the speech starts lead-in seconds later.
        padded = tmp / "lead-in.wav"
        subprocess.run(
            ["ffmpeg", "-hide_banner", "-loglevel", "error", "-y", "-i", str(wav),
             "-af", f"adelay={int(args.lead_in * 1000)}:all=1", "-c:a", "pcm_s16le", str(padded)],
            check=True,
        )
        wav = padded
    audio_s = wav_seconds(wav)

    with sync_playwright() as pw:
        browser = pw.chromium.launch(
            channel="chrome",
            headless=args.headless,
            args=[
                "--use-fake-ui-for-media-stream",  # grant the mic without a prompt
                "--use-fake-device-for-media-stream",
                f"--use-file-for-fake-audio-capture={wav}%noloop",
                "--autoplay-policy=no-user-gesture-required",
            ],
        )
        ctx = browser.new_context(
            viewport={"width": w, "height": h},
            record_video_dir=str(tmp),
            record_video_size={"width": w, "height": h},
            permissions=["microphone"],
        )
        ctx.add_init_script(MIC_PROBE)
        video_t0 = time.time() * 1000  # the video starts with the page
        page = ctx.new_page()
        page.goto(args.url)
        print(f"opened {page.url}", file=sys.stderr)

        try:
            page.wait_for_function("window.__micAt !== undefined", timeout=30_000)
        except Exception:
            ctx.close()
            browser.close()
            sys.exit("the page never opened the microphone (is the mic switched on and the stack running?)")
        offset = max(0.0, (page.evaluate("window.__micAt") - video_t0) / 1000)
        print(f"microphone open {offset:.1f}s in; audio {audio_s:.0f}s + {args.tail:.0f}s tail", file=sys.stderr)

        webm = Path(page.video.path())  # known up front, so a closed window still leaves it
        canvas_url = page.url
        end = time.time() + audio_s + args.tail
        try:
            while (left := end - time.time()) > 0:
                print(f"\r  recording… {left:5.0f}s left", end="", file=sys.stderr)
                page.wait_for_timeout(min(1000, left * 1000))
                canvas_url = page.url
        except KeyboardInterrupt:
            print("\n  stopped early", file=sys.stderr)
        except Exception as e:  # window closed by hand, browser crashed
            print(f"\n  recording ended early: {type(e).__name__}; keeping what was recorded", file=sys.stderr)
        print(file=sys.stderr)
        for close in (ctx.close, browser.close):  # ctx.close finalises the video file
            try:
                close()
            except Exception:
                pass
        if not webm.exists() or webm.stat().st_size == 0:
            sys.exit("no video was recorded")

    ff = ["ffmpeg", "-hide_banner", "-loglevel", "error", "-y"]
    h264 = ["-c:v", "libx264", "-preset", "veryfast", "-crf", "20", "-pix_fmt", "yuv420p", "-movflags", "+faststart"]
    if args.separate_audio:
        subprocess.run([*ff, "-i", str(webm), "-an", *h264, str(out)], check=True)
        # Silence for the time before the page opened the mic, so the WAV and
        # the video line up when both start at 0:00 in an editor.
        audio_out = out.with_suffix(".wav")
        subprocess.run([*ff, "-i", str(wav), "-af", f"adelay={int(offset * 1000)}:all=1",
                        "-c:a", "pcm_s16le", str(audio_out)], check=True)
        print(f"wrote {audio_out}")
    else:
        subprocess.run([*ff, "-i", str(webm), "-itsoffset", f"{offset:.3f}", "-i", str(wav),
                        "-map", "0:v", "-map", "1:a", *h264, "-c:a", "aac", "-b:a", "160k", str(out)],
                       check=True)
    if args.keep_webm:
        shutil.copy(webm, out.with_suffix(".webm"))
    shutil.rmtree(tmp, ignore_errors=True)  # also the lead-in copy
    print(f"wrote {out}\ncanvas: {canvas_url}")


if __name__ == "__main__":
    try:
        main()
    except KeyboardInterrupt:
        sys.exit(130)
