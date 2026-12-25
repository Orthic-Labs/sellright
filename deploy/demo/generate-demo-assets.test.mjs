import {test} from 'node:test';
import assert from 'node:assert/strict';
import {mkdtemp,readFile,stat} from 'node:fs/promises'; // stat: idempotency test only
import {tmpdir} from 'node:os';
import {join} from 'node:path';
import {DEMO_SEED_GALLERIES,DEMO_SEED_PRODUCTS,ensureDemoSeedAssets,sharpAvailable} from './generate-demo-assets.mjs';

const skip = sharpAvailable ? false : 'sharp is not installed in this environment (packages/storefront/node_modules)';

test('renders one webp per seeded demo product',{skip},async()=>{
  const dir=await mkdtemp(join(tmpdir(),'sellright-demo-assets-'));
  const written=await ensureDemoSeedAssets(dir);
  assert.equal(written.length,DEMO_SEED_PRODUCTS.length+DEMO_SEED_GALLERIES.reduce((n,g)=>n+g.pictures,0));
  for(const {slug} of DEMO_SEED_PRODUCTS){
    const path=join(dir,'demo-seed',`${slug}.webp`);
    // Single read (no separate stat-then-read — CodeQL js/file-system-race
    // flags a check and a later use of the same path, however harmless the
    // gap is in a synchronous test): derive size from the bytes themselves.
    const bytes=await readFile(path);
    assert.ok(bytes.length>0,`${slug}.webp should be non-empty`);
    // RIFF....WEBP header — cheap sanity check without a decoder dependency.
    assert.equal(bytes.toString('ascii',0,4),'RIFF');
    assert.equal(bytes.toString('ascii',8,12),'WEBP');
  }
});

test('is deterministic — identical bytes across independent runs',{skip},async()=>{
  const dirA=await mkdtemp(join(tmpdir(),'sellright-demo-assets-a-'));
  const dirB=await mkdtemp(join(tmpdir(),'sellright-demo-assets-b-'));
  await ensureDemoSeedAssets(dirA);
  await ensureDemoSeedAssets(dirB);
  for(const {slug} of DEMO_SEED_PRODUCTS){
    const a=await readFile(join(dirA,'demo-seed',`${slug}.webp`));
    const b=await readFile(join(dirB,'demo-seed',`${slug}.webp`));
    assert.ok(a.equals(b),`${slug}.webp should be byte-identical across runs`);
  }
});

test('draws every gallery picture the engine lists',async()=>{
  const go=await readFile(new URL('../../engine/internal/demo/portfolio.go',import.meta.url),'utf8');
  const listed=[...go.matchAll(/^\t\{"[^"]+", "([^"]+)", "[^"]*", "[^"]*", (\d+)\},$/gm)].map(([,slug,n])=>[slug,Number(n)]).filter(([,n])=>n>0);
  assert.deepEqual(listed,DEMO_SEED_GALLERIES.map((g)=>[g.slug,g.pictures]));
});

test('idempotent — never rewrites a file that already exists',{skip},async()=>{
  const dir=await mkdtemp(join(tmpdir(),'sellright-demo-assets-c-'));
  await ensureDemoSeedAssets(dir);
  const path=join(dir,'demo-seed',`${DEMO_SEED_PRODUCTS[0].slug}.webp`);
  const before=await stat(path);
  const second=await ensureDemoSeedAssets(dir);
  assert.equal(second.length,0,'no files should be (re)written the second time');
  const after=await stat(path);
  assert.equal(before.mtimeMs,after.mtimeMs);
});
