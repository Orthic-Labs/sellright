/**
 * Run via `pnpm generate` / `pnpm generate:check`. Generates this package's types from the API's own contract,
 * engine/internal/server/openapi.json, never by hand.
 *
 * `pnpm generate` writes `openapi.json` (the copy this package publishes) and `src/generated/schema.d.ts`.
 * `pnpm generate:check` fails when either differs from what the contract gives: the gate that keeps this package from
 * drifting from the API.
 */
import { readFile, writeFile } from 'node:fs/promises';
import { join, dirname } from 'node:path';
import { fileURLToPath } from 'node:url';
import openapiTS, { astToString } from 'openapi-typescript';

const CHECK = process.argv.includes('--check');
const HERE = dirname(fileURLToPath(import.meta.url));
const PKG_ROOT = join(HERE, '..');
const CONTRACT = join(PKG_ROOT, '..', '..', 'engine', 'internal', 'server', 'openapi.json');

async function generate(): Promise<{ openapiJson: string; schemaDts: string }> {
  const document = JSON.parse(await readFile(CONTRACT, 'utf8')) as Record<string, unknown>;
  const openapiJson = JSON.stringify(document, null, 2) + '\n';
  const ast = await openapiTS(document as never, {
    // Every response is fully typed in the contract — no `unknown` escape
    // hatch needed for an undocumented shape.
    alphabetize: true,
  });
  const schemaDts = astToString(ast);
  return { openapiJson, schemaDts };
}

async function main() {
  const fresh = await generate();

  if (!CHECK) {
    await writeFile(join(PKG_ROOT, 'openapi.json'), fresh.openapiJson);
    await writeFile(join(PKG_ROOT, 'src', 'generated', 'schema.d.ts'), fresh.schemaDts);
    console.log('storefront-client: generated openapi.json + src/generated/schema.d.ts');
    return;
  }

  const committedJson = await readFile(join(PKG_ROOT, 'openapi.json'), 'utf8').catch(() => '');
  const committedDts = await readFile(join(PKG_ROOT, 'src', 'generated', 'schema.d.ts'), 'utf8').catch(() => '');
  const jsonOk = committedJson === fresh.openapiJson;
  const dtsOk = committedDts === fresh.schemaDts;
  if (jsonOk && dtsOk) {
    console.log('storefront-client: generated output is up to date.');
    return;
  }
  console.error('storefront-client: generated output is STALE. Run `pnpm --filter @sellright/storefront-client generate` and commit the result.');
  if (!jsonOk) console.error("  - openapi.json differs from engine/internal/server/openapi.json");
  if (!dtsOk) console.error('  - src/generated/schema.d.ts differs from a fresh openapi-typescript run');
  process.exitCode = 1;
}

await main();
