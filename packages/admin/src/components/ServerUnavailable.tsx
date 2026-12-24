import { hub } from '../api';
import { adminHref } from '../lib/base-path';
import { ErrorState } from './ui';

/** The server did not answer: not the same as being signed out, so no sign-in form is offered. */
export function ServerUnavailable({ onRetry }: { onRetry: () => void }) {
  return (
    <main className="h-full grid place-items-center bg-canvas p-4">
      <div className="card w-full max-w-sm" role="alert">
        <ErrorState title="The server is not answering" message="Your sign-in and your data are not affected. It may be restarting; try again in a moment." onRetry={onRetry} />
        {hub.slot && (
          <p className="pb-6 text-center text-sm">
            <button type="button" className="text-brand hover:underline" onClick={() => { hub.slot = null; location.assign(adminHref('/accounts')); }}>Back to saved accounts</button>
          </p>
        )}
      </div>
    </main>
  );
}
