/** The built store once more, on a free port and with the page cache on (SHELL_CACHE=1), as a shop behind an edge cache runs it. */
import { spawn } from 'node:child_process';
import { createServer } from 'node:http';
import type { AddressInfo } from 'node:net';
import { expect } from '../fixtures';
import { SHOP_API_URL, STOREFRONT_DIR } from './env.mjs';

export interface CachedStore { origin: string; stop: () => void }

export async function startCachedStore(): Promise<CachedStore> {
	const probe = createServer();
	const port = await new Promise<number>((done) => probe.listen(0, '127.0.0.1', () => done((probe.address() as AddressInfo).port)));
	await new Promise((done) => probe.close(done));
	const origin = `http://127.0.0.1:${port}`;
	const store = spawn(process.execPath, [process.env.E2E_STORE_SERVER ?? 'server-e2e/entry.express.js'], {
		cwd: STOREFRONT_DIR, stdio: 'ignore',
		env: { ...process.env, PORT: String(port), HOST: '127.0.0.1', NODE_ENV: 'production', SELLRIGHT_API_URL: SHOP_API_URL, CATALOG_DIR: '', SHELL_CACHE: '1' },
	});
	await expect.poll(() => fetch(`${origin}/robots.txt`).then((r) => r.ok, () => false), { timeout: 30_000 }).toBe(true);
	return { origin, stop: () => { store.kill(); } };
}
