// Uses only the pinned Playwright package and two fresh loopback listeners.
const assert = require('node:assert/strict');
const { randomBytes } = require('node:crypto');
const { once } = require('node:events');
const { createServer } = require('node:http');
const { createRequire } = require('node:module');
const { gzipSync } = require('node:zlib');
const { executeCase } = require('./native-playwright-run.cjs');
const { ArtifactCapture } = require('./native-playwright-artifacts.cjs');
const frontend = createRequire(require.resolve('../frontend/package.json'));
const playwright = frontend('@playwright/test');
const lock = require('../versions.lock.json').native_playwright_fixture;

async function listen(server) {
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return 'http://127.0.0.1:' + server.address().port;
}

async function stop(server) {
  if (!server.listening) return;
  server.closeAllConnections();
  await new Promise(resolve => server.close(resolve));
}

async function run(engine) {
  assert.equal(frontend('@playwright/test/package.json').version, lock.version);
  let denied = 0;
  let submitted = 0;
  let accepted = 0;
  const tag = randomBytes(16).toString('hex');
  const escaped = createServer((request, response) => {
    denied++;
    response.writeHead(200, { 'content-type': 'text/plain' }).end('outside');
  });
  let other;
  const app = createServer((request, response) => {
    const path = request.url;
    const redirect = (status, location) => response.writeHead(status, { location }).end();
    if (path === '/') {
      response.writeHead(200, {
        'content-type': 'text/html; charset=utf-8',
        'set-cookie': ['session=' + tag + '; HttpOnly; SameSite=Strict; Path=/', 'visible=ok; Path=/'],
      }).end('<!doctype html><title>owned</title><link rel="icon" href="data:,"><h1>owned</h1>');
    } else if (path === '/action?fixture=1' && request.method === 'POST') {
      submitted++;
      let data = '';
      request.on('data', bytes => { data += bytes.toString(); });
      request.once('end', () => {
        const cookie = request.headers.cookie ?? '';
        if (data !== 'fixture' || !cookie.includes('session=' + tag) || !cookie.includes('visible=ok')) {
          response.writeHead(403).end();
          return;
        }
        accepted++;
        const bytes = gzipSync('accepted');
        response.writeHead(201, {
          'content-type': 'text/plain', 'content-length': bytes.length, 'content-encoding': 'gzip',
          'set-cookie': 'after=ok; Path=/',
        }).end(bytes);
      });
    } else if (path === '/internal') {
      redirect(302, '/next');
    } else if (path === '/next') {
      response.writeHead(200, { 'content-type': 'text/html' }).end('<h1>inside</h1>');
    } else if (path === '/chain') {
      redirect(302, '/out/307');
    } else if (path === '/relative') {
      redirect(302, other.slice(5) + '/other');
    } else if (/^\/out\/(301|302|303|307|308)$/.test(path)) {
      redirect(Number(path.slice(5)), other + '/other');
    } else {
      response.writeHead(404).end();
    }
  });
  let browser;
  try {
    other = await listen(escaped);
    const origin = await listen(app);
    browser = await playwright[engine].launch({ headless: true });
    console.log('PE-036 ' + engine + ' engine=' + browser.version());
    assert.equal(browser.version(), lock.browsers[engine].version);
    let captured;
    const attempt = test => {
      captured = null;
      const capture = new ArtifactCapture();
      const finish = capture.finish.bind(capture);
      capture.finish = async (session, page, passed) => {
        captured = passed;
        await finish(session, page, passed);
      };
      return executeCase(browser, new URL(origin), { origin }, test, 0, capture);
    };
    let stage = 'initial';
    const good = await attempt(async ({ page }) => {
      assert.equal(await page.locator('h1').innerText(), 'owned');
      stage = 'submit';
      const result = await page.evaluate(async () => {
        const response = await fetch('/action?fixture=1', { method: 'POST', body: 'fixture' });
        return [response.status, await response.text(), document.cookie.includes('after=ok')];
      });
      stage = 'accepted';
      assert.deepEqual(result, [201, 'accepted', true]);
      stage = 'redirect';
      await page.goto(origin + '/internal');
      assert.equal(await page.locator('h1').innerText(), 'inside');
      assert.equal(page.url(), origin + '/next');
    });
    if (!good.passed) console.log('PE-036 failed-at=' + stage + ' submitted=' + submitted + ' accepted=' + accepted);
    assert.equal(good.passed, true);
    assert.equal(captured, true);
    assert.equal(submitted, 1);
    assert.equal(accepted, 1);
    let blocked = 0;
    for (const path of ['/out/301', '/out/302', '/out/303', '/out/307', '/out/308', '/relative', '/chain', '/fetch', '/direct']) {
      const before = denied;
      let rejected = false;
      try {
        await attempt(async ({ page }) => {
          // A suite catching the browser error cannot turn denial into success.
          if (path === '/fetch') {
            await page.evaluate(() => fetch('/out/302').catch(() => undefined));
          } else {
            await page.goto(path === '/direct' ? other : origin + path, { timeout: 3000 }).catch(() => undefined);
          }
        });
      } catch (error) {
        rejected = error.code === 'TARGET_ORIGIN_DENIED';
      }
      if (rejected && captured === false) blocked++;
      console.log('PE-036 case=' + path + ' blocked=' + rejected + ' received=' + (denied - before));
    }
    assert.equal(browser.contexts().length, 0);
    console.log('PE-036 ' + engine + '=' + browser.version() + ' authorized_post=' + accepted +
      ' scope_denials=' + blocked + ' other_port_requests=' + denied);
    assert.equal(denied, 0);
    assert.equal(blocked, 9);
  } finally {
    try {
      await browser?.close();
    } finally {
      await Promise.all([stop(app), stop(escaped)]);
    }
  }
}

async function main() {
  const engine = process.argv[2];
  const names = ['chromium', 'firefox', 'webkit'];
  if (engine) assert(names.includes(engine));
  for (const name of engine ? [engine] : names) await run(name);
}

main().catch(error => {
  // Deliberately exclude URLs, response data and headers from diagnostics.
  console.error('PE-036 failed', error.code === 'ERR_ASSERTION' ? 'assertion' : 'execution');
  process.exitCode = 1;
});
