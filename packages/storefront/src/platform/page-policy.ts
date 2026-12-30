// routes.json content[].policy: what one declared content page of a site with no outside script may do beyond the strict
// policy every page has. Exact path, with or without its trailing slash. Only a 200 is that page: an error keeps the strict one.
// The headers belong to the document the browser loaded; a navigation inside the app does not change them.
import type { NextFunction, Request, Response } from 'express';
import type { DeclaredContent } from './content-routes';

export const STRICT_OPENER_POLICY = 'same-origin';

const trimSlash = (p: string) => (p.length > 1 && p.endsWith('/') ? p.slice(0, -1) : p);

export function createPagePolicy(content: readonly DeclaredContent[]) {
	const pages = new Map(content.flatMap((c) => (c.policy ? [[trimSlash(c.path), c.policy] as const] : [])));
	return (req: Request, res: Response, next: NextFunction) => {
		const policy = pages.get(trimSlash(req.path));
		if (!policy) return next();
		const writeHead = res.writeHead;
		res.writeHead = function (this: Response, ...args: unknown[]) {
			if ((typeof args[0] === 'number' ? args[0] : this.statusCode) === 200) {
				if (policy.openerPolicy) this.setHeader('Cross-Origin-Opener-Policy', policy.openerPolicy);
				if (policy.referrerPolicy) this.setHeader('Referrer-Policy', policy.referrerPolicy);
				const csp = this.getHeader('Content-Security-Policy');
				if (policy.loopbackForms && typeof csp === 'string') {
					this.setHeader('Content-Security-Policy', csp.replace("form-action 'self'", "form-action 'self' http://127.0.0.1:*"));
				}
			}
			return (writeHead as (...a: unknown[]) => Response).apply(this, args);
		} as Response['writeHead'];
		next();
	};
}
