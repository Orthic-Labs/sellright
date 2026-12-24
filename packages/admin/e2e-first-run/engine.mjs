// The engine under test, started (and restarted with --keep) by first-run.spec.ts. SIGTERM stops it.
import pg from 'pg';
import { startEngine } from '../../../engine/scripts/e2e/start.mjs';
import { DB_NAME, ENGINE_ENV, RUN_DIR, databases } from './env.mjs';

await startEngine({ Client: pg.Client, database: DB_NAME, ...databases(), cwd: RUN_DIR, env: ENGINE_ENV, serve: {}, keep: process.argv.includes('--keep') });
