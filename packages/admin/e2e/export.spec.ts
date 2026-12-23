import { readFileSync } from 'node:fs';
import ExcelJS from 'exceljs';
import { test, expect } from './fixtures';
import { createOrder, createPendingOrder, uniq, SKU } from './support/api';

/** The Order Export page's columns, in its order: the previous admin's file, which the warehouse's own sheets read. */
const COLUMNS = ['Order Code', 'Status', 'Order Date', 'Email', 'Customer Name', 'Ship Name', 'Company', 'Street 1', 'Street 2', 'City', 'State', 'Post Code', 'Country', 'Phone',
	'Tracking Number', 'SKU', 'Product', 'Qty', 'Unit Price (USD)', 'Line Total (USD)', 'Shipping (USD)', 'Subtotal (USD)', 'Order Total (USD)'];
/** What /export/orders writes when no columns are asked for. */
const DEFAULT_COLUMNS = ['code', 'date', 'email', 'state', 'preOrder', 'fulfillment', 'tracking', 'subtotal', 'discount', 'shipping', 'tax', 'total', 'currency'];
const FILE = (ext: string) => new RegExp(`^orders_export_\\d{4}-\\d{2}-\\d{2}\\.${ext}$`);

function parseCsv(text: string): string[][] {
	const rows: string[][] = [];
	let cur: string[] = []; let cell = ''; let q = false;
	for (let i = 0; i < text.length; i++) {
		const ch = text[i]!;
		if (q) { if (ch === '"' && text[i + 1] === '"') { cell += '"'; i++; } else if (ch === '"') q = false; else cell += ch; }
		else if (ch === '"') q = true;
		else if (ch === ',') { cur.push(cell); cell = ''; }
		else if (ch === '\r') continue;
		else if (ch === '\n') { cur.push(cell); rows.push(cur); cur = []; cell = ''; }
		else cell += ch;
	}
	if (cell !== '' || cur.length) { cur.push(cell); rows.push(cur); }
	return rows;
}

/**
 * Order export: the Order Export page's CSV and XLSX files (columns, one row per item or per order, statuses, dates), and
 * the older /export/orders endpoint scripts still call.
 */
