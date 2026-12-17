"""Isolated LAN acceptance. Pass HTTPS URL and CA path, fixture JSON via stdin.

The fixture contains member_token, revoked_token and project_id. No response
body or credential is printed. This performs only read and denial checks.
"""
import http.client
import ipaddress
import json
import ssl
import sys
import urllib.parse

LEGACY = '2025-11-25'
MODERN = '2026-07-28'
CLIENT = {'name': 'runisle-lan-check', 'version': '1'}
LIMIT = 8 << 20
stage = 'input'


def check(ok):
    if not ok:
        raise ValueError()


def first_message(response):
    if response.headers.get_content_type() == 'application/json':
        return json.loads(response.read(LIMIT))
    check(response.headers.get_content_type() == 'text/event-stream')
    remaining = LIMIT
    while remaining:
        line = response.readline(remaining)
        check(line)
        remaining -= len(line)
        if line.startswith(b'data:') and line[5:].strip():
            return json.loads(line[5:])
    raise ValueError()


def main():
    global stage
    raw, ca = sys.argv[1:]
    endpoint = urllib.parse.urlsplit(raw)
    addr = ipaddress.IPv4Address(endpoint.hostname)
    check(addr.is_loopback or any(addr in ipaddress.IPv4Network(cidr) for cidr in
                                  ('10.0.0.0/8', '172.16.0.0/12', '192.168.0.0/16')))
    if ca == '--debug-http':
        # Only the isolated test proxy. Never pass credentials to the live debug port.
        check(raw == 'http://192.168.100.170:18975/mcp')
        ctx = None
    else:
        check(endpoint.port and raw == f'https://{addr}:{endpoint.port}/mcp')
        ctx = ssl.create_default_context(cafile=ca)
    data = json.loads(sys.stdin.buffer.read(8192))
    member, revoked, project = (data[key] for key in ('member_token', 'revoked_token', 'project_id'))
    check(member and revoked and member != revoked and project)
    sequence = 0

    def rpc(method='ping', params=None, version=LEGACY, key=member, extra=(), path='/mcp', expect=200):
        nonlocal sequence
        global stage
        sequence += 1
        stage = f'{sequence} {method} {version}'
        params = dict(params or {})
        headers = [('Content-Type', 'application/json'), ('Accept', 'application/json, text/event-stream')]
        if key:
            headers.append(('Authorization', 'Bearer ' + key))
        if method != 'initialize':
            headers.append(('MCP-Protocol-Version', version))
        if version == MODERN:
            headers.append(('Mcp-Method', method))
            if method == 'tools/call':
                headers.append(('Mcp-Name', params['name']))
            params['_meta'] = {
                'io.modelcontextprotocol/protocolVersion': version,
                'io.modelcontextprotocol/clientInfo': CLIENT,
                'io.modelcontextprotocol/clientCapabilities': {},
            }
        notification = method.startswith('notifications/')
        msg = dict(method=method, params=params, jsonrpc='2.0')
        if not notification:
            msg['id'] = sequence
        body = json.dumps(msg).encode()
        conn = (http.client.HTTPSConnection(str(addr), endpoint.port, context=ctx, timeout=42)
                if ctx else http.client.HTTPConnection(str(addr), endpoint.port, timeout=42))
        try:
            conn.putrequest('POST', path, skip_accept_encoding=True)
            for k, value in headers + list(extra):
                conn.putheader(k, value)
            conn.putheader('Content-Length', str(len(body)))
            conn.endheaders(body)
            response = conn.getresponse()
            stage += f' HTTP {response.status}'
            check(response.status == expect and not response.getheader('Set-Cookie')
                  and not response.getheader('Location'))
            if expect != 200:
                return
            obj = first_message(response)
            check(obj['jsonrpc'] == '2.0')
            if method == 'subscriptions/listen':
                check(obj['method'] == 'notifications/subscriptions/acknowledged')
                check(obj['params']['notifications'] == params['notifications'])
                return
            check(obj['id'] == sequence and 'result' in obj)
            return obj['result']
        finally:
            conn.close()

    for key in ('', 'invalid', revoked):
        rpc(key=key, expect=401)
    for pair in (('Cookie', 'demo=1'), ('Origin', raw[:-4]), ('Sec-Fetch-Site', 'same-origin'),
                 ('Authorization', 'Bearer invalid')):
        rpc(extra=[pair], expect=403)
    for path in ('/mcp/', '/mcp?test=1', '/m%63p'):
        rpc(path=path, expect=403)
    print(('TLS' if ctx else 'Isolated HTTP') + ' and negative checks passed', flush=True)
    init = rpc('initialize', dict(protocolVersion=LEGACY, capabilities={}, clientInfo=CLIENT))
    check(init['protocolVersion'] == LEGACY)
    rpc('notifications/initialized', expect=202)
    for version in (LEGACY, MODERN):
        if version == MODERN:
            check(version in rpc('server/discover', version=version)['supportedVersions'])
        cursor, names = None, set()
        for _ in range(16):
            page = rpc('tools/list', {'cursor': cursor} if cursor else {}, version)
            names.update(tool['name'] for tool in page['tools'])
            cursor = page.get('nextCursor')
            if not cursor:
                break
        check(not cursor and 'project_get' in names and 'project_outbound_set' not in names)
        obj = rpc('tools/call', dict(name='project_get', arguments={'project_id': project}), version)
        result = obj['structuredContent']
        check(result['status'] == 'ok' and result['data']['project_id'] == project)
        # No target or write arguments, even if the wrong role is supplied.
        denial = rpc('tools/call', dict(name='project_outbound_set', arguments={}), version)
        check(denial['isError'] and denial['structuredContent']['error']['code'] == 'FORBIDDEN')
        print(version, 'discovery, list, authorized read and member denial passed', flush=True)
    rpc('subscriptions/listen', {'notifications': {'resourceSubscriptions': [
        'microvm://projects/' + project]}}, MODERN)
    print('SSE subscription acknowledged and closed')


if __name__ == '__main__':
    try:
        main()
    except Exception as exc:
        sys.exit('LAN check failed at ' + stage + ' (' + type(exc).__name__ + ')')
