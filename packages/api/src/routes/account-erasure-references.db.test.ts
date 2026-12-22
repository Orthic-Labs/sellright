/**
 * #505: erasure against every table that points at a customer. The foreign keys come from the live schema, so a table added
 * later without an erasure rule fails here instead of answering 500 to the first customer who has a row in it.
 */
import { requireDisposablePostgresUrl as assertTestDatabase } from '../db/test-database-url.js';
import { afterAll, beforeEach, describe, expect, it } from 'vitest';
import { OpenAPIHono } from '@hono/zod-openapi';
import { pool, withStore } from '../db/client.js';
import { env } from '../env.js';
import { createSession } from '../auth/session.js';
import { account } from './account.js';

const DB = process.env.DATABASE_URL ?? env.DATABASE_URL;
assertTestDatabase(DB, 'account-erasure-references.db.test.ts');

const id = (n: number) => `eeeeeeee-eeee-4eee-8eee-${String(n).padStart(12, '0')}`;
const STORE = id(1), OTHER_STORE = id(2), CUSTOMER = id(3), NEIGHBOUR = id(4), ORDER = id(5), LICENSE = id(6), PRODUCT = id(7), VARIANT = id(8), PROMOTION = id(9);
const MAIL = 'erase-me@acct.test';
const app = new OpenAPIHono();
app.route('/', account);

type Rule = 'delete' | 'detach';
/** What erasure does with each table that references the customer, and one row to prove it with. */
const RULES: Record<string, { rule: Rule; insert: string }> = {
  address: { rule: 'delete', insert: `(store_id, customer_id, line1, city, country) VALUES ('${STORE}', '${CUSTOMER}', '1 St', 'X', 'US')` },
  cart: { rule: 'detach', insert: `(store_id, customer_id, token, email) VALUES ('${STORE}', '${CUSTOMER}', 'c1', ' Erase-Me@acct.test ')` },
  customer_address_draft: { rule: 'delete', insert: `(id, store_id, customer_id, source_key, source_id, source_customer_id, source_digest) VALUES ('${id(20)}', '${STORE}', '${CUSTOMER}', 'k', '1', '2', 'd')` },
  customer_passkey_challenge: { rule: 'delete', insert: `(challenge_hash, store_id, kind, rp_id, customer_id, session_hash, nonce_hash, epoch, expires_at) VALUES ('h', '${STORE}', 'manage', 'x', '${CUSTOMER}', 's', 'n', 0, now() + interval '1 minute')` },
  customer_passkey_credential: { rule: 'delete', insert: `(store_id, customer_id, rp_id, credential_id, public_key, device_type, backed_up, label, epoch) VALUES ('${STORE}', '${CUSTOMER}', 'x', 'c', '\\x00', 'singleDevice', false, 'k', 0)` },
  customer_token: { rule: 'delete', insert: `(store_id, customer_id, kind, token_hash, expires_at) VALUES ('${STORE}', '${CUSTOMER}', 'password_reset', 't', now() + interval '1 day')` },
  gift_card: { rule: 'detach', insert: `(store_id, customer_id, code, initial_balance, balance) VALUES ('${STORE}', '${CUSTOMER}', 'G', 5, 5)` },
  legacy_session_grant: { rule: 'delete', insert: `(id, store_id, source_key, source_session_id, source_user_id, source_customer_id, source_email, token_hash, authenticated, customer_id, expires_at) VALUES ('${id(21)}', '${STORE}', 'k', '1', '2', '3', '${MAIL}', 'lt', true, '${CUSTOMER}', now() + interval '1 day')` },
  license: { rule: 'detach', insert: `(id, store_id, customer_id, app_key, license_key) VALUES ('${LICENSE}', '${STORE}', '${CUSTOMER}', 'app', 'K-1')` },
  loyalty_ledger: { rule: 'delete', insert: `(store_id, customer_id, kind, points) VALUES ('${STORE}', '${CUSTOMER}', 'earn', 5)` },
  order: { rule: 'detach', insert: `(id, store_id, customer_id, code, state, grand_total) VALUES ('${ORDER}', '${STORE}', '${CUSTOMER}', 'O-1', 'Paid', 100)` },
  payment_method: { rule: 'delete', insert: `(store_id, customer_id, gateway) VALUES ('${STORE}', '${CUSTOMER}', 'stripe')` },
  product_review: { rule: 'delete', insert: `(store_id, product_id, customer_id, author_name, author_email, rating, body) VALUES ('${STORE}', '${PRODUCT}', '${CUSTOMER}', 'A', '${MAIL}', 5, 'b')` },
  promotion_usage: { rule: 'detach', insert: `(store_id, promotion_id, customer_id, order_id) VALUES ('${STORE}', '${PROMOTION}', '${CUSTOMER}', '${ORDER}')` },
  session: { rule: 'delete', insert: `(store_id, customer_id, token_hash, expires_at) VALUES ('${STORE}', '${CUSTOMER}', 'other-device', now() + interval '1 day')` },
  sheerid_verification: { rule: 'delete', insert: `(store_id, customer_id, program_id, status, category) VALUES ('${STORE}', '${CUSTOMER}', 'p', 'success', 'student')` },
  storekit_purchase: { rule: 'detach', insert: `(store_id, customer_id, license_id, app_key, environment, bundle_id, product_id, original_transaction_id) VALUES ('${STORE}', '${CUSTOMER}', '${LICENSE}', 'app', 'Production', 'b', 'p', '1')` },
  subscription: { rule: 'detach', insert: `(store_id, customer_id, stripe_subscription_id, status) VALUES ('${STORE}', '${CUSTOMER}', 'sub_1', 'canceled')` },
};
// Rows other rows point at go first.
const ORDERED = [...Object.keys(RULES)].sort((a, b) => Number(b === 'order' || b === 'license') - Number(a === 'order' || a === 'license'));

