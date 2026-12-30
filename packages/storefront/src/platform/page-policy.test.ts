import type { AddressInfo } from 'node:net';
import express from 'express';
import { afterAll, beforeAll, describe, expect, it } from 'vitest';
import { buildCsp } from '~/utils/csp';
import { validateRoutesData } from './brand-data/validate';
import { createPagePolicy, STRICT_OPENER_POLICY } from './page-policy';

const strict = buildCsp({ nonce: 'n', noOutsideScripts: true });
const content = [
	{ path: '/connect/', pageKey: 'connect', policy: { loopbackForms: true as const, openerPolicy: 'same-origin-allow-popups' as const, referrerPolicy: 'origin' as const } },
	{ path: '/help/', pageKey: 'help' },
];

describe('one content page with its own policy', () => {
	let origin = '';
	let server: ReturnType<ReturnType<typeof express>['listen']>;
	beforeAll(async () => {
		const app = express();
		app.use((_req, res, next) => {
			res.setHeader('Content-Security-Policy', strict);
			res.setHeader('Cross-Origin-Opener-Policy', STRICT_OPENER_POLICY);
			next();
		});
		app.use(createPagePolicy(content));
		app.use((req, res) => void res.status(req.query.fail ? 500 : req.path.startsWith('/connect') && !req.path.includes('more') ? 200 : 404).send('page'));
		await new Promise<void>((ready) => (server = app.listen(0, '127.0.0.1', () => ready())));
		origin = `http://127.0.0.1:${(server.address() as AddressInfo).port}`;
	});
	afterAll(() => void server.close());

	const headers = async (path: string) => {
		const { headers } = await fetch(origin + path);
		return { csp: headers.get('content-security-policy'), opener: headers.get('cross-origin-opener-policy'), referrer: headers.get('referrer-policy') };
	};

	it('applies to the page, with and without its trailing slash', async () => {
		for (const path of ['/connect/', '/connect', '/connect/?code=1']) {
			const got = await headers(path);
			expect(got.opener, path).toBe('same-origin-allow-popups');
			expect(got.referrer, path).toBe('origin');
			expect(got.csp, path).toBe(strict.replace("form-action 'self'", "form-action 'self' http://127.0.0.1:*"));
		}
	});

	it('leaves a neighbour, an unknown path and an error on the page itself strict', async () => {
		for (const path of ['/help/', '/connect/more/', '/connected/', '/connect/?fail=1']) {
			expect(await headers(path), path).toEqual({ csp: strict, opener: 'same-origin', referrer: null });
		}
	});
});

describe('routes.json content[].policy', () => {
	const problems = (policy: unknown, noOutsideScripts: boolean) =>
		validateRoutesData({ version: 1, content: [{ path: '/connect/', pageKey: 'connect', policy }] }, { routeDirs: [], hasContentView: true, noOutsideScripts }).map((p) => p.message);

	it('is accepted only in a build with no outside script', () => {
		expect(problems({ loopbackForms: true, openerPolicy: 'unsafe-none' }, true)).toEqual([]);
		expect(problems({ loopbackForms: true }, false).join()).toContain('VITE_NO_OUTSIDE_SCRIPTS=1');
	});

	it('takes only the two named settings and their values', () => {
		for (const policy of [{ loopbackForms: false }, { openerPolicy: 'none' }, { formAction: 'https://example.com' }]) expect(problems(policy, true).length, JSON.stringify(policy)).toBeGreaterThan(0);
	});
});
