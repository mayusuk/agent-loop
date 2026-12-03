'use strict';
// The handler's only way to the egress proxy in a docker run (TECHNICAL-SPEC
// T9, work plan #164 D5). The handler's container has no network but
// loopback, so the worker runs this script twice, each with `docker exec -i`,
// and joins the two processes' stdin and stdout:
//
//   node tunnel.js listen <port> <ready>  in the handler's container: listens
//       on 127.0.0.1:<port>, writes <ready> once it listens, and passes each
//       connection on as frames.
//   node tunnel.js dial <port>             in the proxy's container: opens a
//       connection to 127.0.0.1:<port>, the egress proxy, for each connection
//       the other side opens.
//
// A frame is a 1-byte type (1 open, 2 data, 3 end, 4 close), a 4-byte
// connection ID, a 4-byte length and at most 64 KiB of data. Frames name no
// destination: the dial side only ever connects to its own port, so whatever
// a handler writes reaches the egress proxy and nothing else. A bad frame
// ends the tunnel; so does the end of stdin, which comes when the worker
// stops the run or the other side's container stops.
const fs = require('fs');
const net = require('net');

const [mode, portArg, ready] = process.argv.slice(2);
const port = Number(portArg);
const OPEN = 1;
const DATA = 2;
const END = 3;
const CLOSE = 4;
const maxPayload = 64 << 10;
const flushMs = Number(process.env.AGENT_LOOP_TUNNEL_FLUSH_MS) || 30000;

if ((mode !== 'listen' && mode !== 'dial') || !(port > 0 && port < 65536) || (mode === 'listen' && !ready)) {
  process.stderr.write('usage: tunnel.js listen <port> <ready> | dial <port>\n');
  process.exit(2);
}

function fail(why) {
  process.stderr.write('agent-loop tunnel: ' + why + '\n');
  process.exit(1);
}

// Writes go through the thread pool, so a full stdout never stops this side
// from reading its stdin.
const out = fs.createWriteStream(null, { fd: 1 });
out.on('error', () => process.exit(0));
const socks = new Map();
let full = false; // stdout is full: the sockets wait

function send(type, id, data) {
  const h = Buffer.alloc(9);
  h[0] = type;
  h.writeUInt32BE(id, 1);
  h.writeUInt32BE(data ? data.length : 0, 5);
  if (out.write(data ? Buffer.concat([h, data]) : h) || full) return;
  full = true;
  for (const s of socks.values()) s.pause();
  out.once('drain', () => {
    full = false;
    for (const s of socks.values()) s.resume();
  });
}

let blocked = 0; // sockets that haven't taken their data yet: stdin waits
function unblock(s) {
  if (!s.blocked) return;
  s.blocked = false;
  if (--blocked === 0) process.stdin.resume();
}

function attach(id, s) {
  socks.set(id, s);
  if (full) s.pause();
  s.on('data', (d) => {
    if (s.closing) return;
    for (let i = 0; i < d.length; i += maxPayload) send(DATA, id, d.subarray(i, i + maxPayload));
  });
  s.on('end', () => { if (socks.has(id)) send(END, id); });
  s.on('close', () => {
    unblock(s);
    if (socks.delete(id)) send(CLOSE, id);
  });
  s.on('error', () => {});
}

function handle(type, id, data) {
  const s = socks.get(id);
  switch (type) {
    case OPEN:
      if (mode !== 'dial') fail('an open frame from the proxy side');
      if (!s) attach(id, net.connect({ port, host: '127.0.0.1', allowHalfOpen: true }));
      return;
    case DATA:
      if (s && !s.write(data) && !s.blocked) {
        s.blocked = true;
        blocked++;
        process.stdin.pause();
        s.once('drain', () => unblock(s));
      }
      return;
    case END:
      if (s) s.end();
      return;
    case CLOSE:
      // The peer is gone, but data it sent before closing may still be
      // queued on this socket: let it flush, then close. Nothing more is
      // read from the socket (it is paused, so its peer feels backpressure,
      // and send() never queues its data), and a peer that never reads
      // can't hold the socket past flushMs.
      if (s && socks.delete(id)) {
        s.closing = true;
        s.pause();
        const t = setTimeout(() => s.destroy(), flushMs);
        t.unref();
        s.once('close', () => clearTimeout(t));
        s.destroySoon();
      }
      return;
    default:
      fail('a frame of unknown type ' + type);
  }
}

let buf = Buffer.alloc(0);
process.stdin.on('data', (d) => {
  buf = buf.length ? Buffer.concat([buf, d]) : d;
  while (buf.length >= 9) {
    const len = buf.readUInt32BE(5);
    if (len > maxPayload) fail('a frame of ' + len + ' bytes');
    if (buf.length < 9 + len) break;
    const type = buf[0];
    const id = buf.readUInt32BE(1);
    const data = buf.subarray(9, 9 + len);
    buf = buf.subarray(9 + len);
    handle(type, id, data);
  }
});
process.stdin.on('end', () => process.exit(0));
process.stdin.on('error', () => process.exit(0));

if (mode === 'listen') {
  let next = 0;
  const srv = net.createServer({ allowHalfOpen: true }, (s) => {
    next = (next % 0xffffffff) + 1;
    send(OPEN, next);
    attach(next, s);
  });
  srv.on('error', (e) => fail(e.message));
  srv.listen(port, '127.0.0.1', () => fs.writeFileSync(ready, ''));
}
