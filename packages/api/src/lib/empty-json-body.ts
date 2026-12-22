/**
 * A mutation sent with neither a content type nor a body used to skip validation: @hono/zod-openapi hands the handler an
 * unchecked `{}` unless the route says `body.required`, so a handler read `undefined` and answered 500 (#502, #506).
 *
 * This middleware gives such a request the body it stands for, `{}` as JSON, on every documented route that takes JSON. The
 * route's own schema then decides: missing fields are named in a 400, and a route whose fields are all optional works as
 * before. Nothing is marked per route, and the published contract does not change. Routes without a JSON schema (webhooks,
 * uploads) and routes that declare the body required are left alone; so is any request that has a body or a content type.
 */
import type { MiddlewareHandler } from 'hono';
import { TrieRouter } from 'hono/router/trie-router';
import type { OpenAPIHono } from '@hono/zod-openapi';

interface DocumentedRoute { method: string; path: string; request?: { body?: { required?: boolean; content?: Record<string, { schema?: unknown }> } } }

const isJson = (mediaType: string) => /^application\/([a-z.-]+\+)?json\b/i.test(mediaType);

/** True for a route whose validator the library skips on an empty request. */
export function skipsEmptyBody(route: DocumentedRoute): boolean {
  const body = route.request?.body;
  return !!body?.content && !body.required && Object.entries(body.content).some(([type, media]) => isJson(type) && !!media?.schema);
}

/** The documented routes of an app, plugins included. */
export const documentedRoutes = (app: OpenAPIHono): DocumentedRoute[] =>
  app.openAPIRegistry.definitions.flatMap((d) => (d.type === 'route' ? [d.route as unknown as DocumentedRoute] : []));

export function emptyJsonBody(app: OpenAPIHono): MiddlewareHandler {
  // Built on the first request that needs it, when every route is mounted. All routes go in: the first match is the one the
  // app serves, and a static path must not be taken for the parameterized one after it.
  let routes: TrieRouter<boolean> | undefined;
  const takesJson = (method: string, path: string): boolean => {
    if (!routes) {
      routes = new TrieRouter<boolean>();
      for (const r of documentedRoutes(app)) routes.add(r.method.toUpperCase(), r.path.replaceAll(/\/{(.+?)}/g, '/:$1'), skipsEmptyBody(r));
    }
    return routes.match(method, path)[0][0]?.[0] ?? false;
  };
  return async (c, next) => {
    const { method, raw } = c.req;
    if (method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS' && !c.req.header('content-type')
      && !c.req.header('transfer-encoding') && Number(c.req.header('content-length') ?? 0) === 0 && takesJson(method, c.req.path)
      // Without a length the body, if there is one, must be looked at (in-process requests carry no header).
      && (c.req.header('content-length') !== undefined || !raw.body)) {
      const headers = new Headers(raw.headers);
      headers.set('content-type', 'application/json');
      headers.delete('content-length');
      c.req.raw = new Request(raw.url, { method, headers, body: '{}', signal: raw.signal });
    }
    await next();
  };
}
