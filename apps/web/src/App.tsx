import { useCallback, useEffect, useState } from 'react';
import { NotPaired, PairPage } from './components/PairPage';
import { Me, Workspace } from './components/Workspace';

type Auth = { state: 'loading' } | { state: 'anon' } | { state: 'ok'; me: Me } | { state: 'error' };

export function App() {
  const [route, setRoute] = useState(location.pathname);
  const [auth, setAuth] = useState<Auth>({ state: 'loading' });

  const load = useCallback(async () => {
    try {
      const r = await fetch('/api/me', { credentials: 'same-origin' });
      const body = await r.json();
      setAuth(body.authenticated ? { state: 'ok', me: body as Me } : { state: 'anon' });
    } catch {
      setAuth({ state: 'error' });
    }
  }, []);

  useEffect(() => {
    if (route !== '/pair') load();
  }, [route, load]);

  const paired = useCallback(() => {
    history.replaceState(null, '', '/');
    setRoute('/');
  }, []);

  const signedOut = useCallback(() => setAuth({ state: 'anon' }), []);

  if (route === '/pair') return <PairPage onPaired={paired} />;
  if (auth.state === 'loading') return <div className="center-page muted">Loading…</div>;
  if (auth.state === 'error')
    return (
      <div className="center-page">
        <div className="card">
          <p className="error">Cannot reach Termvim on your Mac.</p>
          <button onClick={load}>Retry</button>
        </div>
      </div>
    );
  if (auth.state === 'anon') return <NotPaired />;
  return <Workspace me={auth.me} onSignedOut={signedOut} />;
}
