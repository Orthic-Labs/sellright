import { expect, it } from 'vitest';
import type { CollectionRow } from '../api';
import { dayOf, nameOrder, newestFirst, siblings, tree } from './collection-order';

const row = (id: string, parentId: string | null = null, position?: number, name = id): CollectionRow => ({ id, slug: id, name, parentId, products: 0, ...(position === undefined ? {} : { position }) });

it('lists every collection under its parent, placed ones first', () => {
  const rows = [row('a'), row('a1', 'a'), row('a2', 'a', 0), row('b', null, 1), row('c', null, 0), row('x', 'y'), row('y', 'x')];
  expect(tree(rows).map((r) => `${r.id} ${r.depth}`)).toEqual(['c 0', 'b 0', 'a 0', 'a2 1', 'a1 1', 'x 0', 'y 0']);
  expect(siblings(rows, 'a').map((r) => r.id)).toEqual(['a2', 'a1']);
});

it('reads a day in a name', () => {
  expect(['27.07.2024', 'Fair 7-8-2023, evening', '2024-07-27', '03/04/2024', '45.13.2024', 'Route 66', '127.07.20245'].map(dayOf)).toEqual([20240727, 20230807, 20240727, null, null, null, null]);
});

it('sorts by day and by name', () => {
  const rows = ['27.07.2024', 'Portraits', '03.08.2024', '30.12.2023', 'Day 10', 'Day 2'].map((n) => row(n));
  expect(newestFirst(rows).map((r) => r.name)).toEqual(['03.08.2024', '27.07.2024', '30.12.2023', 'Day 2', 'Day 10', 'Portraits']);
  expect(nameOrder(rows.slice(4)).map((r) => r.name)).toEqual(['Day 2', 'Day 10']);
});