test.describe('order export', () => {
	const u = uniq('ex');
	let paidFulfilled: string, paidOpen: string, unpaid: string;
	const email = (t: string) => `${u}-${t}@example.net`;

	test.beforeAll(async ({ api }) => {
		paidFulfilled = (await createOrder(api, { email: email('f'), items: [{ sku: SKU.tee, quantity: 2 }, { sku: SKU.mug, quantity: 1 }] })).code;
		await api.post(`/orders/${paidFulfilled}/fulfill`, { state: 'Shipped', trackingCode: '1Z999AA10123456784', carrier: 'UPS' });
		paidOpen = (await createOrder(api, { email: email('o') })).code;
		unpaid = (await createPendingOrder(api, { email: email('p') })).code;
	});

	type Pg = import('@playwright/test').Page;
	/** The page with its settings at their defaults, whatever an earlier test left remembered for this admin. */
	async function openExport(page: Pg, api: import('./support/api').AdminApi) {
		await api.put('/preferences/order-export.last', { value: null });
		await page.goto('/orders?tab=all');
		await page.getByRole('link', { name: 'Export', exact: true }).click();
		await expect(page.getByRole('heading', { name: 'Order Export' })).toBeVisible();
		await expect(page.getByText(/\d+ orders? match/)).toBeVisible(); // settings restored and counted
	}
	async function download(page: Pg, label: string) {
		const [dl] = await Promise.all([page.waitForEvent('download'), page.getByRole('button', { name: label }).click()]);
		return { name: dl.suggestedFilename(), path: await dl.path() };
	}
	const at = (r: string[], column: string) => r[COLUMNS.indexOf(column)];
	/** This spec's own orders: the page exports every order of the store. */
	const mine = (rows: string[][]) => rows.filter((r) => at(r, 'Email')!.startsWith(u));

	test('CSV: one row per item, money to 2dp, order totals once; an unpaid checkout is not an order to ship', async ({ page, api }) => {
		await openExport(page, api);
		await page.getByRole('button', { name: 'All', exact: true }).first().click(); // every status, shipped ones too
		await page.getByRole('radio', { name: 'CSV' }).check();
		const file = await download(page, 'Export CSV');
		expect(file.name).toMatch(FILE('csv'));
		await expect(page.getByText(`Downloaded: ${file.name}`)).toBeVisible();
		const [header, ...all] = parseCsv(readFileSync(file.path, 'utf8'));
		expect(header).toEqual(COLUMNS);
		const rows = mine(all);
		const shipped = rows.filter((r) => at(r, 'Order Code') === paidFulfilled);
		expect(shipped.map((r) => ['SKU', 'Qty', 'Unit Price (USD)', 'Line Total (USD)'].map((c) => at(r, c))).sort())
			.toEqual([[SKU.mug, '1', '12.00', '12.00'], [SKU.tee, '2', '25.00', '50.00']].sort());
		for (const r of shipped) {
			expect(at(r, 'Status')).toBe('Shipped');
			expect(at(r, 'Tracking Number')).toBe('1Z999AA10123456784');
		}
		// The order's own amounts stand on its first row only, so a sum over the column is right.
		expect(shipped.map((r) => at(r, 'Order Total (USD)'))).toEqual(['67.00', '']);
		expect(at(shipped[0]!, 'Shipping (USD)')).toBe('5.00');
		expect(at(shipped[0]!, 'Subtotal (USD)')).toBe('62.00');
		expect(rows.filter((r) => at(r, 'Order Code') === paidOpen).map((r) => at(r, 'Status'))).toEqual(['Processing']);
		expect(rows.some((r) => at(r, 'Order Code') === unpaid)).toBe(false);
	});

	test('CSV: statuses and dates are respected', async ({ page, api }) => {
		await openExport(page, api);
		await page.getByRole('radio', { name: 'CSV' }).check();
		// The default is the orders still to ship.
		let rows = mine(parseCsv(readFileSync((await download(page, 'Export CSV')).path, 'utf8')).slice(1));
		expect(rows.map((r) => at(r, 'Order Code'))).toEqual([paidOpen]);

		await page.getByRole('button', { name: 'None', exact: true }).first().click();
		await expect(page.getByText('Select at least one status')).toBeVisible();
		await expect(page.getByRole('button', { name: 'Export CSV' })).toBeDisabled();
		await page.getByRole('checkbox', { name: 'Shipped', exact: true }).check();
		rows = mine(parseCsv(readFileSync((await download(page, 'Export CSV')).path, 'utf8')).slice(1));
		expect(new Set(rows.map((r) => at(r, 'Order Code')))).toEqual(new Set([paidFulfilled]));

		// a date window entirely in the future matches nothing -> header only
		await page.locator('#ex-from').fill(new Date(Date.now() + 2 * 86400_000).toISOString().slice(0, 10));
		expect(parseCsv(readFileSync((await download(page, 'Export CSV')).path, 'utf8'))).toEqual([COLUMNS]);
	});

	test('XLSX: a real workbook, one row per order, only the chosen columns', async ({ page, api }) => {
		await openExport(page, api);
		await page.getByRole('button', { name: 'All', exact: true }).first().click();
		await page.getByRole('radio', { name: /One row per order/ }).check();
		await page.getByRole('checkbox', { name: 'Phone', exact: true }).uncheck();
		const file = await download(page, 'Export XLSX');
		expect(file.name).toMatch(FILE('xlsx'));

		const wb = new ExcelJS.Workbook();
		await wb.xlsx.readFile(file.path);
		const ws = wb.worksheets[0]!;
		const header = (ws.getRow(1).values as unknown[]).slice(1).map(String);
		expect(header).toContain('Items');
		expect(header).not.toContain('Phone');
		expect(header).not.toContain('SKU');
		const orders = new Map<string, ExcelJS.Row>();
		ws.eachRow((r, n) => { if (n > 1 && String(r.getCell(header.indexOf('Email') + 1).value).startsWith(u)) orders.set(String(r.getCell(1).value), r); });
		expect([...orders.keys()].sort()).toEqual([paidFulfilled, paidOpen].sort());
		const shipped = orders.get(paidFulfilled)!;
		expect(Number(shipped.getCell(header.indexOf('Order Total (USD)') + 1).value)).toBeCloseTo(67, 2);
		for (const sku of [SKU.tee, SKU.mug]) expect(String(shipped.getCell(header.indexOf('Items') + 1).value)).toContain(sku);
	});

	test('export endpoint reports the row count, cap value and capped flag (50k truncation itself is not exercised: it needs 50k rows)', async ({ api }) => {
		const res = await api.raw('GET', `/export/orders?q=${u}`);
		expect(res.status).toBe(200);
		expect(res.headers.get('x-export-rows')).toBe('3');
		expect(res.headers.get('x-export-capped')).toBe('0');
		const cols = await api.get<{ cap: number; defaults: string[] }>('/export/orders/columns');
		expect(cols.cap).toBe(50_000);
		expect(cols.defaults).toEqual(DEFAULT_COLUMNS);
	});
});
