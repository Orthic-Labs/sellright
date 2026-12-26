import { Check } from 'lucide-react';
import { SiteScene } from './SiteScene';

/** What a site is: a shop, or a portfolio that may sell as well. Used by the first setup and by Settings. */
export interface Kind { portfolio: boolean; selling: boolean }

const KINDS = [
  { value: 'shop', portfolio: false, title: 'Online shop', text: 'Products, cart and checkout' },
  { value: 'portfolio', portfolio: true, title: 'Portfolio', text: 'Galleries of your pictures' },
] as const;

export function SiteKind({ kind, disabled, onKind, onSelling }: {
  kind: Kind; disabled?: boolean; onKind: (portfolio: boolean) => void; onSelling: (selling: boolean) => void;
}) {
  return (
    <fieldset className="max-w-md" disabled={disabled}>
      <legend className="sr-only">Kind of site</legend>
      <div className="grid grid-cols-2 gap-3">
        {KINDS.map((k) => {
          const chosen = kind.portfolio === k.portfolio;
          return (
            <label key={k.value} className={`relative block cursor-pointer overflow-hidden rounded-xl border bg-surface text-sm transition-shadow has-[:focus-visible]:ring-2 has-[:focus-visible]:ring-accent/50 ${chosen ? 'border-brand ring-1 ring-brand' : 'border-line-strong hover:shadow-card-hover'}`}>
              <input type="radio" className="sr-only" name="kind" value={k.value} checked={chosen} onChange={() => onKind(k.portfolio)} />
              <SiteScene kind={{ portfolio: k.portfolio, selling: !k.portfolio }} name="" className="aspect-[16/8] border-b border-line" />
              {chosen && <span className="absolute bottom-2.5 right-2.5 grid h-5 w-5 place-items-center rounded-full bg-accent text-accent-on" aria-hidden="true"><Check size={13} strokeWidth={3} /></span>}
              <span className="block py-2.5 pl-3 pr-9"><span className="block font-medium">{k.title}</span><span className="block text-xs text-gray-500">{k.text}</span></span>
            </label>
          );
        })}
      </div>
      {kind.portfolio && (
        <label className="mt-3 flex cursor-pointer items-start gap-2.5 text-sm">
          <input type="checkbox" className="mt-0.5 h-4 w-4 accent-accent" name="selling" checked={kind.selling} onChange={(e) => onSelling(e.target.checked)} />
          <span><span className="block font-medium">I also sell prints, downloads or other products</span><span className="block text-xs text-gray-500">Adds a shop, a cart and a checkout.</span></span>
        </label>
      )}
    </fieldset>
  );
}
