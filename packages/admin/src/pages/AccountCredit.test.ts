import { expect, it } from 'vitest';
import { parseCreditRows } from './AccountCredit';

it('bulk credit takes plain amounts only: a comma inside one is not the end of it', () => {
  expect(parseCreditRows('a@x.test, 25.50\n\nb@x.test\t10')).toEqual([{ email: 'a@x.test', amountCents: 2550 }, { email: 'b@x.test', amountCents: 1000 }]);
  for (const bad of ['a@x.test, 1,500', 'a@x.test, 25,50', 'a@x.test\t1,500', 'a@x.test', ', 5', 'a@x.test, 0', '']) expect(() => parseCreditRows(bad), bad).toThrow();
});
