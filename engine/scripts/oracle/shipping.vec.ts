/** Differential corpus for shipping calculators, and the enabled-method query run against the sandbox database. */
import { it } from 'vitest';
import { eq, sql } from 'drizzle-orm';
import { closePools, withStore } from '../src/db/client.js';
import * as s from '../src/db/schema.js';
import { ShippingUnavailableError, evaluateShipping, freeShippingThreshold } from '../src/shipping/calculator.js';
import { N, chance, int, pick, run, uuid, writer } from './fuzz-lib.js';

if (!/@127\.0\.0\.1:55432\/\w+_test$/.test(process.env.DATABASE_URL ?? '')) throw new Error('refusing a database outside the sandbox');
const COUNTRIES = ['US', 'us', ' ca ', 'CA', 'GB', 'ß', 'SS', '', 'PR'];
const amount = () => pick<any>([0, 100, 5000, 10000, 20000, int(0, 30000), int(0, 30000), null, -5, 12.5, '5000', 'x', true, '']);
const calculator = (): any => chance(0.04) ? pick<any>([null, 5, 'x', [], false]) : { ...(chance(0.8) ? { flat: pick<any>([0, 0, 0, 500, amount()]) } : {}), ...(chance(0.6) ? { min: amount() } : {}), ...(chance(0.4) ? { max: amount() } : {}),
  ...(chance(0.6) ? { countries: chance(0.05) ? pick<any>([null, '', 'US', {}, 5, [5], [null]]) : Array.from({ length: int(0, 3) }, () => pick(COUNTRIES)) } : {}), ...(chance(0.3) ? { exclude: pick<any>([true, false, 1, 'no', null]) } : {}), ...(chance(0.3) ? { requireCountry: chance(0.7) } : {}), ...(chance(0.4) ? { subtotalBasis: pick(['pre_discount', 'discounted_with_tax', 'other']) } : {}) };
const context = (): any => ({ ...(chance(0.8) ? { country: pick<any>([...COUNTRIES, null]) } : {}), subtotal: pick([0, -1, 100, 5000, 9999, 10000, int(0, 30000)]), ...(chance(0.7) ? { discountedSubtotalWithTax: pick([0, -1, 5000, 10000, int(0, 30000)]) } : {}) });
/** JSON cannot carry NaN or Infinity; Go refuses such a rate. */
const finite = (r: any) => 'out' in r && r.out && 'rate' in r.out && !Number.isFinite(r.out.rate) ? { out: { ...r.out, rate: 'not finite' } } : r;
it('writes the corpus', async () => {
  const w = writer(), n = N(20000);
  for (let i = 0; i < n; i++) {
    const c = calculator(), ctx = context(); w.row('evaluate', { calculator: c, ctx }, finite(run(() => evaluateShipping(c, ctx))));
    const calculators = Array.from({ length: int(0, 4) }, calculator); w.row('threshold', { calculators, ctx }, run(() => freeShippingThreshold(calculators, ctx)));
  }
  for (const reason of ['method_not_found', 'not_eligible', 'method_required', 'not_configured'] as const) w.row('reason', reason, { out: new ShippingUnavailableError(reason).message });
  for (let i = 0; i < 20; i++) {
    const stores = [uuid(), uuid()], seed: string[][] = [];
    for (const [k, id] of stores.entries()) { const q = [`INSERT INTO store (id, slug, name, currency, config) VALUES ('${id}', 'ship-${id.slice(0, 13)}', 'S', 'USD', '{}')`];
      for (let m = 0, count = int(0, 4); m < count; m++) q.push(`INSERT INTO shipping_method (id, store_id, code, name, calculator, enabled) VALUES ('${uuid()}', '${id}', 'm${m}', 'M ${k}', '${JSON.stringify({ flat: int(0, 900), countries: ['US'], note: 'é "q"' })}', ${chance(0.7)})`);
      await withStore(id, async tx => { for (const x of q) await tx.execute(sql.raw(x)); }); seed.push(q); }
    const read = async (id: string) => (await withStore(id, tx => tx.select().from(s.shippingMethod).where(eq(s.shippingMethod.enabled, true)))).map(m => ({ id: m.id, code: m.code, name: m.name, calculator: m.calculator })).sort((a, b) => a.id < b.id ? -1 : 1);
    w.row('methods', { stores, seed }, { out: [await read(stores[0]!), await read(stores[1]!), await read(uuid())] });
  }
  w.end(); await closePools();
}, 600000);
