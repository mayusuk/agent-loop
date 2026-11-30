'use strict';
// The egress proxy of a docker run (TECHNICAL-SPEC T9, §7.2, work plan #164
// D5): `node egress.js <config>`. The handler's network has no route out;
// this proxy, on that network and on the default bridge, allows CONNECT and
// plain HTTP only to a host the allowlist names. The config is JSON:
// {"port":3128,"allow":["github.com","*.example.com"],"deny":["localhost"],
// "ready":"/tmp/agent-loop/ready"}.
const fs = require('fs');
const http = require('http');
const net = require('net');
const cfg = JSON.parse(fs.readFileSync(process.argv[2], 'utf8'));

function matches(list, host) {
  return list.some((p) => {
    p = p.toLowerCase();
    if (p.startsWith('*.')) return host.endsWith(p.slice(1));
    return host === p;
  });
}

function allowed(host) {
  host = String(host || '').toLowerCase().replace(/^\[|\]$/g, '').replace(/\.$/, '');
  if (host === '' || matches(cfg.deny, host)) return false;
  return matches(cfg.allow, host);
}

function refuse(host) {
  return 'agent-loop: egress to ' + host + ' is not in the allowlist\n';
}

const srv = http.createServer((req, res) => {
  let u;
  try { u = new URL(req.url); } catch (e) {
    res.writeHead(400);
    res.end();
    return;
  }
  if (u.protocol !== 'http:' || !allowed(u.hostname)) {
    res.writeHead(403, { 'content-type': 'text/plain' });
    res.end(refuse(u.hostname));
    return;
  }
  const up = http.request({
    host: u.hostname, port: u.port || 80, method: req.method,
    path: u.pathname + u.search, headers: req.headers,
  }, (r) => {
    res.writeHead(r.statusCode, r.headers);
    r.pipe(res);
  });
  up.on('error', () => {
    if (!res.headersSent) res.writeHead(502);
    res.end();
  });
  req.pipe(up);
});

srv.on('connect', (req, sock, head) => {
  const m = /^(\[[^\]]+\]|[^:]+)(?::(\d+))?$/.exec(req.url || '');
  const host = m ? m[1].replace(/^\[|\]$/g, '') : '';
  const port = m && m[2] ? Number(m[2]) : 443;
  sock.on('error', () => {});
  if (!m || !allowed(host)) {
    sock.end('HTTP/1.1 403 Forbidden\r\ncontent-type: text/plain\r\n\r\n' + refuse(host));
    return;
  }
  let open = false;
  const up = net.connect(port, host, () => {
    open = true;
    sock.write('HTTP/1.1 200 Connection Established\r\n\r\n');
    if (head && head.length) up.write(head);
    up.pipe(sock);
    sock.pipe(up);
  });
  up.on('error', () => {
    if (open) sock.destroy();
    else sock.end('HTTP/1.1 502 Bad Gateway\r\n\r\n');
  });
  sock.on('close', () => up.destroy());
});

srv.listen(cfg.port, () => fs.writeFileSync(cfg.ready, ''));
