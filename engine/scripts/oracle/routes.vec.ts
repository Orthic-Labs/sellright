/** Writes every route the TypeScript app registers, in registration order, and whether its OpenAPI document lists it. The
 *  Go server serves or refuses exactly these (internal/server/routes.json). Run with FUZZ_OUT; no database is read. */
import { it } from 'vitest';
import { writeFileSync } from 'node:fs';
import { createApp } from '../src/app.js';
it('writes the routes', async () => {
  const app = createApp(), seen = new Set<string>(), out: string[] = [];
  const doc = app.getOpenAPIDocument({ openapi: '3.0.0', info: { title: 't', version: 'v' } }) as { paths: Record<string, Record<string, unknown>> };
  const listed = new Set(Object.entries(doc.paths).flatMap(([path, ops]) => Object.keys(ops).map((m) => `${m.toUpperCase()} ${path}`)));
  for (const r of app.routes) {
    if (r.method === 'ALL') continue; // middleware
    const key = `${r.method} ${r.path}`; if (seen.has(key)) continue; seen.add(key);
    const template = r.path.replace(/:([A-Za-z]\w*)(\{[^/]*\})?/g, '{$1}'), openapi = listed.delete(`${r.method} ${template}`);
    out.push(JSON.stringify({ method: r.method, path: r.path, openapi }));
  }
  if (listed.size) throw new Error('in the document but not registered: ' + [...listed].join(', '));
  writeFileSync(process.env.FUZZ_OUT!, '[\n' + out.join(',\n') + '\n]\n'); console.log(out.length);
});
