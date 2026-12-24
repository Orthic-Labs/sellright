// Stands in for what is outside the installation, never for the engine or the admin:
//   :FAKES_PORT  the payment providers' key checks (HARNESS_FAKE_PROVIDER puts the provider's host first in the path)
//   :SMTP_PORT   the mail server (HARNESS_RECEIVERS)
//   :SHOP_PORT   a bare shop page, which asks the real engine for the store with the preview token of its own address
import { mkdirSync, rmSync } from 'node:fs';
import { createServer } from 'node:http';
import { startSmtpSink } from '../e2e/support/smtp-sink.mjs';
import { API_URL, FAKES_PORT, KEYS, MAILBOX_FILE, RUN_DIR, SHOP_PORT, SMTP_PORT } from './env.mjs';

mkdirSync(RUN_DIR, { recursive: true });
rmSync(MAILBOX_FILE, { force: true });
startSmtpSink(SMTP_PORT, MAILBOX_FILE);

const calls = [];
const send = (res, status, type, body) => { res.writeHead(status, { 'content-type': type }); res.end(body); };
const json = (res, status, body) => send(res, status, 'application/json', JSON.stringify(body));
const read = (req) => new Promise((done) => { const c = []; req.on('data', (d) => c.push(d)); req.on('end', () => done(Buffer.concat(c).toString('utf8'))); });

createServer(async (req, res) => {
	const raw = await read(req);
	const path = req.url.split('?')[0];
	if (path === '/health') return json(res, 200, { ok: true });
	if (path === '/calls') return json(res, 200, { calls });
	const [, host, ...rest] = path.split('/');
	const call = { host, path: `/${rest.join('/')}`, ok: false };
	calls.push(call);
	if (host === 'api.stripe.com' && call.path === '/v1/balance') {
		call.ok = [KEYS.stripeTest, KEYS.stripeLive].some((k) => req.headers.authorization === `Bearer ${k}`);
		return call.ok ? json(res, 200, { object: 'balance' }) : json(res, 401, { error: { type: 'invalid_request_error', message: 'Invalid API Key provided' } });
	}
	if (/^(sandbox|secure)\.nmi\.com$/.test(host) && call.path === '/api/query.php') {
		call.ok = new URLSearchParams(raw).get('security_key') === KEYS.nmi;
		return send(res, 200, 'text/xml', `<?xml version="1.0"?><nm_response>${call.ok ? '' : '<error_response>Authentication Failed</error_response>'}</nm_response>`);
	}
	if (/^(sandbox\.)?gateway\.sezzle\.com$/.test(host) && call.path === '/v2/authentication') {
		const b = JSON.parse(raw || '{}');
		call.ok = b.public_key === KEYS.sezzlePublic && b.private_key === KEYS.sezzlePrivate;
		return call.ok ? json(res, 200, { token: 'firstrun-token' }) : json(res, 401, { message: 'bad keys' });
	}
	return json(res, 404, { error: 'not faked' });
}).listen(FAKES_PORT, '127.0.0.1');

const escape = (s) => s.replace(/[&<>"]/g, (c) => `&#${c.charCodeAt(0)};`);
createServer(async (req, res) => {
	const token = new URL(req.url, 'http://shop').searchParams.get('preview_token');
	const answer = await fetch(`${API_URL}/v1/shop/identity`, { headers: token ? { 'x-preview-token': token } : {} });
	send(res, answer.status, 'text/html; charset=utf-8', `<!doctype html><title>Shop</title><h1>${answer.ok ? 'Store is visible' : 'Store is private'}</h1><pre>${escape(await answer.text())}</pre>`);
}).listen(SHOP_PORT, '127.0.0.1');

process.on('SIGTERM', () => process.exit(0));
process.on('SIGINT', () => process.exit(0));
