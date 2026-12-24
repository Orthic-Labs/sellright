// Settings of the first-run suite (playwright.first-run.config.ts). Ports and database are its own: it starts from an
// installation that nobody owns, which the other suite's is not.
import { join } from 'node:path';
import { fileURLToPath } from 'node:url';

export const ADMIN_DIR = fileURLToPath(new URL('..', import.meta.url));
export const RUN_DIR = join(ADMIN_DIR, 'e2e', '.run', 'first-run');
export const MAILBOX_FILE = join(RUN_DIR, 'mailbox.jsonl');

export const API_PORT = 3597;
export const FAKES_PORT = 3598;
export const SMTP_PORT = 3599;
export const ADMIN_PORT = 4597;
export const SHOP_PORT = 4598;
export const API_URL = `http://127.0.0.1:${API_PORT}`;
export const FAKES_URL = `http://127.0.0.1:${FAKES_PORT}`;
export const ADMIN_URL = `http://localhost:${ADMIN_PORT}`;
export const SHOP_URL = `http://localhost:${SHOP_PORT}`;

export const DB_NAME = 'sellright_firstrun_e2e';
export const STORE_SLUG = 'e2e';
export const MASTER_KEY = '1122334455667788112233445566778811223344556677881122334455667788';

// Made-up keys. The fake provider accepts exactly these; anything else is refused.
export const KEYS = {
	stripeTest: 'sk_test_firstrun_accepted_1a2b',
	stripeLive: 'sk_live_firstrun_accepted_3c4d',
	stripePublishable: 'pk_test_firstrun_publishable_5e6f',
	stripeLivePublishable: 'pk_live_firstrun_publishable_7g8h',
	nmi: 'firstrun-nmi-security-key-7a8b',
	sezzlePublic: 'firstrun-sezzle-public-9c0d',
	sezzlePrivate: 'firstrun-sezzle-private-1e2f',
};

/** The three database addresses. There are no defaults: this suite drops a database, so the caller names the server. */
export function databases() {
	const need = (name) => {
		const v = process.env[name];
		if (!v) throw new Error(`set ${name}: the first-run suite has no default database server`);
		return v;
	};
	const own = (raw) => { const u = new URL(raw); u.pathname = `/${DB_NAME}`; return u.toString(); };
	return { adminUrl: need('E2E_DB_ADMIN_URL'), ownerUrl: own(need('E2E_DATABASE_URL')), appUrl: own(need('E2E_APP_DATABASE_URL')) };
}

/** What every engine process of the suite is given: the server, and the `setup-link` command. NODE_ENV=test holds the
 *  provider calls and the mail on this machine. No ADMIN_EMAIL: the owner claims the installation in the browser. */
export const ENGINE_ENV = {
	PORT: String(API_PORT),
	// An installation without a storefront has the admin's address here.
	STOREFRONT_URL: ADMIN_URL,
	ADMIN_PUBLIC_URL: ADMIN_URL,
	DOWNLOAD_URL_SECRET: 'abcdef0123456789abcdef0123456789abcdef0123456789abcdef0123456789',
	SELLRIGHT_MASTER_KEY: MASTER_KEY,
	BOOTSTRAP_STORE_SLUG: STORE_SLUG,
	BOOTSTRAP_STORE_NAME: 'My Store',
	BOOTSTRAP_STORE_CURRENCY: 'USD',
	BOOTSTRAP_STORE_HOSTNAMES: '127.0.0.1',
	HARNESS_FAKE_PROVIDER: FAKES_URL,
	HARNESS_RECEIVERS: `127.0.0.1:${SMTP_PORT}`,
};
