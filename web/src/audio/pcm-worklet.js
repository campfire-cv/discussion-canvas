// AudioWorklet: microphone → PCM16 little-endian, mono, 24 kHz, in 80 ms
// frames (1920 samples = 3840 bytes), posted to the main thread as
// ArrayBuffers. Resampling happens here (linear) because browsers capture at
// the device rate (44.1/48 kHz) and Firefox rejects a mismatched AudioContext.
//
// Keep in sync with the copy in server/internal/api/devmic.html.
const TARGET_RATE = 24000;
const FRAME_SAMPLES = 1920;

class PcmCapture extends AudioWorkletProcessor {
  constructor() {
    super();
    this.step = sampleRate / TARGET_RATE; // input samples per output sample
    this.pos = 0; // fractional read position into the current input block
    this.prev = 0; // last input sample of the previous block (for interpolation)
    this.frame = new Int16Array(FRAME_SAMPLES);
    this.filled = 0;
  }

  process(inputs) {
    const ch = inputs[0] && inputs[0][0];
    if (!ch) return true; // no input yet (or muted track): keep running
    // Interpolates between input samples i-1 and i, so output trails input by
    // one sample (~0.02 ms) and never needs to look ahead into the next block.
    while (this.pos < ch.length) {
      const i = Math.floor(this.pos);
      const a = i === 0 ? this.prev : ch[i - 1];
      const b = ch[i];
      const v = a + (b - a) * (this.pos - i);
      const s = Math.max(-1, Math.min(1, v));
      this.frame[this.filled++] = s < 0 ? s * 0x8000 : s * 0x7fff;
      if (this.filled === FRAME_SAMPLES) {
        const out = this.frame.buffer;
        this.port.postMessage(out, [out]);
        this.frame = new Int16Array(FRAME_SAMPLES);
        this.filled = 0;
      }
      this.pos += this.step;
    }
    this.pos -= ch.length;
    this.prev = ch[ch.length - 1];
    return true;
  }
}

registerProcessor('pcm-capture', PcmCapture);
