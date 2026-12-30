/**
 * Compiles a WebAssembly file of this build while it arrives. For a page whose workers need the same module: it is compiled once and handed
 * over with postMessage. Only a file under /build/ on this host; undefined when the browser or the line cannot do it, and the caller goes on
 * without.
 */
export async function compileBuildWasm(url: string): Promise<WebAssembly.Module | undefined> {
	try {
		const { origin, pathname, href } = new URL(url, location.href);
		if (origin !== location.origin || !/^\/build\/[\w.-]+\.wasm$/.test(pathname)) return undefined;
		return await WebAssembly.compileStreaming(fetch(href));
	} catch {
		return undefined;
	}
}
