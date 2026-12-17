const assert = require('node:assert/strict');
const { spawn } = require('node:child_process');
const { createHash } = require('node:crypto');
const os = require('node:os');
const { readFile, realpath, writeFile } = require('node:fs/promises');
const { basename, dirname, join } = require('node:path');
const { setTimeout: delay } = require('node:timers/promises');
const { openOriginGate } = require('./native-playwright-origin.cjs');
const suiteRunner = 'runisle-native-suite/2';

const digest = bytes => createHash('sha256').update(bytes).digest('hex');

async function workspaceFile(path, sha256) {
  const resolved = await realpath(path);
  assert(resolved.startsWith('/workspace/'));
  assert.equal(digest(await readFile(resolved)), sha256);
  return resolved;
}

async function executeCase(browser, origin, spec, test, number, capture) {
  const gate = await openOriginGate(origin);
  let session;
  let page;
  let passed = false;
  try {
    if (spec.origin !== origin.origin) throw new Error('INVALID_TARGET_ORIGIN');
    session = await capture.open(browser, {
      viewport: { width: 320, height: 240 }, serviceWorkers: 'block', proxy: gate.proxy,
    });
    const { context } = session;
    await gate.bind(context);
    page = await context.newPage();
    const response = await page.goto(spec.origin, { timeout: 8000 });
    if (!response?.ok() || new URL(page.url()).origin !== spec.origin) throw new Error('TARGET_NAVIGATION_FAILED');
    try {
      await test({ page, assert, baseURL: spec.origin, retry: number });
      passed = true;
    } catch {
      passed = false;
    }
    assert.equal(new URL(page.url()).origin, origin.origin);
    return { passed, screenshot: await page.screenshot({ timeout: 5000 }) };
  } finally {
    try {
      if (session) await capture.finish(session, page, passed && !gate.denied);
    } finally {
      await gate.close();
      if (gate.denied) throw Object.assign(new Error('TARGET_ORIGIN_DENIED'), { code: 'TARGET_ORIGIN_DENIED' });
    }
  }
}

async function executeCases(spec, browser, origin, suite, capture) {
  const tests = spec.cases ?? [{ id: 'suite', file: basename(suite), sha256: spec.suite_sha256 }];
  const retries = spec.framework_retries ?? 0;
  assert(Number.isInteger(retries) && retries >= 0 && retries <= 10);
  assert(Array.isArray(tests) && tests.length > 0 && tests.length <= 32);
  let failedScreenshot;
  let latestScreenshot;
  const cases = [];
  for (const item of tests) {
    assert.equal(basename(item.file), item.file);
    const test = require(await workspaceFile(join(dirname(suite), item.file), item.sha256));
    if (typeof test !== 'function') throw new Error('SUITE_ENTRYPOINT_INVALID');
    const outcomes = [];
    for (let number = 0; number <= retries; number++) {
      const result = await executeCase(browser, origin, spec, test, number, capture);
      outcomes.push(result.passed);
      latestScreenshot = result.screenshot;
      if (result.passed) break;
      failedScreenshot ??= result.screenshot;
    }
    cases.push({ id: item.id, outcomes });
  }
  return { cases, passed: cases.every(item => item.outcomes.at(-1)), screenshot: failedScreenshot ?? latestScreenshot };
}

