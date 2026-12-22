/** #506: a mutation with neither a body nor a content type is validated as {}, on every documented JSON route. */
import { createRoute, OpenAPIHono, z } from '@hono/zod-openapi';
import { describe, expect, it } from 'vitest';
import { emptyJsonBody } from './empty-json-body.js';

const J = (schema: z.ZodTypeAny) => ({ 'application/json': { schema } });
const ok = { 200: { description: 'OK', content: J(z.any()) } };

function build() {
  const app = new OpenAPIHono();
  app.use('*', emptyJsonBody(app));
  const sub = new OpenAPIHono();
  const echo = (c: any) => c.json({ got: c.req.valid('json') ?? null }, 200);
  sub.openapi(createRoute({ method: 'post', path: '/login', request: { body: { content: J(z.object({ email: z.string() })) } }, responses: ok }), echo);
  sub.openapi(createRoute({ method: 'post', path: '/things/fixed', request: { body: { content: J(z.object({}).passthrough()) } }, responses: ok }), echo);
  sub.openapi(createRoute({ method: 'patch', path: '/things/{id}', request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ n: z.number().default(7) })) } }, responses: ok }), echo);
  sub.openapi(createRoute({ method: 'post', path: '/things/{id}', request: { params: z.object({ id: z.string() }), body: { content: J(z.object({ need: z.string() })) } }, responses: ok }), echo);
  sub.openapi(createRoute({ method: 'post', path: '/none', responses: ok }), async (c) => c.json({ type: c.req.header('content-type') ?? null, raw: await c.req.text() }, 200));
  sub.openapi(createRoute({ method: 'post', path: '/upload', request: { body: { content: { 'multipart/form-data': { schema: z.object({ f: z.string() }) } } } }, responses: ok }), async (c) => c.json({ type: c.req.header('content-type') ?? null }, 200));
  sub.post('/hook', async (c) => c.json({ type: c.req.header('content-type') ?? null, raw: await c.req.text() }));
  app.route('/', sub);
  return app;
}
const call = async (path: string, init: RequestInit = {}) => {
  const res = await build().request(path, { method: 'POST', ...init });
  return { status: res.status, body: (await res.json().catch(() => null)) as any };
};

describe('emptyJsonBody', () => {
  it('names the missing fields', async () => {
    const r = await call('/login');
    expect(r.status).toBe(400);
    expect(JSON.parse(r.body.error.message)[0]).toMatchObject({ path: ['email'], code: 'invalid_type' });
    expect((await call('/login', { headers: { 'content-length': '0' } })).status).toBe(400);
  });
  it('lets a route with optional fields through, with its defaults', async () => {
    expect(await call('/things/fixed')).toEqual({ status: 200, body: { got: {} } });
    expect(await call('/things/5', { method: 'PATCH' })).toEqual({ status: 200, body: { got: { n: 7 } } });
    expect((await call('/things/5')).status).toBe(400);
  });
  it('leaves routes without a JSON schema alone', async () => {
    expect((await call('/none')).body).toEqual({ type: null, raw: '' });
    expect((await call('/hook')).body).toEqual({ type: null, raw: '' });
    expect((await call('/upload')).body).toEqual({ type: null });
  });
  it('leaves a request with a body or a content type alone', async () => {
    expect((await call('/login', { body: '{"email":"a"}' })).status).toBe(415);
    expect((await call('/login', { headers: { 'content-type': 'application/json' } })).status).toBe(400);
    expect((await call('/login', { headers: { 'content-type': 'application/json' }, body: '{"email":"a"}' })).body).toEqual({ got: { email: 'a' } });
  });
  it('does not change the published contract', () => {
    const doc = build().getOpenAPIDocument({ openapi: '3.0.0', info: { title: 't', version: '1' } }) as any;
    expect(doc.paths['/login'].post.requestBody.required).toBeUndefined();
  });
});
