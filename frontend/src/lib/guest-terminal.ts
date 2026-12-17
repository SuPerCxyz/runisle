import { ApiError, newIdempotencyKey, queryPath, type ApiClient } from "./api";

export type TerminalView = {
  pty_id: string;
  state: "running" | "exited" | "closed" | "expired" | "lost";
  rows: number;
  cols: number;
  output: string;
  output_cursor: string;
  truncated: boolean;
  next_input_sequence: number;
  eof: boolean;
};

type Size = { rows: number; cols: number };
type Listener = {
  output: (bytes: Uint8Array, truncated: boolean) => void;
  status: (value: TerminalView["state"], eof: boolean, truncated: boolean) => void;
  failure: (error: unknown, discardedInput: boolean) => void;
  overflow: () => void;
};

const maxInput = 64 * 1024;
const delay = 350;

function toBase64(bytes: Uint8Array) {
  let encoded = "";
  for (let i = 0; i < bytes.length; i += 8192) {
    encoded += String.fromCharCode(...bytes.subarray(i, i + 8192));
  }
  return btoa(encoded);
}

export function terminalAccessDenied(error: unknown) {
  return error instanceof ApiError && [401, 403, 404].includes(error.status);
}

export function terminalWriteRejected(error: unknown) {
  return error instanceof ApiError && error.status >= 400 && error.status < 500 && !error.retryable;
}

export class GuestTerminalChannel {
  private readonly controller = new AbortController();
  private readonly input = new Uint8Array(maxInput);
  private size?: Size;
  private sentSize?: Size;
  private pendingSize?: { key: string; value: Size };
  private inputSize = 0;
  private pendingInput?: { key: string; sequence: number; input: string; length: number };
  private cursor = "0";
  private sequence = 0;
  private writable = false;
  private running = false;
  private initialized = false;
  private eof = false;
  private failed = false;
  private timer?: number;
  private nextPollAt = 0;

  constructor(private api: ApiClient, private path: string, private listener: Listener) {}

  start() {
    this.failed = false;
    this.schedule(0);
  }

  stop() {
    this.controller.abort();
    window.clearTimeout(this.timer);
    this.discardInput();
  }

  write(bytes: Uint8Array) {
    if (!this.writable || this.eof || this.failed || !this.initialized || !bytes.length) return;
    if (this.inputSize + (this.pendingInput?.length ?? 0) + bytes.length > maxInput) {
      this.listener.overflow();
      return;
    }
    this.input.set(bytes, this.inputSize);
    this.inputSize += bytes.length;
    this.schedule(35);
  }

  resize(size: Size) {
    this.size = size;
    this.schedule(35);
  }

  allowInput(allowed: boolean) {
    this.writable = allowed;
    if (!allowed && this.discardInput()) this.listener.overflow();
  }

  private schedule(after: number) {
    if (this.running || this.eof || this.failed || this.controller.signal.aborted) return;
    const at = performance.now() + after;
    if (this.timer !== undefined && this.nextPollAt <= at) return;
    window.clearTimeout(this.timer);
    this.nextPollAt = at;
    this.timer = window.setTimeout(() => {
      this.timer = undefined;
      void this.poll();
    }, after);
  }

  private discardInput() {
    const hadInput = this.inputSize !== 0 || this.pendingInput !== undefined;
    this.input.fill(0, 0, this.inputSize);
    this.inputSize = 0;
    this.pendingInput = undefined;
    return hadInput;
  }

  private signal() {
    return AbortSignal.any([this.controller.signal, AbortSignal.timeout(8000)]);
  }

  private async flushInput() {
    if (this.inputSize && !this.pendingInput) {
      this.pendingInput = { key: newIdempotencyKey(), input: toBase64(this.input.subarray(0, this.inputSize)),
        sequence: this.sequence, length: this.inputSize };
      this.input.fill(0, 0, this.inputSize);
      this.inputSize = 0;
    }
    if (!this.pendingInput) return;
    const { key, input, sequence } = this.pendingInput;
    const result = await this.api.writeWithKey<TerminalView>("POST", this.path + "/input", key, { input, sequence }, this.signal());
    this.pendingInput = undefined;
    this.sequence = result.next_input_sequence;
  }

  private async flushSize() {
    const size = this.size;
    if (!this.pendingSize && size && (size.rows !== this.sentSize?.rows || size.cols !== this.sentSize?.cols)) {
      this.pendingSize = { key: newIdempotencyKey(), value: size };
    }
    if (!this.pendingSize) return;
    const { key, value } = this.pendingSize;
    const result = await this.api.writeWithKey<TerminalView>("POST", this.path + "/size", key, value, this.signal());
    this.sentSize = { rows: result.rows, cols: result.cols };
    this.pendingSize = undefined;
  }

  private async poll() {
    this.running = true;
    try {
      if (this.initialized && this.writable) {
        await this.flushInput();
        if (this.writable) await this.flushSize();
      }
      const view = await this.api.read<TerminalView>(queryPath(this.path, { cursor: this.cursor }), this.signal());
      if (this.controller.signal.aborted) return;
      this.cursor = view.output_cursor;
      this.sequence = view.next_input_sequence;
      this.initialized = view.state === "running";
      this.eof = view.eof;
      this.sentSize = { rows: view.rows, cols: view.cols };
      if (view.truncated || view.output) this.listener.output(Uint8Array.from(atob(view.output), (byte) => byte.charCodeAt(0)), view.truncated);
      if (this.eof) this.discardInput();
      this.listener.status(view.state, view.eof, view.truncated);
    } catch (error) {
      if (this.controller.signal.aborted) return;
      this.failed = true;
      let discarded = false;
      if (terminalWriteRejected(error)) {
        discarded = this.discardInput();
        this.pendingSize = undefined;
        this.initialized = false;
      }
      this.listener.failure(error, discarded);
    } finally {
      this.running = false;
      this.schedule(this.inputSize && this.writable ? 0 : delay);
    }
  }
}
