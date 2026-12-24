import { useState } from 'react';
import { api } from '../../api';
import { useToast } from '../../components/Toast';
import { Dlg } from './Dlg';
import { fieldStatus, testedWith, wireMode, type CredStatus, type FieldDef, type KeyMode, type ProviderDef, type VerifyResult } from './model';

/**
 * Add or replace one credential. The key is tested with the provider first; only a pass is saved. A rejection
 * leaves the saved key untouched and shows the reason inline. The typed value is never echoed back. A provider that
 * tests two keys together gets both: the second may stay empty, and then the saved one is used. With no saved one there
 * is nothing to test yet, so the key is saved as it is and the page says it is not tested.
 */
export function KeyDialog({ def, mode, field, creds, invalidate, onClose }: {
  def: ProviderDef; mode: KeyMode; field: FieldDef; creds: CredStatus; invalidate: () => void; onClose: () => void;
}) {
  const toast = useToast();
  const [value, setValue] = useState('');
  const [others, setOthers] = useState<Record<string, string>>({});
  const [err, setErr] = useState('');
  const [busy, setBusy] = useState(false);
  const wire = wireMode(def.id, mode);
  const status = (key: string) => fieldStatus(creds, def.id, mode, key);
  const replacing = !!status(field.key)?.configured;
  const pair = testedWith(def, field).filter((k) => !status(k.key)?.envManaged);
  const waitsFor = pair.filter((k) => !others[k.key]?.trim() && !status(k.key)?.configured);
  const willTest = field.tested && waitsFor.length === 0;

  const go = async () => {
    if (busy) return;
    const v = value.trim();
    if (!v) { setErr('Paste the key first.'); return; }
    const fields: Record<string, string> = { [field.key]: v };
    for (const k of pair) { const o = others[k.key]?.trim(); if (o) fields[k.key] = o; }
    const kept = replacing ? ' Your current key is still in use.' : '';
    setBusy(true); setErr('');
    try {
      if (willTest) {
        const r = await api.post<VerifyResult>(`/payments/settings/${def.id}/${wire}/verify`, { fields });
        if (r.tested !== 'candidate') {
          setErr(`This server can't test a key before saving it, so nothing was saved.${kept}`);
          return;
        }
        if (!r.ok) {
          setErr(`${def.name} rejected ${Object.keys(fields).length > 1 ? 'these keys' : 'this key'}${r.error ? ` (${r.error})` : ''}.${kept} Check you copied all of it.`);
          return;
        }
      }
      await api.put(`/payments/settings/${def.id}/${wire}`, { fields });
      setValue(''); setOthers({});
      invalidate();
      toast.success(`${field.label} saved`, waitsFor.length ? `Ends in ${v.slice(-4)}. Add the ${waitsFor[0]!.label.toLowerCase()}, then test the connection.` : `Ends in ${v.slice(-4)}.`);
      onClose();
    } catch (e) {
      setErr(`Couldn't ${willTest ? 'test and ' : ''}save: ${(e as Error).message}${kept}`);
    } finally {
      setBusy(false);
    }
  };
  const enter = (e: { key: string; preventDefault: () => void }) => { if (e.key === 'Enter') { e.preventDefault(); void go(); } };

  // Closing while a key is being tested would leave it to be saved unseen.
  return (
    <Dlg open title={`${replacing ? 'Replace' : 'Add'} ${field.label.toLowerCase()}`} sub={`${def.name} · ${def.modeLabel[mode]}`} onClose={() => { if (!busy) onClose(); }} footer={
      <>
        <span className="sp" />
        <button className="btn" onClick={onClose} disabled={busy}>Cancel</button>
        <button className="btn pri" onClick={() => void go()} disabled={busy}>{busy ? (willTest ? 'Testing…' : 'Saving…') : willTest ? 'Test and save' : 'Save'}</button>
      </>
    }>
      <div className="fld">
        <label htmlFor="key-in">New {field.label.toLowerCase()}</label>
        <input id="key-in" className={`inp mono${err ? ' bad' : ''}`} type="password" autoComplete="off" spellCheck={false} autoFocus
          value={value} onChange={(e) => setValue(e.target.value)} aria-invalid={!!err} aria-describedby="key-err key-hint" onKeyDown={enter} />
        <span className="err" id="key-err" role="alert">{err}</span>
        <span className="hint" id="key-hint">
          {!field.tested ? 'Saved as entered. The connection test checks the other keys.'
            : willTest ? `We test the key with ${def.name} before saving.`
            : `${def.name} tests this key together with the ${waitsFor[0]!.label.toLowerCase()}. Without it, the key is saved but not tested.`}
          {replacing ? ' Your current key stays in use until the new one is saved.' : ''}
        </span>
      </div>
      {pair.map((k) => (
        <div className="fld" key={k.key}>
          <label htmlFor={`key-${k.key}`}>New {k.label.toLowerCase()} (optional)</label>
          <input id={`key-${k.key}`} className="inp mono" type="password" autoComplete="off" spellCheck={false} value={others[k.key] ?? ''}
            onChange={(e) => setOthers((o) => ({ ...o, [k.key]: e.target.value }))} aria-describedby={`key-${k.key}-hint`} onKeyDown={enter} />
          <span className="hint" id={`key-${k.key}-hint`}>{status(k.key)?.configured ? 'Leave empty to keep the saved one. Fill it in when both keys changed.' : 'Fill it in to test and save both at once.'}</span>
        </div>
      ))}
    </Dlg>
  );
}
