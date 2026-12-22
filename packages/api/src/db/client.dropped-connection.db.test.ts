/** #512: the server ending a connection that is in use must fail that work only, never the process. */
import { afterAll, expect, it } from 'vitest';
import pg from 'pg';
import { sql } from 'drizzle-orm';
import { closePools, pool, withStore } from './client.js';
import { env } from '../env.js';
import { requireDisposablePostgresUrl } from './test-database-url.js';

const url = process.env.DATABASE_URL ?? env.DATABASE_URL;
requireDisposablePostgresUrl(url, 'client.dropped-connection.db.test.ts');
const killer = new pg.Pool({ connectionString: url, max: 1 });
afterAll(async () => { await killer.end(); await closePools(); });

it('survives a connection that ends inside a transaction, and serves the next request', async () => {
  const unhandled: unknown[] = [];
  const seen = (e: unknown) => { unhandled.push(e); };
  process.on('uncaughtException', seen);
  try {
    const work = withStore('aaaaaaaa-0512-4000-8000-000000000001', async (tx) => {
      const pid = ((await tx.execute(sql`SELECT pg_backend_pid() AS pid`)).rows[0] as { pid: number }).pid;
      await killer.query('SELECT pg_terminate_backend($1)', [pid]);
      await new Promise((resolve) => { setTimeout(resolve, 200); }); // no query in flight when the connection ends
      await tx.execute(sql`SELECT 1`);
    });
    await expect(work).rejects.toThrow();
    expect(unhandled).toEqual([]);
    expect((await pool.query('SELECT 1 AS one')).rows).toEqual([{ one: 1 }]);
  } finally { process.off('uncaughtException', seen); }
});
