/** What a site is: a shop, or a portfolio that may sell as well. Used by the first setup and by Settings. */
export interface Kind { portfolio: boolean; selling: boolean }

const KINDS = [
  { value: 'shop', portfolio: false, title: 'An online shop', text: 'Products, a cart and a checkout. Galleries too, if you like.' },
  { value: 'portfolio', portfolio: true, title: 'A portfolio', text: 'Galleries of your pictures.' },
] as const;

export function SiteKind({ kind, disabled, onKind, onSelling }: {
  kind: Kind; disabled?: boolean; onKind: (portfolio: boolean) => void; onSelling: (selling: boolean) => void;
}) {
  return (
    <fieldset className="stack-y-2" disabled={disabled}>
      <legend className="sr-only">Kind of site</legend>
      {KINDS.map((k) => {
        const chosen = kind.portfolio === k.portfolio;
        return (
          <div key={k.value} className={`panel border p-3 text-sm ${chosen ? 'border-brand' : 'border-line'}`}>
            <label className="flex items-start gap-3 cursor-pointer">
              <input type="radio" className="mt-0.5" name="kind" value={k.value} checked={chosen} onChange={() => onKind(k.portfolio)} />
              <span><span className="font-medium">{k.title}</span><span className="block text-gray-500">{k.text}</span></span>
            </label>
            {k.portfolio && chosen && (
              <label className="flex items-start gap-3 cursor-pointer mt-3 ml-7">
                <input type="checkbox" className="mt-0.5" name="selling" checked={kind.selling} onChange={(e) => onSelling(e.target.checked)} />
                <span>
                  <span className="font-medium">I also sell prints, downloads or other products</span>
                  <span className="block text-gray-500">Adds a shop, a cart and a checkout to the portfolio.</span>
                </span>
              </label>
            )}
          </div>
        );
      })}
    </fieldset>
  );
}
