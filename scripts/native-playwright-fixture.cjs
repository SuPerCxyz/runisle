const assert = require('node:assert/strict');
const http = require('node:http');
const { once } = require('node:events');
const { chromium, firefox, webkit } = require('/opt/runisle-browser/node_modules/playwright');
const framework = require('/opt/runisle-browser/node_modules/playwright/package.json').version;

async function verify() {
  const name = process.argv[2];
  const proof = process.argv[3];
  const engines = {
    chromium: { type: chromium, version: '151.0.7922.34' },
    firefox: { type: firefox, version: '153.0' },
    webkit: { type: webkit, version: '26.5' },
  };
  const { type, version } = engines[name];
  assert.match(proof, /^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$/);
  assert.equal(process.getuid(), 1000);
  assert.equal(framework, '1.62.0');
  const browser = await type.launch({ headless: true, timeout: 20000, ...(name === 'chromium' && { chromiumSandbox: true }) });
  const app = http.createServer((request, response) => {
    assert.equal(request.headers.host, '127.0.0.1:' + app.address().port);
    response.writeHead(200, { 'Content-Type': 'text/html; charset=utf-8' });
    response.end(`<!doctype html><title>RunIsle fixture</title>
      <button onclick="document.getElementById('result').textContent='saved'">Save</button>
      <output id="result">pending</output>`);
  });
  try {
    app.listen(0, '127.0.0.1');
    await once(app, 'listening');
    assert.equal(browser.version(), version);
    const page = await browser.newPage({ viewport: { width: 320, height: 240 } });
    await page.goto('http://127.0.0.1:' + app.address().port + '/', { timeout: 8000 });
    assert.equal(await page.locator('#result').textContent(), 'pending');
    await page.getByRole('button', { name: 'Save' }).click({ timeout: 8000 });
    assert.equal(await page.locator('#result').textContent(), 'saved');
    await page.screenshot({ path: '/workspace/proof-' + proof + '.png', timeout: 8000 });
    console.log(JSON.stringify({ engine: name, version, framework, uid: process.getuid(), os: process.platform, arch: process.arch, loopback: true, result: 'passed' }));
  } finally {
    await browser.close();
    app.closeAllConnections();
    app.close();
  }
}

verify().catch(error => { console.error(error.stack); process.exitCode = 1; });
