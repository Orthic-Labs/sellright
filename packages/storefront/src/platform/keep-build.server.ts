/** Page files that outlive an update (#734). A page names its scripts by content, and an update replaces the whole build: a page that was open
 *  then asks for files that are gone, and what it had not loaded yet (the bag, say) is dead. With a folder of its own
 *  (SELLRIGHT_KEPT_FILES) the server keeps a copy of its build there, and answers from it what the build that runs does not have. */
import { promises as fs } from 'node:fs';
import { dirname, join } from 'node:path';

const DAY = 86_400_000;
const LIST = '.build.json';
const names = async (dir: string) =>
	(await fs.readdir(dir, { recursive: true, withFileTypes: true })).filter((e) => e.isFile()).map((e) => join(e.parentPath, e.name).slice(dir.length + 1));

/** Copies the build to the folder and removes what no build has used for `days`. The days count from the update that replaced a file, not from its copy. */
export async function keepBuild(buildDir: string, keptDir: string, skip: (path: string) => boolean, days = 8, now = Date.now()): Promise<{ kept: number; removed: number }> {
	await fs.mkdir(keptDir, { recursive: true });
	const own = (await names(buildDir)).filter((f) => !skip(`/${f}`) && !f.startsWith('.'));
	const before: string[] = await fs.readFile(join(keptDir, LIST), 'utf8').then(JSON.parse).catch(() => []);
	const has = new Set(own), last = new Set(before);
	let kept = 0, removed = 0;
	for (const f of await names(keptDir)) {
		if (f === LIST || has.has(f)) continue;
		const path = join(keptDir, f);
		if (last.has(f)) await fs.utimes(path, now / 1000, now / 1000);
		else if (now - (await fs.stat(path)).mtimeMs > days * DAY) { await fs.rm(path, { force: true }); removed++; continue; }
		kept++;
	}
	for (const f of own) {
		await fs.mkdir(dirname(join(keptDir, f)), { recursive: true });
		await fs.copyFile(join(buildDir, f), join(keptDir, f));
	}
	await fs.writeFile(join(keptDir, LIST), JSON.stringify(own));
	return { kept, removed };
}
