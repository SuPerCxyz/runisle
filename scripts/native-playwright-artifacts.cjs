const { mkdtemp, readFile, rm, stat, writeFile } = require('node:fs/promises');
const { join } = require('node:path');
const { tmpdir } = require('node:os');
const { createHash } = require('node:crypto');

const capability = 'runisle-native-artifacts/1';
const maxFile = 1024 * 1024;
const maxLog = 128 * 1024;
const suffix = new Map([
  ['stdout', '.stdout.txt'], ['stderr', '.stderr.txt'], ['trace', '.trace.zip'], ['video', '.webm'],
]);

class ArtifactCapture {
  constructor(request) {
    this.collect = request?.collect_on;
    this.kinds = new Set((request?.kinds ?? []).filter(kind => suffix.has(kind)));
    this.logs = new Map();
    this.kept = new Map();
    this.hasFailure = false;
  }

  log(kind, level, value) {
    if (!this.kinds.has(kind)) return;
    const log = this.logs.get(kind) ?? { bytes: 0, lines: [] };
    if (log.bytes >= maxLog) return;
    // Escape control characters and keep browser messages in a single physical line.
    const line = Buffer.from(`[${level}] ${JSON.stringify(String(value).slice(0, 8000))}\n`);
    if (log.bytes + line.length > maxLog - 32) {
      log.lines.push(Buffer.from('[truncated]\n'));
      log.bytes = maxLog;
    } else {
      log.lines.push(line);
      log.bytes += line.length;
    }
    this.logs.set(kind, log);
  }

  observe(page) {
    page.on('console', message => {
      const level = message.type();
      this.log(['error', 'warning'].includes(level) ? 'stderr' : 'stdout', level, message.text());
    });
    page.on('pageerror', error => this.log('stderr', 'pageerror', error.message));
  }

  async open(browser, options) {
    const media = this.kinds.has('video') || this.kinds.has('trace');
    const directory = media ? await mkdtemp(join(tmpdir(), 'runisle-capture-')) : undefined;
    let context;
    try {
      if (this.kinds.has('video')) {
        options.recordVideo = { dir: directory, size: options.viewport };
      }
      context = await browser.newContext(options);
      if (this.kinds.has('trace')) {
        await context.tracing.start({ screenshots: false, snapshots: false, sources: false });
      }
      context.on('page', page => this.observe(page));
      return { context, directory };
    } catch (error) {
      await context?.close();
      if (directory) await rm(directory, { recursive: true, force: true });
      throw error;
    }
  }

  async finish(session, page, passed) {
    const { context, directory } = session;
    try {
      // Retain one representative browser recording per attempt. Prefer the first
      // failed case, including a failure followed by a successful framework retry.
      const keep = !this.hasFailure;
      const trace = directory && join(directory, 'trace.zip');
      let traced = false;
      if (this.kinds.has('trace')) {
        traced = await context.tracing.stop(keep ? { path: trace } : {}).then(() => keep, () => false);
      }
      const video = keep && this.kinds.has('video') ? page?.video() : undefined;
      await context.close();
      if (!keep) return;
      this.hasFailure = !passed;
      if (this.kinds.has('trace')) {
        this.kept.set('trace', traced ? await boundedFile(trace) : { reason: 'CAPTURE_UNAVAILABLE' });
      }
      if (this.kinds.has('video')) {
        const path = video && await video.path().catch(() => undefined);
        this.kept.set('video', path ? await boundedFile(path) : { reason: 'CAPTURE_UNAVAILABLE' });
      }
    } finally {
      if (directory) await rm(directory, { recursive: true, force: true });
    }
  }

  async save(path, passed) {
    if (passed && this.collect === 'failure' && !this.hasFailure) return [];
    const artifacts = [];
    for (const kind of this.kinds) {
      const log = this.logs.get(kind);
      const item = this.kept.get(kind) ?? (log ? { body: Buffer.concat(log.lines) } : { reason: 'NO_BROWSER_OUTPUT' });
      if (!item.body) {
        artifacts.push({ kind, unavailable_reason: item.reason });
        continue;
      }
      await writeFile(path + suffix.get(kind), item.body, { flag: 'wx', mode: 0o600 });
      const sha256 = createHash('sha256').update(item.body).digest('hex');
      artifacts.push({ kind, size_bytes: item.body.length, sha256 });
    }
    return artifacts;
  }
}

async function boundedFile(path) {
  const info = await stat(path).catch(() => undefined);
  if (!info?.isFile() || info.size === 0) return { reason: 'CAPTURE_UNAVAILABLE' };
  if (info.size > maxFile) return { reason: 'ARTIFACT_SIZE_LIMIT' };
  return { body: await readFile(path) };
}

module.exports = { ArtifactCapture, capability };
