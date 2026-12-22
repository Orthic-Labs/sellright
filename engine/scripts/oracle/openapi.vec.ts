/** Writes the API's OpenAPI document, byte for byte as GET /v1/openapi.json sends it, to internal/server/openapi.json.gz.
 *  Run it again whenever a TypeScript route changes. FUZZ_OUT; no database is read. */
import { gzipSync } from 'node:zlib';
import { writeFileSync } from 'node:fs';
import { it } from 'vitest';
import { createApp } from '../src/app.js';
it('writes the document', async () => {
  const r = await createApp().request('/v1/openapi.json');
  if (r.status !== 200) throw new Error(String(r.status));
  const body = Buffer.from(await r.arrayBuffer());
  writeFileSync(process.env.FUZZ_OUT!, gzipSync(body, { level: 9 })); console.log(body.length, r.headers.get('content-type'));
});
