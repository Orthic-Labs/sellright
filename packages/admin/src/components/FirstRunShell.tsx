import type { ReactNode } from 'react';

/** The frame of the first-run screens: one centred card under the product name. `inApp`: shown inside the signed-in
 *  layout, which already has the page's main landmark. */
export function FirstRunShell({ title, children, inApp = false }: { title: string; children: ReactNode; inApp?: boolean }) {
  const Frame = inApp ? 'div' : 'main';
  return (
    <Frame className="min-h-full grid place-items-center bg-canvas p-4">
      <div className={`w-full ${inApp ? 'max-w-md' : 'max-w-sm'}`}>
        <div className="flex items-center justify-center gap-2 mb-6">
          <div className="h-7 w-7 rounded-sm bg-brand" aria-hidden="true" />
          <span className="text-lg font-semibold tracking-tight">SellRight</span>
        </div>
        <div className="card p-6">
          <h1 className="text-base font-semibold">{title}</h1>
          {children}
        </div>
      </div>
    </Frame>
  );
}
