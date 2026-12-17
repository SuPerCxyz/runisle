import { ApiError } from "@/lib/api";

const maxTimeline = 8 * 1024 * 1024;

function invalid(): never {
  throw new ApiError(422, "ARTIFACT_UNVERIFIED", "This file is not a verified action timeline.");
}

// The server builds a fresh, single-member ZIP with a signed data descriptor.
// No resource members, filenames, external sources or network data are opened.
async function readTimeline(file: Blob) {
  if (!globalThis.DecompressionStream) throw new ApiError(422, "TRACE_UNAVAILABLE", "Download to view this trace offline.");
  const data = await file.arrayBuffer();
  if (data.byteLength < 136 || data.byteLength > 1024 * 1024) invalid();
  const view = new DataView(data);
  const word = (p: number) => view.getUint16(p, true);
  const uint = (p: number) => view.getUint32(p, true);
  const name = (p: number) => new TextDecoder().decode(new Uint8Array(data, p, 11));
  const end = data.byteLength - 22;
  const index = end - 57;
  if (uint(end) !== 0x06054b50 || uint(end + 4) !== 0 || word(end + 8) !== 1 || word(end + 10) !== 1 ||
      uint(end + 12) !== 57 || uint(end + 16) !== index || word(end + 20) !== 0 ||
      uint(index) !== 0x02014b50 || word(index + 8) !== 8 || word(index + 10) !== 8 ||
      word(index + 28) !== 11 || uint(index + 30) !== 0 || uint(index + 42) !== 0 || name(index + 46) !== "trace.trace" ||
      uint(0) !== 0x04034b50 || word(6) !== 8 || word(8) !== 8 || word(26) !== 11 || word(28) !== 0 || name(30) !== "trace.trace") invalid();
  const packed = uint(index + 20);
  const bytes = uint(index + 24);
  if (!packed || bytes < 1 || bytes > maxTimeline || 41 + packed + 16 !== index ||
      uint(index - 16) !== 0x08074b50 || uint(index - 12) !== uint(index + 16) ||
      uint(index - 8) !== packed || uint(index - 4) !== bytes) invalid();
  const reader = file.slice(41, 41 + packed).stream().pipeThrough(new DecompressionStream("deflate-raw")).getReader();
  const out = new Uint8Array(bytes);
  let at = 0;
  try {
    for (;;) {
      const { done, value } = await reader.read();
      if (done) break;
      if (at + value.byteLength > bytes) invalid();
      out.set(value, at);
      at += value.byteLength;
    }
  } finally {
    await reader.cancel().catch(() => undefined);
  }
  if (at !== bytes) invalid();
  return new TextDecoder("utf-8", { fatal: true }).decode(out);
}

type Action = { method: string; start: number; end?: number; failed?: boolean };

function milliseconds(x: unknown): number {
  if (typeof x !== "number" || !Number.isFinite(x) || x < 0 || x >= Number.MAX_SAFE_INTEGER) invalid();
  return x;
}

// Render an inert document. Only bounded numbers, approved browser names,
// action identifiers and fixed words are allowed to cross the iframe boundary.
export async function traceDocument(file: Blob, chinese: boolean): Promise<string> {
  try {
    const text = await readTimeline(file);
    const events = text.trimEnd().split("\n", 8194);
    if (events.length < 2 || events.length > 8193) invalid();
    const context = JSON.parse(events[0]);
    const engine = context.browserName;
    if (context.type !== "context-options" || context.version !== 8 ||
        !["chromium", "firefox", "webkit"].includes(engine)) invalid();
    const calls = new Map<string, Action>();
    for (const record of events.slice(1)) {
      const item = JSON.parse(record);
      if (typeof item.callId !== "string" || !/^call@[0-9]{1,4}$/.test(item.callId)) invalid();
      if (item.type === "before") {
        if (calls.size >= 4096 || calls.has(item.callId) || typeof item.method !== "string" || !/^[a-zA-Z]{1,40}$/.test(item.method)) invalid();
        calls.set(item.callId, { method: item.method, start: milliseconds(item.startTime) });
      } else if (item.type === "after") {
        const call = calls.get(item.callId);
        if (!call || call.end !== undefined || milliseconds(item.endTime) < call.start) invalid();
        call.end = item.endTime;
        call.failed = !!item.error;
      } else invalid();
    }
    if (!calls.size) invalid();
    const t = (zh: string, en: string) => chinese ? zh : en;
    const rows = [...calls.values()].map((action, i) => {
      const state = action.end === undefined ? t("未结束", "Unfinished") :
        action.failed ? t("失败", "Failed") : t("完成", "Completed");
      const duration = action.end === undefined ? "—" : (action.end - action.start).toFixed(1);
      return "<tr><td>" + (i + 1) + "</td><th scope=row>" + action.method + "</th><td>" + duration + "</td><td>" + state + "</td></tr>";
    });
    return '<!doctype html><html><head><meta charset="utf-8"><meta http-equiv="Content-Security-Policy" content="default-src \'none\'; style-src \'unsafe-inline\'; base-uri \'none\'; form-action \'none\'">' +
      "<style>:root{color-scheme:light dark}body{font:14px/1.6 system-ui;margin:12px}table{border-collapse:collapse;width:100%;table-layout:fixed}" +
      "caption{text-align:left;font-weight:bold;font-size:16px}th,td{border-bottom:1px solid;padding:6px 2px;overflow-wrap:anywhere;text-align:left}" +
      "thead th:first-child{width:12%}thead th:nth-child(2){width:38%}thead th:nth-child(3){width:28%}</style></head><body><table><caption>" +
      engine + " · " + calls.size + t(" 个动作", " actions") + "</caption><thead><tr><th>#</th><th>" + t("动作", "Action") +
      "</th><th>" + t("耗时 (ms)", "Time (ms)") + "</th><th>" + t("结果", "Result") + "</th></tr></thead><tbody>" +
      rows.join("") + "</tbody></table></body></html>";
  } catch (error) {
    if (error instanceof ApiError) throw error;
    invalid();
  }
}
