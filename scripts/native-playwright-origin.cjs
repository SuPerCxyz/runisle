// One isolated Native attempt. The caller fixes the only upstream before the
// listener is created. Browser input never selects a host, DNS name or port.
const http = require('node:http');
const { randomBytes } = require('node:crypto');
const { once } = require('node:events');

const methods = new Set(['GET', 'HEAD', 'OPTIONS', 'POST', 'PUT', 'DELETE', 'PATCH']);
const blocked = Symbol('blocked');
const connectionHeaders = new Set(['connection', 'keep-alive', 'proxy-authenticate', 'proxy-authorization',
  'proxy-connection', 'transfer-encoding', 'te', 'trailer', 'upgrade', 'alt-svc']);

function permitted(value, base, origin) {
  if (!value || /[\x00-\x20\x7f\\]|%(?![0-9a-f]{2})/i.test(value)) return false;
  try {
    const url = new URL(value, base);
    if (url.origin !== origin || url.protocol !== 'http:' || url.username || url.password) return false;
    // Never reinterpret a path as a new authority or an HTTP request line.
    const path = decodeURIComponent(url.pathname);
    return !path.startsWith('//') && !/[\x00-\x1f\x7f\\]/.test(path);
  } catch {
    return false;
  }
}

function forwardingHeaders(message) {
  const drop = new Set((message.headers.connection ?? '').toLowerCase().split(',').map(v => v.trim()));
  const result = Object.create(null);
  for (const [key, value] of Object.entries(message.headers)) {
    if (!drop.has(key) && !connectionHeaders.has(key)) result[key] = value;
  }
  return result;
}

async function openOriginGate(target) {
  const { origin, port, host } = target;
  if (origin !== 'http://127.0.0.1:' + port || Number(port) < 1024 || target.href !== origin + '/') {
    throw new Error('INVALID_TARGET_ORIGIN');
  }
  const pending = new Set();
  let denied = false;
  let closed = false;
  let ready = false;
  let challenge;
  const refuse = response => {
    denied = true;
    if (!response.headersSent) response.writeHead(403, { 'content-length': 0, 'connection': 'close' }).end();
    else response.destroy();
  };
  function handle(request, response) {
    if (closed || denied) return refuse(response);
    if (!ready && request.method === 'GET' && request.url === challenge && request.headers.host === server.address().address + ':' + server.address().port) {
      ready = true;
      response.writeHead(200, { 'content-type': 'text/html', 'cache-control': 'no-store',
        'content-security-policy': "default-src 'none'", 'connection': 'close' }).end('<!doctype html><link rel="icon" href="data:,">');
      return;
    }
    if (!ready || !methods.has(request.method) || !request.url.startsWith(origin + '/') ||
        !permitted(request.url, origin, origin) || request.headers.host !== host ||
        request.headersDistinct.host?.length !== 1 || request.headers['proxy-authorization'] !== undefined ||
        request.headers.upgrade !== undefined || request.headers.expect !== undefined) {
      return refuse(response);
    }
    const headers = forwardingHeaders(request);
    headers.host = host;
    const upstream = http.request({
      host: '127.0.0.1', family: 4, port: Number(port), method: request.method, path: request.url.slice(origin.length),
      agent: false, headers, timeout: 12000,
    }, incoming => {
      const locations = incoming.headersDistinct.location ?? [];
      if (closed || denied || incoming.headers.upgrade !== undefined || incoming.headers.refresh !== undefined ||
          locations.length > 1 || locations.some(value => !permitted(value, request.url, origin))) {
        refuse(response);
        incoming.destroy();
        return;
      }
      try {
        response.writeHead(incoming.statusCode, forwardingHeaders(incoming));
        incoming.on('error', () => response.destroy());
        incoming.pipe(response);
      } catch {
        incoming.destroy();
        refuse(response);
      }
    });
    pending.add(upstream);
    upstream.once('close', () => pending.delete(upstream));
    upstream.on('upgrade', (_, socket) => { socket.destroy(); refuse(response); });
    upstream.on('timeout', () => upstream.destroy());
    upstream.on('error', () => {
      if (response.headersSent) response.destroy();
      else response.writeHead(502, { 'content-length': 0, 'connection': 'close' }).end();
    });
    response.once('close', () => upstream.destroy());
    request.on('error', () => upstream.destroy());
    request.pipe(upstream);
  }
  const server = http.createServer({ maxHeaderSize: 16 * 1024, requestTimeout: 15000, headersTimeout: 5000 }, (req, res) => {
    try { handle(req, res); } catch { refuse(res); }
  });
  const rejectTunnel = (_, socket) => { denied = true; socket.destroy(); };
  server.on('connect', rejectTunnel);
  server.on('upgrade', rejectTunnel);
  server.on('checkContinue', (_, res) => refuse(res));
  server.on('checkExpectation', (_, res) => refuse(res));
  server.on('clientError', (error, socket) => {
    if (error.code === 'ECONNRESET' || closed) socket.destroy();
    else rejectTunnel(error, socket);
  });
  server.maxConnections = 64;
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const local = 'http://127.0.0.1:' + server.address().port;
  // Absolute form is sent only when the browser actually uses its configured
  // HTTP proxy. A browser bypassing loopback sends origin form and is refused.
  challenge = local + '/' + randomBytes(16).toString('hex');
  return {
    proxy: { server: local },
    get denied() { return denied; },
    async bind(context) {
      const probe = await context.newPage();
      try {
        const response = await probe.goto(challenge, { timeout: 4000 });
        if (!ready || denied || response?.status() !== 200) throw blocked;
      } catch {
        denied = true;
        throw blocked;
      } finally {
        await probe.close();
      }
      await context.route('**/*', route => {
        const request = route.request();
        const value = request.url();
        if (!denied && !closed && (/^(about:|data:|blob:)/.test(value) ||
            methods.has(request.method()) && permitted(value, origin, origin))) return route.continue();
        denied = true;
        return route.abort('blockedbyclient');
      });
      await context.routeWebSocket('**/*', socket => {
        denied = true;
        return socket.close({ code: 1008 });
      });
    },
    async close() {
      closed = true;
      const done = new Promise(resolve => server.close(resolve));
      server.closeAllConnections();
      for (const request of pending) request.destroy();
      await done;
    },
  };
}

module.exports = { openOriginGate };
