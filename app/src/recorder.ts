// The recorder turns speech into 16 kHz mono PCM and hands it to Go, which
// wraps it in a WAV and uploads it.
//
// The webview hands back whatever the system encodes (AAC in WebM on macOS,
// Opus in Ogg on Linux), which no Go side of this app can decode without a
// codec. So the page decodes it with the Web Audio API — which the system
// provides — resamples it to 16 kHz, and sends raw samples. The result is one
// format that every speech API takes and no native dependency to ship.

export type RecorderState = "idle" | "requesting" | "recording" | "finishing";

export interface RecorderEvents {
  onState?: (state: RecorderState) => void;
  onLevel?: (level: number) => void;
  onError?: (message: string) => void;
  /** onDone receives the recording as little-endian int16 samples. */
  onDone?: (samples: Int16Array, seconds: number) => void;
}

function micError(err: unknown): string {
  const name = err instanceof DOMException ? err.name : "";
  if (name === "NotAllowedError" || name === "SecurityError") {
    return "没有麦克风权限。请在系统设置里允许 ToGo 使用麦克风。";
  }
  if (
    name === "NotFoundError" ||
    name === "OverconstrainedError" ||
    name === "NotReadableError" ||
    name === "AbortError"
  ) {
    return "没有可用的麦克风。";
  }
  return "打不开麦克风，请检查设备后重试。";
}

const TARGET_RATE = 16000;
const MAX_SECONDS = 120;

export class Recorder {
  private events: RecorderEvents;
  private stream: MediaStream | null = null;
  private context: AudioContext | null = null;
  private processor: ScriptProcessorNode | null = null;
  private source: MediaStreamAudioSourceNode | null = null;
  private chunks: Float32Array[] = [];
  private frames = 0;
  private startedAt = 0;
  private state: RecorderState = "idle";
  private maxTimer: number | undefined;

  constructor(events: RecorderEvents = {}) {
    this.events = events;
  }

  get current(): RecorderState {
    return this.state;
  }

  get isRecording(): boolean {
    return this.state === "recording";
  }

  private setState(state: RecorderState) {
    this.state = state;
    this.events.onState?.(state);
  }

  /** start opens the microphone and begins buffering. */
  async start(): Promise<void> {
    if (this.state === "recording" || this.state === "requesting") return;
    this.setState("requesting");
    try {
      // Hints, not requirements: an exact channel count throws
      // OverconstrainedError on machines that have no matching device.
      this.stream = await navigator.mediaDevices.getUserMedia({
        audio: {
          echoCancellation: { ideal: true },
          noiseSuppression: { ideal: true },
          autoGainControl: { ideal: true },
        },
      });
    } catch (err) {
      this.setState("idle");
      this.events.onError?.(micError(err));
      return;
    }

    this.chunks = [];
    this.frames = 0;
    this.context = new AudioContext();
    const rate = this.context.sampleRate;
    this.source = this.context.createMediaStreamSource(this.stream);
    // A ScriptProcessor is deprecated but works everywhere the webview does,
    // including WKWebView, where AudioWorklet needs a module the custom scheme
    // serves awkwardly.
    this.processor = this.context.createScriptProcessor(4096, 1, 1);
    const bufferSize = 4096;
    this.processor.onaudioprocess = (event: AudioProcessingEvent) => {
      const input = event.inputBuffer.getChannelData(0);
      // Keep a copy: the buffer is reused by the next callback.
      this.chunks.push(new Float32Array(input));
      this.frames += input.length;
      if (this.events.onLevel) {
        let peak = 0;
        for (let i = 0; i < input.length; i += 16) {
          const v = Math.abs(input[i] ?? 0);
          if (v > peak) peak = v;
        }
        this.events.onLevel(Math.min(1, peak * 3));
      }
      if (this.frames > MAX_SECONDS * rate) {
        void this.stop();
      }
    };
    this.source.connect(this.processor);
    this.processor.connect(this.context.destination);
    this.startedAt = performance.now();
    this.setState("recording");
    this.maxTimer = window.setTimeout(() => void this.stop(), MAX_SECONDS * 1000);
  }

