import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import { describe, expect, it } from 'vitest';

const page = readFileSync(join(process.cwd(), 'src/routes/sign-in/index.tsx'), 'utf8');

describe('sign-in page: passkey button gating', () => {
	it('reads auth.passkeys from the shop config and also requires a WebAuthn-capable browser', () => {
		expect(page).toContain('signInConfig.value.passkeys && !passkeyUnsupported.value');
		expect(page).toContain('passkeyUnsupported.value = !browserSupportsWebAuthn()');
	});

	it('renders the passkey button only when supported, and a success follows the password-login path', () => {
		expect(page).toMatch(/signInConfig\.value\.passkeys && !passkeyUnsupported\.value && \(\s*<button[^>]*data-testid="passkey-signin-button"/);
		expect(page).toMatch(/loginWithPasskey\(\);\s*if \(result\.ok\) \{\s*await goOn\(\)/);
	});

	it('never starts a background (conditional/autofill) ceremony; the button starts the one modal ceremony', () => {
		expect(page).not.toContain('useBrowserAutofill');
		expect(page).not.toContain('browserSupportsWebAuthnAutofill');
		expect(page).not.toContain('webauthn"');
		expect(page.match(/loginWithPasskey\(/g)).toHaveLength(1);
	});
});

describe('sign-in page: Apple button gating', () => {
	it('resolves the client id per validated request host and renders the button only when it is non-empty', () => {
		expect(page).toMatch(/useAppleClientId = routeLoader\$[\s\S]*?socialSignInIdsForHost\(\s*validatedRequestHost\(/);
		expect(page).toMatch(/appleClientId\.value && \(\s*<>\s*<button[^>]*id="apple-signin-button"/);
	});

	it('signs in through the SDK then the API, and a cancelled popup shows nothing', () => {
		expect(page).toContain('signInWithApple(appleClientId.value)');
		expect(page).toContain("if (outcome.status === 'cancelled')");
		expect(page).toMatch(/loginWithApple\(outcome\.identityToken\);\s*if \(result\.ok\) \{\s*await signedIn\(platform, \{ proof: result\.passkeyProof \}\)/);
	});

	it('leaves the Google block untouched', () => {
		expect(page).toMatch(/googleClientId\.value && \(\s*<>[\s\S]*?id="google-signin-button"/);
	});
});
