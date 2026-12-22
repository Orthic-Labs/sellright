/** The TypeScript engine beside the Go engine on one database: it answers the steps internal/licensing/replay gives it. */
import { it } from 'vitest';
import { recorder } from './licensing-lib.vec.js';
import { verifiers } from './storekit-lib.vec.js';
import { _setStoreKitVerifierOverrideForTests } from '../src/licensing/storekit-config.js';

it('serves', async () => {
  _setStoreKitVerifierOverrideForTests((bundle) => verifiers(bundle, 1234567890));
  const r = await recorder(); await r.serve(Number(process.env.SHARED_PORT)); await r.end();
});
