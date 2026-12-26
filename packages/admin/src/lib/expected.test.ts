import { expect, it } from 'vitest';
import { over } from './expected';

it('sends what was loaded for the fields of the save, and for no other', () => {
  expect(over({ name: 'New', code: 'std' }, { id: '1', name: 'Old', code: 'std', enabled: true })).toEqual({ name: 'New', code: 'std', expected: { name: 'Old', code: 'std' } });
});

it('a value that was empty is null, a field the page did not load is left out', () => {
  expect(over({ description: 'x', position: 1 }, { description: undefined })).toEqual({ description: 'x', position: 1, expected: { description: null } });
  expect(over({ name: 'x' }, undefined)).toEqual({ name: 'x' });
});
