/** Shared by the gateway oracles: a seeded generator and a scripted provider on loopback that records every request. */
import http from 'node:http';
import type { AddressInfo } from 'node:net';

export type Reply = { status?: number; headers?: Record<string, string>; body?: string; pad?: [string, number]; fault?: 'drop' | 'stall' | 'partial' | 'stallbody' };
export type Recorded = { method: string; url: string; headers: Record<string, string>; body: string };

/** Connection handling, and the headers that only name the client library. */
const UNCOMPARED = new Set(['host', 'connection', 'accept-encoding', 'x-stripe-client-user-agent', 'x-stripe-client-telemetry']);

export function rng(seed: number) {
  const rnd = () => { seed |= 0; seed = seed + 0x6D2B79F5 | 0; let t = Math.imul(seed ^ seed >>> 15, 1 | seed); t = t + Math.imul(t ^ t >>> 7, 61 | t) ^ t; return ((t ^ t >>> 14) >>> 0) / 4294967296; };
  const int = (lo: number, hi: number) => lo + Math.floor(rnd() * (hi - lo + 1));
  return { rnd, int, pick: <T>(xs: readonly T[]): T => xs[int(0, xs.length - 1)]!, chance: (p: number) => rnd() < p };
}

/** Reply bodies are latin1 strings, one character per byte, so a corpus can hold invalid UTF-8. */
export async function provider() {
  let script: Reply[] = []; let seen: Recorded[] = [];
  const server = http.createServer(async (req, res) => {
    const chunks: Buffer[] = []; for await (const c of req) chunks.push(c as Buffer);
    seen.push({ method: req.method!, url: req.url!, headers: Object.fromEntries(Object.entries(req.headers).filter(([k]) => !UNCOMPARED.has(k))) as Record<string, string>, body: Buffer.concat(chunks).toString('latin1') });
    const r = script.shift() ?? { status: 599, body: 'unscripted' };
    const body = Buffer.from((r.body ?? '') + (r.pad ? r.pad[0].repeat(r.pad[1]) : ''), 'latin1');
    if (r.fault === 'drop') return void req.socket.destroy();
    if (r.fault === 'stall') return;
    if (r.fault) {
      res.writeHead(r.status ?? 200, { ...r.headers, 'content-length': String(body.length + 50) });
      res.write(body, () => { if (r.fault === 'partial') setTimeout(() => req.socket.destroy(), 20); });
      return;
    }
    res.writeHead(r.status ?? 200, { 'content-length': String(body.length), ...r.headers }); res.end(body);
  });
  await new Promise<void>((ok) => server.listen(0, '127.0.0.1', ok));
  const port = (server.address() as AddressInfo).port;
  return {
    port, base: `http://127.0.0.1:${port}`,
    async run<T>(replies: Reply[], f: () => Promise<T>) {
      script = [...replies]; seen = [];
      let out: { value?: T; error?: string };
      try { out = { value: await f() }; } catch (e) { out = { error: (e as Error).message }; }
      return { ...out, requests: seen, unused: script.length };
    },
    close: () => { server.closeAllConnections(); server.close(); },
  };
}
export const utf8 = (s: string) => Buffer.from(s, 'utf8').toString('latin1');
