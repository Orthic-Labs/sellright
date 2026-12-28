// #427: a cached page carries only the global styles it can use. The whole stylesheet (~100-130 KB, ~20 KB compressed) was inline in every
// page, three fifths of it for other pages. A rule stays if one of its selectors has no class, or only classes that occur in this page's
// markup or in its serialised state (what a resumed component may render again). The complete file, linked at the end of <body>, takes
// over as soon as it has loaded (GLOBAL_SHEET_SCRIPT in platform/inline-stylesheet.server.ts, told by `lean`), for what scripts add.
type Node = { text: string } | { classes: string[][]; text: string } | { open: string; nodes: Node[] };

/** Splits at top-level commas (not inside brackets or strings). */
function splitSelectors(s: string): string[] {
	const out: string[] = [];
	let depth = 0, from = 0;
	for (let i = 0; i < s.length; i++) {
		const c = s[i];
		if (c === '\\') i++;
		else if (c === '(' || c === '[') depth++;
		else if (c === ')' || c === ']') depth--;
		else if (c === ',' && depth === 0) { out.push(s.slice(from, i)); from = i + 1; }
	}
	out.push(s.slice(from));
	return out;
}

/** The classes a selector cannot match without. Classes inside :not(), :is(), :where() and :has() are not required. */
export function requiredClasses(selector: string): string[] {
	const out: string[] = [];
	let depth = 0;
	for (let i = 0; i < selector.length; i++) {
		const c = selector[i];
		if (c === '\\') { i++; continue; }
		if (c === '(' || c === '[') depth++;
		else if (c === ')' || c === ']') depth--;
		else if (c === '.' && depth === 0) {
			let name = '';
			for (i++; i < selector.length; i++) {
				const d = selector[i]!;
				if (d === '\\') {
					const hex = /^[0-9a-f]{1,6}/i.exec(selector.slice(i + 1, i + 7));
					if (hex) { name += String.fromCodePoint(parseInt(hex[0], 16)); i += hex[0].length; if (selector[i + 1] === ' ') i++; }
					else name += selector[++i] ?? '';
				} else if (/[\w-]/.test(d) || d > '\x7f') name += d;
				else break;
			}
			i--;
			out.push(name);
		}
	}
	return out;
}

/** Parses minified or plain CSS into rules. Unknown at-rules, @keyframes, @font-face, @property and declarations are kept as they are. */
export function parseCss(css: string): Node[] {
	const src = css.replace(/\/\*[\s\S]*?\*\//g, '');
	let i = 0;
	const string = (q: string) => { for (i++; i < src.length && src[i] !== q; i++) if (src[i] === '\\') i++; };
	const block = (): string => { // from "{" to its "}"
		const from = i;
		for (let depth = 0; i < src.length; i++) {
			const c = src[i]!;
			if (c === '"' || c === "'") string(c);
			else if (c === '\\') i++;
			else if (c === '{') depth++;
			else if (c === '}' && --depth === 0) { i++; break; }
		}
		return src.slice(from, i);
	};
	const list = (end: boolean): Node[] => {
		const out: Node[] = [];
		let from = i;
		for (; i < src.length; ) {
			const c = src[i]!;
			if (c === '"' || c === "'") { string(c); i++; }
			else if (c === '\\') i += 2;
			else if (c === ';') { i++; out.push({ text: src.slice(from, i) }); from = i; }
			else if (c === '}' && end) { const rest = src.slice(from, i).trim(); if (rest) out.push({ text: rest }); i++; return out; }
			else if (c === '{') {
				const head = src.slice(from, i).trim();
				if (/^@(media|supports|layer|container)\b/.test(head)) { i++; out.push({ open: head, nodes: list(true) }); }
				else if (head.startsWith('@')) out.push({ text: head + block() });
				else out.push({ classes: splitSelectors(head).map(requiredClasses), text: head + block() });
				from = i;
			} else i++;
		}
		const rest = src.slice(from).trim();
		if (rest) out.push({ text: rest });
		return out;
	};
	return list(false);
}

function print(nodes: Node[], has: (c: string) => boolean): string {
	let out = '';
	for (const n of nodes) {
		if ('open' in n) { const inner = print(n.nodes, has); if (inner) out += `${n.open}{${inner}}`; else if (/^@layer\s+[\w.-]+$/.test(n.open)) out += `${n.open};`; } // an empty layer still holds its place in the order
		else if (!('classes' in n) || n.classes.some((need) => need.every(has))) out += n.text;
	}
	return out;
}

const decode = (s: string) => s.replace(/&amp;/g, '&').replace(/&quot;/g, '"').replace(/&#39;|&#x27;/g, "'").replace(/&lt;/g, '<').replace(/&gt;/g, '>');

/** Every word that may be a class of this page: its class attributes and the strings of its serialised state. */
export function pageClasses(html: string): Set<string> {
	const out = new Set<string>();
	const body = html.replace(/<style\b[^>]*>[\s\S]*?<\/style>/g, '');
	for (const m of body.matchAll(/\sclass=(?:"([^"]*)"|'([^']*)'|([^\s>]+))/g)) for (const c of decode(m[1] ?? m[2] ?? m[3] ?? '').split(/\s+/)) if (c) out.add(c);
	for (const m of body.matchAll(/<script[^>]*type="qwik\/state"[^>]*>([\s\S]*?)<\/script>/g)) for (const c of m[1]!.split(/[\s"\\]+/)) if (c) out.add(c);
	return out;
}

const GLOBAL_STYLE = /(<style\b[^>]*\bdata-sr-global\b[^>]*>)([\s\S]*?)(<\/style>)/;

/** The parse of `css`, or null when printing it in full does not give the same text again (then the page keeps the whole stylesheet). */
function checked(css: string): Node[] | null {
	const flat = (s: string) => s.replace(/\/\*[\s\S]*?\*\//g, '').replace(/\s+/g, '');
	const nodes = parseCss(css);
	const whole = (list: Node[]): string => list.map((n) => ('open' in n ? `${n.open}{${whole(n.nodes)}}` : n.text)).join('');
	return flat(whole(nodes)) === flat(css) ? nodes : null;
}

const cache = new Map<string, Node[] | null>(); // one stylesheet per build

/** The page with its global <style> cut to the rules it can use, marked data-sr-global="lean". */
export function leanCss(html: string): string {
	const m = GLOBAL_STYLE.exec(html);
	if (!m) return html;
	const css = m[2]!;
	if (!cache.has(css)) cache.set(css, checked(css));
	const nodes = cache.get(css);
	if (!nodes) return html;
	const classes = pageClasses(html);
	return html.slice(0, m.index) + m[1]!.replace(/data-sr-global(="")?/, 'data-sr-global="lean"') + print(nodes, (c) => classes.has(c)) + m[3] + html.slice(m.index + m[0].length);
}