let token = '';
const count = async (sql: string) => Number((await pool.query<{ n: string }>(sql)).rows[0]!.n);

async function wipe() {
  await pool.query('TRUNCATE store CASCADE');
  await pool.query('DELETE FROM "session"');
}

beforeEach(async () => {
  await wipe();
  await pool.query(`INSERT INTO store (id, slug, name, currency) VALUES ('${STORE}', 'erase-refs', 'S', 'USD'), ('${OTHER_STORE}', 'erase-refs-2', 'S', 'USD')`);
  await pool.query(`INSERT INTO customer (id, store_id, email, email_verified) VALUES ('${CUSTOMER}', '${STORE}', '${MAIL}', true), ('${NEIGHBOUR}', '${OTHER_STORE}', '${MAIL}', true)`);
  await pool.query(`INSERT INTO product (id, store_id, slug, name) VALUES ('${PRODUCT}', '${STORE}', 'p', 'P')`);
  await pool.query(`INSERT INTO product_variant (id, store_id, product_id, sku, name, price) VALUES ('${VARIANT}', '${STORE}', '${PRODUCT}', 'V', 'V', 1)`);
  await pool.query(`INSERT INTO promotion (id, store_id, code, type, value, stack_order) VALUES ('${PROMOTION}', '${STORE}', 'C', 'percentage', 1, 0)`);
  token = await withStore(STORE, (tx) => createSession(tx, STORE, CUSTOMER));
});
afterAll(wipe);

const erase = () => app.request('/v1/shop/account', { method: 'DELETE', headers: { authorization: `Bearer ${token}`, 'x-store-slug': 'erase-refs' } });

