'use strict';
// The run's credential relay in a docker run (TECHNICAL-SPEC §7.3, work plan
// #164 D1): `node relay.js <socket>`, started by the worker with
// `docker exec -i`. It listens on the socket (mode 0600) and passes each
// request to the worker as a JSON line on stdout, {"id":n,"req":"..."}. The
// worker answers on stdin with {"id":n,"resp":"..."}, which goes back to the
// client. It ends when the worker closes stdin.
const fs = require('fs');
const net = require('net');
const readline = require('readline');
const sock = process.argv[2];
const maxRequest = 64 << 10;
const pending = new Map();
let next = 0;

try { fs.unlinkSync(sock); } catch (e) { /* none yet */ }

const srv = net.createServer({ allowHalfOpen: true }, (c) => {
  const id = ++next;
  let req = '';
  c.setEncoding('utf8');
  c.setTimeout(30000, () => c.destroy());
  c.on('data', (d) => {
    req += d;
    if (req.length > maxRequest) c.destroy();
  });
  c.on('end', () => {
    pending.set(id, c);
    process.stdout.write(JSON.stringify({ id, req }) + '\n');
  });
  c.on('error', () => pending.delete(id));
  c.on('close', () => pending.delete(id));
});

readline.createInterface({ input: process.stdin })
  .on('line', (line) => {
    let m;
    try { m = JSON.parse(line); } catch (e) { return; }
    const c = pending.get(m.id);
    if (!c) return;
    pending.delete(m.id);
    c.end(typeof m.resp === 'string' ? m.resp : '');
  })
  .on('close', () => {
    srv.close();
    try { fs.unlinkSync(sock); } catch (e) { /* gone */ }
    process.exit(0);
  });

const mask = process.umask(0o177);
srv.listen(sock, () => process.umask(mask));
