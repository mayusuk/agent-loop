'use strict';
// git's credential helper in a docker run (TECHNICAL-SPEC §7.3, work plan
// #164 D1): `node credential.js <socket> get|store|erase`. It forwards a get
// and git's attributes to the run's relay socket and prints the answer. The
// worker keeps no credentials from git, so store and erase do nothing.
const net = require('net');
const sock = process.argv[2];
const op = process.argv[3];
let req = '';
process.stdin.setEncoding('utf8');
process.stdin.on('data', (d) => { req += d; });
process.stdin.on('end', () => {
  if (op !== 'get') return;
  const deadline = Date.now() + 30000;
  const attempt = () => {
    const c = net.createConnection(sock);
    let out = '';
    c.setEncoding('utf8');
    c.setTimeout(30000, () => c.destroy(new Error('timed out')));
    c.on('connect', () => c.end(op + '\n' + req));
    c.on('data', (d) => { out += d; });
    c.on('end', () => process.stdout.write(out));
    c.on('error', (e) => {
      if ((e.code === 'ENOENT' || e.code === 'ECONNREFUSED') && Date.now() < deadline) {
        setTimeout(attempt, 100);
        return;
      }
      process.stderr.write('agent-loop credential helper: ' + e.message + '\n');
      process.exitCode = 1;
    });
  };
  attempt();
});
