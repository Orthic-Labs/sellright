#!/usr/bin/env node
// A/B of candidate query and index changes, on the statements run.mjs captured with auto_explain. Reads only, on freshly
// seeded synthetic databases in a cluster of its own (db.sh), which is removed again. No product code is touched.
//
//   node scripts/perf/candidates.mjs --engine <sellright-engine> --out <the run.mjs out dir>
//
// Every variant runs 12 times as the runtime role; the figure is the median server execution time of the last 10. A
// rewritten query must also return exactly the rows of the original.
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const arg = (name) => path.resolve(process.argv[process.argv.indexOf(name) + 1]);
const OUT = arg('--out');
const db = (...a) => execFileSync(path.join(here, 'db.sh'), a.map(String), { encoding: 'utf8', maxBuffer: 64 << 20, stdio: ['ignore', 'pipe', 'pipe'] }).trim();

function captured(label) {
  return fs.readFileSync(path.join(OUT, `explain-${label}.txt`), 'utf8').split(/\n(?=\d{4}-\d\d-\d\d \d\d:)/).map((e) => {
    const m = e.match(/Query Text: ([\s\S]*?)\n\tQuery Parameters: (.*)\n/);
    return m && { sql: m[1].replace(/^\t/gm, ''), params: [...m[2].matchAll(/\$\d+ = ('(?:[^']|'')*'|NULL)/g)].map((p) => p[1]) };
  }).filter(Boolean);
}
// Positions outside quotes with their parenthesis depth, to find the outermost FROM and the end of a subquery.
function walk(sql, visit) {
  let depth = 0, quote = '';
  for (let i = 0; i < sql.length; i++) {
    const c = sql[i];
    if (quote) { if (c === quote) quote = ''; continue; }
    if (c === "'" || c === '"') quote = c;
    else if (c === '(') depth++;
    else if (c === ')') depth--;
    if (visit(i, depth) === false) return;
  }
}
const outerFrom = (sql) => { let at = -1; walk(sql, (i, d) => { if (d === 0 && /^\sfrom\s/i.test(sql.slice(i, i + 6))) { at = i; return false; } }); return at; };
// EXISTS in the select list may be planned as a hash of the whole child table; a scalar subquery is run per row.
function scalarExists(sql) {
  let head = sql.slice(0, outerFrom(sql));
  const tail = sql.slice(head.length);
  for (let m; (m = /\bexists\s*\(/i.exec(head));) {
    const open = m.index + m[0].length - 1;
    let close = -1;
    walk(head.slice(open), (i, d) => { if (d === 0 && i > 0) { close = open + i; return false; } });
    const sub = head.slice(open + 1, close).replace(/^\s*select\s+1\b/i, 'select true');
    head = `${head.slice(0, m.index)}coalesce((${sub} limit 1), false)${head.slice(close + 1)}`;
  }
  return head + tail;
}
const countOver = (sql) => { const at = outerFrom(sql); return `${sql.slice(0, at)}, count(*) OVER ()${sql.slice(at)}`; };

function measure(dbName, store, c, sql = c.sql, settings = []) {
  const file = path.join(OUT, 'candidate.sql');
  const exec = `EXECUTE q(${c.params.join(', ')})`;
  fs.writeFileSync(file, [`\\o /dev/null`, `SELECT set_config('app.current_store', '${store}', false);`, ...settings.map((s) => `SET ${s};`), `PREPARE q AS ${sql};`, '\\o',
    `${exec};`, "\\echo @@", ...Array(12).fill(`EXPLAIN (ANALYZE, BUFFERS, TIMING OFF, FORMAT JSON) ${exec};\n\\echo @@`)].join('\n'));
  const [rows, ...plans] = db('app', dbName, file).split('@@').map((s) => s.trim()).filter((s, i) => i === 0 || s);
  const parsed = plans.map((p) => JSON.parse(p)[0]);
  const times = parsed.slice(2).map((p) => p['Execution Time']).sort((a, b) => a - b);
  const top = parsed.at(-1).Plan;
  return { rows, ms: +((times[4] + times[5]) / 2).toFixed(2), hit: top['Shared Hit Blocks'] + top['Shared Read Blocks'], temp: (top['Temp Read Blocks'] ?? 0) + (top['Temp Written Blocks'] ?? 0),
    jit: parsed.at(-1).JIT ? true : false, generic: /\$\d/.test(JSON.stringify(top)) };
}

const results = {};
process.env.PERF_CLUSTER = db('init');
try {
  db('template', arg('--engine'));
  for (const [label, products, customers, orders] of [['base', 1000, 8000, 20000], ['scale', 5000, 30000, 100000]]) {
    const dbName = `perf_${label}_test`;
    db('create', dbName); db('seed', dbName, products, 6, customers, orders);
    const store = db('q', dbName, "SELECT id FROM store WHERE slug = 'phase0-shop'");
    const all = captured(label);
    const find = (name, test) => { const c = all.find(test); if (!c) console.log(`${label}: ${name} not captured`); return c; };
    const listing = (s) => /^select product\.slug/i.test(s.sql);
    const orderPage = (s) => /^SELECT "order"\.code/.test(s.sql);
    const cases = {
      shop_list: find('shop_list', (s) => listing(s) && !/ilike|collection_product/i.test(s.sql)),
      collection_facet: find('collection', (s) => listing(s) && /collection_product/i.test(s.sql) && !/ilike/i.test(s.sql)),
      search: find('search', (s) => listing(s) && /ilike/i.test(s.sql) && !/collection_product/i.test(s.sql)),
      admin_list: find('admin_list', (s) => orderPage(s) && !/ILIKE|WITH ol AS/.test(s.sql)),
      admin_tab_tofulfil: find('admin_tab', (s) => orderPage(s) && /WITH ol AS/.test(s.sql)),
      admin_tab_counts: find('tab_counts', (s) => /^WITH ol AS/.test(s.sql)),
      admin_search_page: find('admin_search', (s) => orderPage(s) && /ILIKE/.test(s.sql)),
      admin_search_count: find('admin_search_count', (s) => /^SELECT count\(\*\) FROM "order" LEFT JOIN customer/.test(s.sql)),
      import_lookup: find('import_lookup', (s) => /upper\(code\) = \$1/.test(s.sql)),
    };
    const out = results[label] = {};
    const report = (name, variant, m, base) => {
      (out[name] ??= {})[variant] = { ms: m.ms, buffers: m.hit, temp: m.temp, jit: m.jit, generic: m.generic, ...(base ? { sameRows: m.rows === base.rows } : {}) };
      console.log(label, name, variant, JSON.stringify(out[name][variant]));
    };
    for (const [name, c] of Object.entries(cases)) {
      if (!c) continue;
      const now = measure(dbName, store, c);
      report(name, 'current', now);
      // pgx prepares statements, so PostgreSQL may switch to a generic plan after five executions.
      report(name, 'current_custom_plan', measure(dbName, store, c, c.sql, ['plan_cache_mode = force_custom_plan']), now);
      if (/\bexists\s*\(/i.test(c.sql.slice(0, outerFrom(c.sql)))) report(name, 'scalar_exists', measure(dbName, store, c, scalarExists(c.sql)), now);
      if (name === 'admin_tab_counts' || name === 'admin_tab_tofulfil') {
        report(name, 'no_parallel', measure(dbName, store, c, c.sql, ['max_parallel_workers_per_gather = 0']), now);
        report(name, 'work_mem_16MB', measure(dbName, store, c, c.sql, ["work_mem = '16MB'"]), now);
      }
      if (name === 'admin_search_page') {
        const one = measure(dbName, store, c, countOver(c.sql));
        report(name, 'count_in_same_pass', one);
        report(name, 'count_in_same_pass+scalar_exists', measure(dbName, store, c, scalarExists(countOver(c.sql))), one);
      }
      if (name === 'import_lookup') {
        db('q', dbName, 'CREATE INDEX perf_order_upper_code ON "order" (store_id, upper(code))');
        db('q', dbName, 'ANALYZE "order"');
        report(name, 'index_store_upper_code', measure(dbName, store, c), now);
        out[name].indexKB = Number(db('q', dbName, "SELECT pg_relation_size('perf_order_upper_code') / 1024"));
        db('q', dbName, 'DROP INDEX perf_order_upper_code');
        report(name, 'exact_code_first', measure(dbName, store, c, c.sql.replace('upper(code) = $1', 'code = $1')), now);
      }
    }
    db('drop', dbName);
  }
} finally {
  fs.rmSync(path.join(OUT, 'candidate.sql'), { force: true });
  db('stop');
  fs.writeFileSync(path.join(OUT, 'candidates.json'), JSON.stringify(results, null, 1));
}
