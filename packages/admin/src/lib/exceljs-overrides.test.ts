// pnpm-workspace.yaml forces uuid and unzipper past exceljs's ranges; this runs the two exceljs paths that load them.
import ExcelJS from 'exceljs';
import { Readable } from 'node:stream';
import { describe, expect, it } from 'vitest';

describe('exceljs with the forced uuid and unzipper', () => {
  it('writes a data bar (uuid) and reads the file back as a stream (unzipper)', async () => {
    const book = new ExcelJS.Workbook();
    const sheet = book.addWorksheet('Orders');
    sheet.addRows([['code', 'total'], ['A-1', 5], ['A-2', 7]]);
    sheet.addConditionalFormatting({
      ref: 'B2:B3',
      rules: [{ type: 'dataBar', priority: 1, cfvo: [{ type: 'min' }, { type: 'max' }] } as ExcelJS.DataBarRuleType],
    });
    const bytes = await book.xlsx.writeBuffer();

    const reader = new ExcelJS.stream.xlsx.WorkbookReader(Readable.from([Buffer.from(bytes)]), {
      sharedStrings: 'cache',
      worksheets: 'emit',
    });
    const rows: unknown[][] = [];
    for await (const worksheet of reader) {
      for await (const row of worksheet) rows.push((row.values as unknown[]).slice(1));
    }
    expect(rows).toEqual([['code', 'total'], ['A-1', 5], ['A-2', 7]]);

    const loaded = await new ExcelJS.Workbook().xlsx.load(bytes);
    expect(JSON.stringify(loaded.getWorksheet('Orders')!.model)).toContain('dataBar');
  });
});