describe('account erasure and what references the customer', () => {
  it('has a rule for every foreign key to customer in the live schema', async () => {
    const { rows } = await pool.query<{ t: string; c: string; nullable: boolean }>(`SELECT r.relname AS t, a.attname AS c, NOT a.attnotnull AS nullable
      FROM pg_constraint k JOIN pg_class r ON r.oid = k.conrelid JOIN pg_attribute a ON a.attrelid = k.conrelid AND a.attnum = ANY(k.conkey)
      WHERE k.contype = 'f' AND k.confrelid = 'customer'::regclass AND a.attname <> 'store_id' ORDER BY 1`);
    expect(rows.map((r) => r.t), 'a new table references customer: add it to DELETE /v1/shop/account and to RULES').toEqual(Object.keys(RULES).sort());
    for (const r of rows) {
      expect(r.c).toBe('customer_id');
      if (RULES[r.t]!.rule === 'detach') expect(r.nullable, r.t).toBe(true);
    }
  });

  it('succeeds with a row in every one of them, and does what the rule says', async () => {
    for (const t of ORDERED) await pool.query(`INSERT INTO "${t}" ${RULES[t]!.insert}`);
    const before: Record<string, number> = {};
    for (const t of ORDERED) before[t] = await count(`SELECT count(*) AS n FROM "${t}" WHERE store_id = '${STORE}'`);

    const res = await erase();
    expect([res.status, await res.json()]).toEqual([200, { deleted: true }]);

    expect(await count(`SELECT count(*) AS n FROM customer WHERE id = '${CUSTOMER}'`)).toBe(0);
    for (const t of ORDERED) {
      expect(await count(`SELECT count(*) AS n FROM "${t}" WHERE customer_id = '${CUSTOMER}'`), t).toBe(0);
      expect(await count(`SELECT count(*) AS n FROM "${t}" WHERE store_id = '${STORE}'`), t).toBe(RULES[t]!.rule === 'delete' ? 0 : before[t]);
    }
    const { rows } = await pool.query(`SELECT p.license_id, p.status, l.license_key, l.customer_id FROM storekit_purchase p JOIN license l ON l.id = p.license_id`);
    expect(rows).toEqual([{ license_id: LICENSE, status: 'active', license_key: 'K-1', customer_id: null }]);
  });

  it('leaves the address in no table of the store that holds it as text, and touches no other store', async () => {
    for (const store of [STORE, OTHER_STORE]) {
      await pool.query(`INSERT INTO contact_submission (store_id, name, email, subject, message, remote_ip) VALUES ('${store}', 'A', '${MAIL}', 's', 'm', '1.2.3.4'), ('${store}', 'B', 'other@acct.test', 's', 'm', null)`);
      await pool.query(`INSERT INTO cart (store_id, token, email) VALUES ('${store}', 'guest-${store}', '${MAIL}')`);
      await pool.query(`INSERT INTO email_outbox (store_id, kind, recipient, payload) VALUES ('${store}', 'contact_team', 'team@acct.test', '{"to":"team@acct.test","replyTo":"${MAIL}","html":"${MAIL}"}'), ('${store}', 'x', '${MAIL}', '{"to":"${MAIL}"}')`);
      await pool.query(`INSERT INTO audit_log (store_id, actor, entity, entity_id, action, data) VALUES ('${store}', '${MAIL}', 'return', 'r', 'create', '{"lines":1}'), ('${store}', 'x', 'customer', '${CUSTOMER}', 'email_changed', '{"email":"${MAIL}","previousEmail":"old@acct.test"}')`);
      await pool.query(`INSERT INTO subscriber (store_id, email, kind) VALUES ('${store}', '${MAIL}', 'newsletter')`);
    }
    await pool.query(`INSERT INTO restock_request (store_id, variant_id, email, product_name, variant_name, product_slug) VALUES ('${STORE}', '${VARIANT}', '${MAIL}', 'P', 'V', 'p'), ('${STORE}', '${VARIANT}', 'other@acct.test', 'P', 'V', 'p')`);
    await pool.query(`INSERT INTO "order" ${RULES.order!.insert}`);
    await pool.query(`INSERT INTO imported_order_modification (id, store_id, order_id, source_key, source_id, source_digest, source_record, scope_disposition, price_change, note, shipping_address_change)
      VALUES ('${id(30)}', '${STORE}', '${ORDER}', 'k', '1', 'd', '{"shippingAddressChange":{"line1":"1 St"}}', 'selected_channel', 0, 'n', '{"line1":"1 St"}')`);
    expect((await erase()).status).toBe(200);

    const { rows: tables } = await pool.query<{ t: string }>(`SELECT table_name AS t FROM information_schema.columns JOIN information_schema.tables USING (table_schema, table_name)
      WHERE table_schema = 'public' AND column_name = 'store_id' AND table_type = 'BASE TABLE' ORDER BY 1`);
    const holding = async (store: string) => {
      const out: string[] = [];
      for (const { t } of tables) if (await count(`SELECT count(*) AS n FROM "${t}" x WHERE store_id = '${store}' AND lower(x::text) LIKE '%${MAIL}%'`)) out.push(t);
      return out;
    };
    expect(await holding(STORE)).toEqual([]);
    expect(await holding(OTHER_STORE)).toEqual(['audit_log', 'cart', 'contact_submission', 'customer', 'email_outbox', 'subscriber']);
    expect(await count(`SELECT count(*) AS n FROM audit_log WHERE store_id = '${STORE}' AND actor = 'customer:${CUSTOMER}'`)).toBe(1);
    expect(await count(`SELECT count(*) AS n FROM restock_request`)).toBe(1);
    expect(await count(`SELECT count(*) AS n FROM contact_submission WHERE store_id = '${STORE}'`)).toBe(1);
    expect(await count(`SELECT count(*) AS n FROM imported_order_modification WHERE shipping_address_change IS NOT NULL OR source_record <> '{}'`)).toBe(0);
  });
});
