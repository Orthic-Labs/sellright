/**
 * #516: an order reaches the warehouse once, whatever happens to the process that sends it. The warehouse is a server on
 * the loopback address that remembers what it was sent. A crash is a pass that never gets past one of its calls: it hangs
 * there, is abandoned and writes nothing more, which is all the database sees of a killed process.
 */
import { createServer, type Server } from 'node:http';
import type { AddressInfo } from 'node:net';
import { requireDisposablePostgresUrl as assertTestDatabase } from '../../db/test-database-url.js';
import { afterAll, beforeAll, beforeEach, describe, expect, it } from 'vitest';
import { sql } from 'drizzle-orm';
import { pool, withStore } from '../../db/client.js';
import { env } from '../../env.js';
import { veracoreOrdersPass } from './sync.js';
import type { VeracoreConfig, VeracoreFetch } from './client.js';

assertTestDatabase(process.env.DATABASE_URL ?? env.DATABASE_URL, 'send-once.db.test.ts');

const STORE = 'f0516000-0000-4000-8000-000000000001', ORDER = 'f0516000-0000-4000-8000-000000000002', CODE = 'DD516';
const cfg: VeracoreConfig = {
  baseUrl: 'https://warehouse.test', username: 'u', password: 'p', systemId: null, storeSlug: 'send-once', ordersSince: new Date('2026-01-01T00:00:00Z'),
  ordersApply: true, trackingApply: false, stockApply: false, sendPrices: false, freightCodes: {},
};
const NOON = new Date('2026-05-01T12:00:00Z'), LATER = new Date('2026-05-01T12:05:00Z');

let server: Server;
let origin = '';
const arrived: string[] = [];
let listed = true; // whether the warehouse already finds an order it was sent
beforeAll(async () => {
  server = createServer((req, res) => {
    let body = '';
    req.on('data', (d) => { body += d; }).on('end', () => {
      if (String(req.headers.soapaction).includes('AddOrder')) {
        arrived.push(/<ID>([^<]*)<\/ID>/.exec(body)![1]!);
        res.end('<AddOrderResponse><OrderID>V1</OrderID></AddOrderResponse>');
      } else if (listed && arrived.includes(/<orderId>([^<]*)<\/orderId>/.exec(body)![1]!)) res.end('<OrdHead><ID>V1</ID></OrdHead>');
      else { res.statusCode = 500; res.end('<faultstring>Invalid Order ID</faultstring>'); }
    });
  });
  await new Promise<void>((resolve) => { server.listen(0, '127.0.0.1', resolve); });
  origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
});
afterAll(async () => { server.close(); await pool.query('TRUNCATE store CASCADE'); });

const online: VeracoreFetch = (url, init) => fetch(url.replace('https://warehouse.test', origin), init);
const isSend = (init: RequestInit) => String((init.headers as Record<string, string>).SOAPAction).includes('AddOrder');
const pass = (now: Date, fetchImpl: VeracoreFetch = online) => veracoreOrdersPass({ config: cfg, now, fetchImpl });
const metadata = async () => (await pool.query('SELECT metadata FROM "order" WHERE id = $1', [ORDER])).rows[0].metadata as { veracore?: { status: string; tries: number; nextAt?: string } } | null;

beforeEach(async () => {
  arrived.length = 0;
  listed = true;
  await pool.query('TRUNCATE store CASCADE');
  await withStore(STORE, async (tx) => {
    await tx.execute(sql`INSERT INTO store (id, slug, name) VALUES (${STORE}, 'send-once', 'S')`);
    await tx.execute(sql`INSERT INTO "order" (id, store_id, code, state, grand_total, placed_at, shipping_address) VALUES (${ORDER}, ${STORE}, ${CODE}, 'Paid', 100, '2026-05-01T00:00:00Z', '{"fullName":"A B","line1":"1","city":"C","country":"US"}')`);
    await tx.execute(sql`INSERT INTO order_line (store_id, order_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total) VALUES (${STORE}, ${ORDER}, 'S', 'S', 1, 100, 100, 100)`);
    await tx.execute(sql`INSERT INTO payment_attempt (store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, status) VALUES (${STORE}, ${ORDER}, 'charge', 'nmi', 'a', 'live', 100, 'USD', 'k', 'f', 'settled')`);
  });
});

