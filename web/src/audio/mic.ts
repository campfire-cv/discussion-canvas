// Microphone → session WebSocket, per docs/frontend-integration.md.
//
//   const mic = new MicStreamer(ws);          // ws: the session WebSocket (open or connecting)
//   await mic.start({ language: 'en' });      // asks for mic permission, sends audio.start
//   mic.attach(newWs);                        // after a reconnect: resumes on the new socket
//   mic.stop();                               // sends audio.stop; last lines still arrive
//
// While the socket is down the mic keeps capturing and buffers up to
// maxBufferMs of audio; on attach() it sends audio.start again (same mic_id,
// so the server hands it the mic even if the old socket hasn't timed out yet)
// and flushes the buffer, so nothing said during a short drop is lost.
//
// Needs a secure context: http://localhost works; other hosts need https.

const workletUrl = new URL('./pcm-worklet.js', import.meta.url);

const FRAME_MS = 80; // the worklet posts 1920 samples at 24 kHz
/** If this many bytes are queued in the socket, the network can't keep up. */
const BACKLOG_WARN_BYTES = 48_000 * 2; // ~2 s of audio

/** live: audio is flowing. buffering: no usable socket; audio is kept until attach(). */
export type MicState = 'idle' | 'live' | 'buffering';

export interface MicOptions {
  language?: string; // Gradium language: en, fr, de, …, any, or "en,fr"
  deviceId?: string; // from navigator.mediaDevices.enumerateDevices()
  maxBufferMs?: number; // audio kept while disconnected (default 10 s); oldest dropped beyond it
  onLevel?: (rms: number) => void; // 0..1 per 80 ms frame, for a level meter
  onBacklog?: (queuedBytes: number) => void; // called while the socket is backed up
  onState?: (state: MicState, info: { bufferedMs: number; droppedMs: number }) => void;
}

export class MicStreamer {
  private ctx?: AudioContext;
  private stream?: MediaStream;
  private node?: AudioWorkletNode;
  private opts: MicOptions = {};
  private micId = '';
  private state: MicState = 'idle';
  private started = false; // audio.start sent on the current socket
  private queue: ArrayBuffer[] = [];
  private dropped = 0; // frames dropped from a full buffer since the last flush
  private unbind?: () => void;
  // Reassigned by attach() on a reconnect, so not readonly. Written out as a
  // field rather than a constructor parameter property: the app builds with
  // `erasableSyntaxOnly`, which rejects that shorthand.
  private ws: WebSocket;

  constructor(ws: WebSocket) {
    this.ws = ws;
  }

  get active(): boolean {
    return this.state !== 'idle';
  }

  get currentState(): MicState {
    return this.state;
  }

  /**
   * The capture stream, while one is open. Exposed so the UI can tap it for a
   * level meter instead of asking for the microphone a second time.
   */
  get mediaStream(): MediaStream | null {
    return this.stream ?? null;
  }

  async start(opts: MicOptions = {}): Promise<void> {
    if (this.active) return;
    const s = this.ws.readyState;
    if (s !== WebSocket.OPEN && s !== WebSocket.CONNECTING) throw new Error('session WebSocket is closed');
    this.opts = opts;
    this.micId = 'm_' + crypto.randomUUID();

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
    this.node.port.onmessage = (e: MessageEvent<ArrayBuffer>) => this.onFrame(e.data);
    source.connect(this.node); // not connected to ctx.destination: no echo

    this.setState('buffering');
    this.bind(this.ws);
  }

  /**
   * Switch to a new session socket (after a reconnect). Call it as soon as the
   * new WebSocket is created; the mic resumes when it opens.
   */
  attach(ws: WebSocket): void {
    if (ws === this.ws) return;
    this.unbind?.();
    this.ws = ws;
    this.started = false;
    if (this.active) {
      this.setState('buffering');
      this.bind(ws);
    }
  }

  stop(): void {
    if (!this.active) return;
    if (this.started && this.ws.readyState === WebSocket.OPEN) this.ws.send(JSON.stringify({ type: 'audio.stop' }));
    this.unbind?.();
    this.unbind = undefined;
    this.node?.port.close();
    this.node?.disconnect();
    this.stream?.getTracks().forEach((t) => t.stop());
    void this.ctx?.close();
    this.node = this.stream = this.ctx = undefined;
    this.queue = [];
    this.dropped = 0;
    this.started = false;
    this.setState('idle');
  }

  private bind(ws: WebSocket): void {
    const onOpen = () => this.resume();
    const onClose = () => {
      this.started = false;
      if (this.active) this.setState('buffering');
    };
    ws.addEventListener('open', onOpen);
    ws.addEventListener('close', onClose);
    this.unbind = () => {
      ws.removeEventListener('open', onOpen);
      ws.removeEventListener('close', onClose);
    };
    if (ws.readyState === WebSocket.OPEN) this.resume();
  }

  /** audio.start on the current socket, then everything buffered meanwhile. */
  private resume(): void {
    if (!this.active || this.started || this.ws.readyState !== WebSocket.OPEN) return;
    this.ws.send(
      JSON.stringify({
        type: 'audio.start',
        sample_rate: 24000,
        encoding: 'pcm16le',
        channels: 1,
        language: this.opts.language ?? 'en',
        mic_id: this.micId,
      }),
    );
    this.started = true;
    this.setState('live'); // reports what was buffered/dropped during the outage
    for (const f of this.queue) this.ws.send(f);
    this.queue = [];
    this.dropped = 0;
  }

  private onFrame(frame: ArrayBuffer): void {
    if (!this.active) return;
    const { onLevel, onBacklog } = this.opts;
    if (onLevel) onLevel(rms(new Int16Array(frame)));
    if (this.started && this.ws.readyState === WebSocket.OPEN) {
      this.ws.send(frame); // keep sending through silence: the server uses pauses to end sentences
      if (onBacklog && this.ws.bufferedAmount > BACKLOG_WARN_BYTES) onBacklog(this.ws.bufferedAmount);
      return;
    }
    this.queue.push(frame);
    const max = Math.max(1, Math.round((this.opts.maxBufferMs ?? 10_000) / FRAME_MS));
    while (this.queue.length > max) {
      this.queue.shift();
      this.dropped++;
    }
    if (this.started) {
      // The socket closed under us without a close event yet (CLOSING).
      this.started = false;
      this.setState('buffering');
    }
  }

  private setState(state: MicState): void {
    const changed = state !== this.state;
    this.state = state;
    if (changed && this.opts.onState) {
      this.opts.onState(state, { bufferedMs: this.queue.length * FRAME_MS, droppedMs: this.dropped * FRAME_MS });
    }
  }
}

function rms(frame: Int16Array): number {
  let sum = 0;
  for (const s of frame) sum += s * s;
  return Math.sqrt(sum / frame.length) / 0x8000;
}
