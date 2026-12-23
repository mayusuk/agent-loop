'use strict';
// The egress proxy of a docker run (TECHNICAL-SPEC T9, §7.2, work plan #164
// D5): `node egress.js <config>`. The handler's container has no network;
// its connections reach this proxy, which listens on the proxy container's
// loopback only, through tunnel.js. The proxy, on the default bridge, allows
// CONNECT and plain HTTP only to a host the allowlist names. The config is
// JSON:
// {"port":3128,"allow":["github.com","*.example.com"],"deny":["localhost"],
// "ready":"/tmp/agent-loop/ready"}. A name is resolved here, and a run is
// refused when any of its addresses is loopback, private, link-local,
// unique-local or otherwise not public, so an allowed name can't lead to
// the Docker host or the local network (D13); the proxy then connects to
// the address it checked.
//
// For an image build (TECHNICAL-SPEC §7.2 "The proxy hint") the config also
// has "listen", the address to listen on, and "open": true. Then every name
// is allowed but the denied ones, local addresses are still refused, and each
// host asked for is written once to stdout, which goes to the run's log.
const dns = require('dns');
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
  if (cfg.open) note(host);
  if (host === '' || matches(cfg.deny, host)) return false;
  if (cfg.open) return true;
  return matches(cfg.allow, host);
}

const noted = new Set();
function note(host) {
  if (noted.has(host)) return;
  noted.add(host);
  console.log('agent-loop: the build asked for ' + host.slice(0, 255).replace(/[^\x21-\x7e]/g, '?'));
}

function refuse(host) {
  return 'agent-loop: egress to ' + host + ' is not in the allowlist\n';
}

// local holds the addresses a run may never reach, whatever name leads
// there.
const local = new net.BlockList();
for (const [a, n] of [['0.0.0.0', 8], ['10.0.0.0', 8], ['100.64.0.0', 10], ['127.0.0.0', 8],
  ['169.254.0.0', 16], ['172.16.0.0', 12], ['192.0.0.0', 24], ['192.168.0.0', 16],
  ['198.18.0.0', 15], ['224.0.0.0', 3]]) local.addSubnet(a, n, 'ipv4');
for (const [a, n] of [['::', 127], ['fc00::', 7], ['fe80::', 10], ['ff00::', 8], ['64:ff9b::', 96],
  ['2002::', 16]]) local.addSubnet(a, n, 'ipv6');

function isLocal(addr) {
  const m = /^::ffff:(\d+\.\d+\.\d+\.\d+)$/i.exec(addr);
  if (m) addr = m[1];
  return local.check(addr, net.isIPv6(addr) ? 'ipv6' : 'ipv4');
}

// resolve calls cb with the address to connect to, or with an error and a
// status when the name can't be resolved (502) or leads somewhere local
// (403).
function resolve(host, cb) {
  const done = (addrs) => {
    if (addrs.length === 0) return cb(502);
    if (addrs.some(isLocal)) return cb(403);
    cb(0, addrs[0]);
  };
  if (net.isIP(host)) return done([host]);
  dns.lookup(host, { all: true, verbatim: true }, (err, list) => {
    if (err) return cb(502);
    done(list.map((a) => a.address));
  });
}

function localRefusal(host) {
  return 'agent-loop: egress to ' + host + ' leads to a local address\n';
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
  const host = u.hostname.replace(/^\[|\]$/g, '');
  resolve(host, (status, addr) => {
    if (status) {
      res.writeHead(status, { 'content-type': 'text/plain' });
      res.end(status === 403 ? localRefusal(host) : '');
      return;
    }
    // The upstream's Host is the allowed name, never the client's, so a
    // shared-address host can't front for another site (review R13).
    const up = http.request({
      host: addr, port: u.port || 80, method: req.method,
      path: u.pathname + u.search, headers: { ...req.headers, host: u.host },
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
  sock.pause();
  let up = null;
  let closed = false;
  sock.on('close', () => { closed = true; if (up) up.destroy(); });
  resolve(host, (status, addr) => {
    if (closed) return;
    if (status === 403) {
      sock.end('HTTP/1.1 403 Forbidden\r\ncontent-type: text/plain\r\n\r\n' + localRefusal(host));
      return;
    }
    if (status) {
      sock.end('HTTP/1.1 502 Bad Gateway\r\n\r\n');
      return;
    }
    let open = false;
    up = net.connect(port, addr, () => {
      open = true;
      sock.write('HTTP/1.1 200 Connection Established\r\n\r\n');
      if (head && head.length) up.write(head);
      up.pipe(sock);
      sock.pipe(up);
      sock.resume();
    });
    up.on('error', () => {
      if (open) sock.destroy();
      else sock.end('HTTP/1.1 502 Bad Gateway\r\n\r\n');
    });
  });
});

srv.listen(cfg.port, cfg.listen || '127.0.0.1', () => fs.writeFileSync(cfg.ready, ''));