  /** stop ends the recording and hands the samples over. */
  async stop(): Promise<void> {
    if (this.state !== "recording") return;
    this.setState("finishing");
    if (this.maxTimer !== undefined) {
      window.clearTimeout(this.maxTimer);
      this.maxTimer = undefined;
    }
    const rate = this.context?.sampleRate ?? 48000;
    const chunks = this.chunks;
    this.teardown();

    try {
      const merged = merge(chunks);
      const downsampled = resample(merged, rate, TARGET_RATE);
      const seconds = downsampled.length / TARGET_RATE;
      if (seconds < 0.35) {
        this.events.onError?.("录音太短了，再说一次？");
        this.setState("idle");
        return;
      }
      const pcm = toInt16(downsampled);
      this.setState("idle");
      this.events.onDone?.(pcm, seconds);
    } catch (err) {
      console.error(err);
      this.events.onError?.("处理录音失败，请再试一次。");
      this.setState("idle");
    }
  }

  /** cancel drops the recording without handing it over. */
  cancel(): void {
    if (this.maxTimer !== undefined) {
      window.clearTimeout(this.maxTimer);
      this.maxTimer = undefined;
    }
    this.teardown();
    this.setState("idle");
  }

  private teardown() {
    if (this.processor) {
      this.processor.disconnect();
      this.processor.onaudioprocess = null;
      this.processor = null;
    }
    this.source?.disconnect();
    this.source = null;
    this.stream?.getTracks().forEach((track) => track.stop());
    this.stream = null;
    const context = this.context;
    this.context = null;
    void context?.close().catch(() => {});
  }
}

/** merge joins the chunks the processor handed over. */
function merge(chunks: Float32Array[]): Float32Array {
  let length = 0;
  for (const chunk of chunks) length += chunk.length;
  const out = new Float32Array(length);
  let offset = 0;
  for (const chunk of chunks) {
    out.set(chunk, offset);
    offset += chunk.length;
  }
  return out;
}

/**
 * resample turns samples at fromRate into samples at toRate, with a windowed
 * average: speech recognition does not need a studio-grade resampler, and this
 * one neither aliases badly nor pulls in a library.
 */
export function resample(input: Float32Array, fromRate: number, toRate: number): Float32Array {
  if (fromRate === toRate) return input;
  const ratio = fromRate / toRate;
  const length = Math.floor(input.length / ratio);
  const out = new Float32Array(length);
  for (let i = 0; i < length; i++) {
    const start = Math.floor(i * ratio);
    const end = Math.min(input.length, Math.floor((i + 1) * ratio));
    let sum = 0;
    let count = 0;
    for (let j = start; j < end; j++) {
      sum += input[j] ?? 0;
      count++;
    }
    out[i] = count > 0 ? sum / count : 0;
  }
  return out;
}

/** toInt16 clamps and converts float samples to 16-bit. */
function toInt16(samples: Float32Array): Int16Array {
  const out = new Int16Array(samples.length);
  for (let i = 0; i < samples.length; i++) {
    const v = Math.max(-1, Math.min(1, samples[i] ?? 0));
    out[i] = v < 0 ? v * 0x8000 : v * 0x7fff;
  }
  return out;
}

/** toBase64 encodes 16-bit samples for the Go side, which expects base64. */
export function toBase64(samples: Int16Array): string {
  const bytes = new Uint8Array(samples.buffer, samples.byteOffset, samples.byteLength);
  let binary = "";
  const chunk = 0x8000;
  for (let i = 0; i < bytes.length; i += chunk) {
    binary += String.fromCharCode(...bytes.subarray(i, i + chunk));
  }
  return btoa(binary);
}