describe('sending an order once', () => {
  // Each gets `die`, which reports that the process is gone and never comes back.
  type Die = <T>() => Promise<T>;
  const crashes: Array<[string, (die: Die) => VeracoreFetch]> = [
    ['before the warehouse is asked', (die) => () => die()],
    ['between the question and the send', (die) => (url, init) => (isSend(init) ? die() : online(url, init))],
    ['while the warehouse answers the send', (die) => async (url, init) => { const res = await online(url, init); return isSend(init) ? die() : res; }],
    ['after the answer, before it is written down', (die) => async (url, init) => {
      const res = await online(url, init);
      return isSend(init) ? { ok: res.ok, status: res.status, text: () => die<string>() } as Response : res;
    }],
  ];
  for (const [when, fetchOf] of crashes) {
    it(`survives a crash ${when}`, async () => {
      let gone!: () => void;
      const hung = new Promise<void>((resolve) => { gone = resolve; });
      void pass(NOON, fetchOf(<T>() => { gone(); return new Promise<T>(() => {}); }));
      await hung;
      expect((await metadata())?.veracore).toMatchObject({ status: 'unknown', tries: 1, nextAt: LATER.toISOString() });
      const before = arrived.length;
      listed = false; // the next process starts at once, and the warehouse does not find the order yet
      await pass(NOON);
      expect(arrived).toHaveLength(before);
      listed = true;
      await pass(LATER);
      expect(arrived).toEqual([CODE]);
      expect((await metadata())?.veracore).toMatchObject({ status: 'sent', tries: 2 });
      await pass(new Date('2026-05-02T12:00:00Z'));
      expect(arrived).toEqual([CODE]);
    });
  }

  it('marks the order before the warehouse hears of it', async () => {
    const seen: unknown[] = [];
    await pass(NOON, async (url, init) => { seen.push((await metadata())?.veracore?.status); return online(url, init); });
    expect(seen).toEqual(['unknown', 'unknown']);
    expect((await metadata())?.veracore?.status).toBe('sent');
  });

  it('is sent once by four passes at the same time', async () => {
    await Promise.all(Array.from({ length: 4 }, () => pass(NOON)));
    expect(arrived).toEqual([CODE]);
  });

  for (const [what, change] of [
    ['put on hold', `metadata = '{"warehouseHold": true}'`], ['cancelled', `state = 'Cancelled'`], ['mapped to a warehouse order', `metadata = '{"warehouseOrderId": "W1"}'`],
  ] as const) {
    it(`leaves an order alone that was ${what} after the pass selected it`, async () => {
      // A second order, sent first, gives the change its moment between the selection and the send.
      await pool.query(`INSERT INTO "order" (id, store_id, code, state, grand_total, placed_at, shipping_address) SELECT 'f0516000-0000-4000-8000-000000000003', store_id, 'FIRST', state, 100, placed_at - interval '1 hour', shipping_address FROM "order"`);
      await pool.query(`INSERT INTO order_line (store_id, order_id, variant_sku, variant_name, quantity, unit_price, line_subtotal, line_total) SELECT store_id, 'f0516000-0000-4000-8000-000000000003', 'S', 'S', 1, 100, 100, 100 FROM order_line`);
      await pool.query(`INSERT INTO payment_attempt (store_id, order_id, operation, method, account_id, mode, amount, currency, idempotency_key, fingerprint, status) SELECT store_id, 'f0516000-0000-4000-8000-000000000003', operation, method, account_id, mode, amount, currency, 'k2', fingerprint, status FROM payment_attempt`);
      await pass(NOON, async (url, init) => { if (isSend(init)) await pool.query(`UPDATE "order" SET ${change} WHERE id = $1`, [ORDER]); return online(url, init); });
      expect(arrived).toEqual(['FIRST']);
      expect((await metadata())?.veracore).toBeUndefined();
    });
  }
});
