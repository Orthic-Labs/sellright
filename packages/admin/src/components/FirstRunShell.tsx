import type { ReactNode } from 'react';
import { SiteScene } from './SiteScene';
import type { Kind } from './SiteKind';

const SHOP: Kind = { portfolio: false, selling: true };

/** The page of the first run: the whole window, without the admin's menu. On the left what is asked, on a wide window
 *  the site it makes on the right. */
export function FirstRunShell({ title, intro, children, leave, site = { kind: SHOP, name: '' } }: {
  title: string; intro?: ReactNode; leave?: ReactNode; children: ReactNode; site?: { kind: Kind; name: string; currency?: string; address?: string };
}) {
  return (
    <main className="min-h-full bg-canvas lg:grid lg:h-full lg:grid-cols-[minmax(30rem,5fr)_7fr]">
      <div className="flex min-h-dvh flex-col px-5 py-6 sm:px-10 lg:h-full lg:min-h-0 lg:overflow-y-auto">
        <div className="flex items-center gap-2">
          <img src={`${import.meta.env.BASE_URL}favicon.svg`} alt="" width="26" height="26" />
          <span className="font-display text-base font-semibold tracking-tight">SellRight</span>
          {leave && <span className="ml-auto text-sm">{leave}</span>}
        </div>
        <div className="mx-auto my-auto w-full max-w-md py-4">
          <h1 className="font-display text-2xl font-semibold tracking-tight">{title}</h1>
          {intro && <p className="mt-1 text-sm text-gray-500">{intro}</p>}
          <div className="mt-5">{children}</div>
        </div>
      </div>
      <div className="hidden place-items-center overflow-hidden bg-shell p-10 lg:grid" aria-hidden="true">
        <div className="w-full max-w-3xl">
          <div className="overflow-hidden rounded-xl bg-white shadow-modal">
            <div className="flex h-9 items-center gap-1.5 px-3.5" style={{ background: '#ece7e3' }}>
              {[0, 1, 2].map((i) => <span key={i} className="h-2.5 w-2.5 rounded-full" style={{ background: '#cbc2bb' }} />)}
              <span className="mx-auto w-1/2 truncate rounded-md bg-white px-3 py-0.5 text-center text-xs" style={{ color: '#6a5f58' }}>{site.address || '\u00a0'}</span>
            </div>
            <SiteScene kind={site.kind} name={site.name} currency={site.currency} />
          </div>
          <p className="mt-4 text-center text-xs" style={{ color: '#b9aea6' }}>An example. You add your own pictures and words in the admin; a site that was designed for you keeps its design.</p>
        </div>
      </div>
    </main>
  );
}
