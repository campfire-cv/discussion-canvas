// Microphone → session WebSocket, per docs/frontend-integration.md.
//
//   const mic = new MicStreamer(ws);          // ws: the open session WebSocket
//   await mic.start({ language: 'en' });      // asks for mic permission, sends audio.start
//   mic.stop();                               // sends audio.stop; last lines still arrive
//
// Needs a secure context: http://localhost works; other hosts need https.

const workletUrl = new URL('./pcm-worklet.js', import.meta.url);

/** If this many bytes are queued in the socket, the network can't keep up. */
const BACKLOG_WARN_BYTES = 48_000 * 2; // ~2 s of audio

export interface MicOptions {
  language?: string; // Gradium language: en, fr, de, …, any, or "en,fr"
  deviceId?: string; // from navigator.mediaDevices.enumerateDevices()
  onLevel?: (rms: number) => void; // 0..1 per 80 ms frame, for a level meter
  onBacklog?: (queuedBytes: number) => void; // called while the socket is backed up
}

export class MicStreamer {
  private ctx?: AudioContext;
  private stream?: MediaStream;
  private node?: AudioWorkletNode;
  private running = false;

  constructor(private readonly ws: WebSocket) {}

  get active(): boolean {
    return this.running;
  }

  async start(opts: MicOptions = {}): Promise<void> {
    if (this.running) return;
    if (this.ws.readyState !== WebSocket.OPEN) throw new Error('session WebSocket is not open');

    this.stream = await navigator.mediaDevices.getUserMedia({
      audio: {
        deviceId: opts.deviceId ? { exact: opts.deviceId } : undefined,
        channelCount: 1,
        echoCancellation: true,
        noiseSuppression: true,
        autoGainControl: true,
      },
    });
    this.ctx = new AudioContext(); // device rate; the worklet resamples to 24 kHz
    await this.ctx.audioWorklet.addModule(workletUrl);
    const source = this.ctx.createMediaStreamSource(this.stream);
    this.node = new AudioWorkletNode(this.ctx, 'pcm-capture');

    this.ws.send(
      JSON.stringify({ type: 'audio.start', sample_rate: 24000, encoding: 'pcm16le', channels: 1, language: opts.language ?? 'en' }),
    );
    this.node.port.onmessage = (e: MessageEvent<ArrayBuffer>) => {
      if (!this.running || this.ws.readyState !== WebSocket.OPEN) return;
      this.ws.send(e.data); // keep sending through silence: the server uses pauses to end sentences
      if (opts.onLevel) opts.onLevel(rms(new Int16Array(e.data)));
      if (opts.onBacklog && this.ws.bufferedAmount > BACKLOG_WARN_BYTES) opts.onBacklog(this.ws.bufferedAmount);
    };
    source.connect(this.node); // not connected to ctx.destination: no echo
    this.running = true;
  }

  stop(): void {
    if (!this.running) return;
    this.running = false;
    if (this.ws.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify({ type: 'audio.stop' }));
    this.node?.port.close();
    this.node?.disconnect();
    this.stream?.getTracks().forEach((t) => t.stop());
    void this.ctx?.close();
    this.node = this.stream = this.ctx = undefined;
  }
}

function rms(frame: Int16Array): number {
  let sum = 0;
  for (const s of frame) sum += s * s;
  return Math.sqrt(sum / frame.length) / 0x8000;
}
