import { createContext, useContext, useEffect, useState, type ReactNode } from 'react';
import { api, auth, hub, type Me, type StoreAccess } from './api';
import { isOutage } from './lib/api-error';
import { adminHref } from './lib/base-path';

interface AuthState {
  loading: boolean;
  me: Me | null;
  /** The server did not answer who is signed in: neither signed in nor signed out. */
  unavailable: boolean;
  store: StoreAccess | null;
  stores: StoreAccess[];
  setStore: (slug: string) => void;
  refresh: () => Promise<void>;
  logout: () => Promise<void>;
}

const Ctx = createContext<AuthState | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const [loading, setLoading] = useState(true);
  const [me, setMe] = useState<Me | null>(null);
  const [unavailable, setUnavailable] = useState(false);
  const [storeSlug, setStoreSlug] = useState<string | null>(auth.store);

  async function refresh() {
    if (unavailable && !me) setLoading(true); // trying again from the "not answering" screen
    // Auth is the httpOnly session cookie; /me 401s if not signed in.
    try {
      const data = await api.get<Me>('/me');
      setMe(data);
      setUnavailable(false);
      const valid = data.stores.find((s) => s.slug === auth.store) ?? data.stores[0];
      if (valid) { auth.store = valid.slug; setStoreSlug(valid.slug); }
    } catch (e) {
      // An outage says nothing about the session: whoever was signed in stays signed in.
      const outage = isOutage(e);
      setUnavailable(outage);
      if (!outage) setMe(null);
    } finally {
      setLoading(false);
    }
  }

  useEffect(() => { void refresh(); /* eslint-disable-next-line */ }, []);

  function setStore(slug: string) { auth.store = slug; setStoreSlug(slug); }

  async function logout() {
    // #355: working as a saved account, "sign out" leaves it (it stays saved) and returns to this server's sign-in.
    if (hub.slot) { hub.slot = null; auth.store = null; location.assign(adminHref('/')); return; }
    try { await api.post('/logout'); } catch { /* ignore */ }
    auth.store = null;
    setMe(null); setStoreSlug(null);
    location.assign(adminHref('/login'));
  }

  const store = me?.stores.find((s) => s.slug === storeSlug) ?? me?.stores[0] ?? null;

  return (
    <Ctx.Provider value={{ loading, me, unavailable, store, stores: me?.stores ?? [], setStore, refresh, logout }}>
      {children}
    </Ctx.Provider>
  );
}

export function useAuth() {
  const v = useContext(Ctx);
  if (!v) throw new Error('useAuth outside provider');
  return v;
}