async function execute() {
  const playwright = require('/opt/runisle-browser/node_modules/playwright');
  const framework = require('/opt/runisle-browser/node_modules/playwright/package.json').version;
  const { ArtifactCapture } = require('./artifacts.cjs');
  const spec = JSON.parse(Buffer.from(process.argv[2], 'base64url'));
  const capture = new ArtifactCapture(spec.artifact_capture);
  const origin = new URL(spec.origin);
  assert.equal(origin.hostname, '127.0.0.1');
  assert.equal(origin.protocol, 'http:');
  assert.equal(origin.origin, spec.origin);
  assert.match(spec.tag, /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/);
  assert(['chromium', 'firefox', 'webkit'].includes(spec.engine));
  assert.equal(framework, spec.framework);
  const suite = await workspaceFile(spec.suite, spec.suite_sha256);
  const app = await workspaceFile(spec.app, spec.app_sha256);
  const healthPath = spec.health || '/';
  const health = new URL(healthPath, origin);
  assert.equal(health.origin, origin.origin);
  const decodedHealth = decodeURIComponent(healthPath);
  assert(healthPath.startsWith('/') && !decodedHealth.startsWith('//') &&
    !/[\\?#\x00-\x20\x7f]/.test(healthPath) && !/[\\?#\x00-\x1f\x7f]/.test(decodedHealth));
  const processApp = spec.existing_app ? null : spawn('/usr/bin/node', [app], {
    cwd: '/workspace', stdio: 'ignore',
    env: { PATH: '/usr/bin:/bin', HOME: '/workspace', HOST: '127.0.0.1', PORT: origin.port, BASE_URL: spec.origin },
  });
  let launchError;
  processApp?.on('error', error => { launchError = error; });
  let browser;
  let failure;
  try {
    const deadline = Date.now() + 12000;
    while (true) {
      if (launchError || (processApp && processApp.exitCode !== null) || Date.now() >= deadline) throw new Error('APP_READINESS_FAILED');
      const response = await fetch(health, { redirect: 'manual', signal: AbortSignal.timeout(750) }).catch(() => null);
      if (response) {
        await response.body?.cancel();
        if (response.ok) break;
      }
      await delay(150);
    }
    browser = await playwright[spec.engine].launch({
      headless: true, timeout: 12000, ...(spec.engine === 'chromium' && { chromiumSandbox: true }),
    });
    assert.equal(browser.version(), spec.version);
    const { passed, screenshot, cases } = await executeCases(spec, browser, origin, suite, capture);
    const artifactPath = '/workspace/suite-' + spec.tag;
    await writeFile(artifactPath + '.png', screenshot, { flag: 'wx', mode: 0o600 });
    const result = { tag: spec.tag, engine: spec.engine, version: browser.version(), framework, passed,
      kernel: os.release(), arch: process.arch, uid: process.getuid(), origin: origin.origin,
      app_sha256: spec.app_sha256, suite_sha256: spec.suite_sha256, screenshot_sha256: digest(screenshot) };
    if (spec.artifact_capture) result.captured_artifacts = await capture.save(artifactPath, passed);
    if (spec.cases) {
      result.cases = cases;
      result.test_inventory_sha256 = spec.test_inventory_sha256;
      result.suite_runner = suiteRunner;
      result.shard = spec.shard;
    }
    await writeFile(artifactPath + '.json', JSON.stringify(result), { flag: 'wx', mode: 0o600 });
    process.exitCode = passed ? 0 : 1;
  } catch (error) {
    failure = error;
    throw error;
  } finally {
    // Preserve a scope denial across teardown. Only previously successful
    // attempts can become cleanup errors, never the reverse.
    let cleanupError;
    try { await browser?.close(); } catch (error) { cleanupError = error; }
    try { processApp?.kill('SIGTERM'); } catch (error) { cleanupError ??= error; }
    if (!failure && cleanupError) throw cleanupError;
  }
}

if (require.main !== module) {
  module.exports = { executeCase };
} else if (process.argv[2] === '--capabilities') {
  console.log(suiteRunner);
} else if (process.argv[2] === '--origin-capabilities') {
  console.log('runisle-native-origin/1');
} else if (process.argv[2] === '--artifact-capabilities') {
  console.log(require('./artifacts.cjs').capability);
} else {
  execute().catch(error => {
    const denied = error?.code === 'TARGET_ORIGIN_DENIED';
    console.error(denied ? 'TARGET_ORIGIN_DENIED' : 'BROWSER_EXECUTION_FAILED');
    process.exitCode = denied ? 3 : 2;
  });
}
