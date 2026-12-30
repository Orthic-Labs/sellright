import { afterEach, expect, it, vi } from 'vitest';
import { compileBuildWasm } from './build-wasm';

afterEach(() => vi.unstubAllGlobals());
const EMPTY = new Uint8Array([0, 0x61, 0x73, 0x6d, 1, 0, 0, 0]);
const at = (answer: () => unknown) => {
	const ask = vi.fn(async () => answer());
	vi.stubGlobal('location', { href: 'https://shop.test/start/', origin: 'https://shop.test' });
	vi.stubGlobal('fetch', ask);
	return ask;
};

it('compiles a file of this build', async () => {
	at(() => new Response(EMPTY, { headers: { 'content-type': 'application/wasm' } }));
	expect(await compileBuildWasm('/build/core-abc.wasm')).toBeInstanceOf(WebAssembly.Module);
});
it('asks for nothing else: another host, another folder, another kind of file', async () => {
	const ask = at(() => new Response(EMPTY));
	for (const url of ['https://other.test/build/x.wasm', '/assets/x.wasm', '/build/../api/x.wasm', '/build/x.js']) expect(await compileBuildWasm(url)).toBeUndefined();
	expect(ask).not.toHaveBeenCalled();
});
it('a failed download is no error', async () => {
	at(() => Promise.reject(new Error('offline')));
	expect(await compileBuildWasm('/build/x.wasm')).toBeUndefined();
});
