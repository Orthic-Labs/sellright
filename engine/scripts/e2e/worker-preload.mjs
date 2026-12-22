/** node --import for the TypeScript worker of worker.mjs: every name resolves to one public address, and connections to that
 *  address go to the harness's receiver. The worker's own checks of an address stay in force. */
import dns from 'node:dns';
import net from 'node:net';
import { syncBuiltinESMExports } from 'node:module';
const PUBLIC = '93.184.216.34', [host, port] = process.env.HARNESS_RECEIVERS.split(':');
dns.promises.lookup = async (_name, o) => (o?.all ? [{ address: PUBLIC, family: 4 }] : { address: PUBLIC, family: 4 });
const connect = net.Socket.prototype.connect;
net.Socket.prototype.connect = function (...a) {
  const o = Array.isArray(a[0]) ? a[0][0] : a[0];
  if (o && typeof o === 'object' && !o.path) {
    const h = o.host ?? 'localhost';
    if (!/^(127\.0\.0\.1|localhost|::1)$/.test(h)) { o.host = host; o.port = Number(port); delete o.lookup; }
  }
  return connect.apply(this, a);
};
syncBuiltinESMExports();
