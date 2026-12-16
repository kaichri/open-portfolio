import { useEffect, useState, type FormEvent } from 'react';
import { Coins } from 'lucide-react';
import { ApiProblemError } from '@/lib/api';
import { useAuth } from '@/lib/auth';
import { sanitizeNextPath } from '@/lib/nextPath';

export function LoginPage({ next, reason }: { next?: string; reason?: string }) {
  const auth = useAuth();
  const target = sanitizeNextPath(next);
  const [username, setUsername] = useState('owner');
  const [password, setPassword] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (auth.status === 'authenticated') {
      window.location.replace(target);
    }
  }, [auth.status, target]);

  const onSubmit = async (e: FormEvent) => {
    e.preventDefault();
    if (submitting) return;
    setSubmitting(true);
    setError(null);
    try {
      await auth.login(username, password);
      window.location.replace(target);
    } catch (err) {
      if (err instanceof ApiProblemError && err.status === 429) {
        setError('Zu viele Anmeldeversuche. Bitte warte kurz und versuche es erneut.');
      } else if (err instanceof ApiProblemError && err.status === 401) {
        setError('Anmeldung fehlgeschlagen. Bitte Benutzername und Passwort prüfen.');
      } else {
        setError('Anmeldung derzeit nicht möglich. Bitte versuche es erneut.');
      }
      setSubmitting(false);
    }
  };

  const sessionExpired = reason === 'expired' || auth.expired;

  return (
    <main className="flex min-h-screen items-center justify-center bg-[var(--op-bg)] px-4 py-10 text-[var(--op-text)]">
      <div className="w-full max-w-sm rounded-[12px] border border-[var(--op-divider)] bg-[var(--op-surface)] p-6 shadow-sm">
        <div className="mb-5 flex items-center gap-2.5">
          <div className="flex h-9 w-9 items-center justify-center rounded-[8px] bg-[var(--op-accent-soft)] text-[var(--op-accent)]">
            <Coins className="h-5 w-5" aria-hidden="true" />
          </div>
          <div>
            <div className="text-[16px] font-bold tracking-[-0.02em]">OpenPortfolio</div>
            <div className="text-[12px] text-[var(--op-muted)]">Private Vermögensübersicht</div>
          </div>
        </div>

        <h1 className="text-[20px] font-bold tracking-[-0.02em]">Anmeldung</h1>
        <p className="mt-1 text-[12.5px] text-[var(--op-muted)]">Einzelbenutzerzugang für den Eigentümer.</p>

        {sessionExpired && !error && (
          <p
            role="status"
            className="mt-4 rounded-[8px] border border-[var(--op-warning)]/30 bg-[var(--op-warning-soft)] px-3 py-2 text-[12.5px] text-[var(--op-warning)]"
          >
            Deine Sitzung ist abgelaufen. Bitte melde dich erneut an.
          </p>
        )}

        <form onSubmit={(e) => void onSubmit(e)} className="mt-4 space-y-3.5" noValidate>
          <div>
            <label htmlFor="login-username" className="mb-1 block text-[12.5px] font-medium">
              Benutzername
            </label>
            <input
              id="login-username"
              name="username"
              type="text"
              autoComplete="username"
              autoCapitalize="none"
              spellCheck={false}
              required
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              className="min-h-[40px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 text-[13.5px]"
            />
          </div>
          <div>
            <label htmlFor="login-password" className="mb-1 block text-[12.5px] font-medium">
              Passwort
            </label>
            <input
              id="login-password"
              name="password"
              type="password"
              autoComplete="current-password"
              required
              autoFocus
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              className="min-h-[40px] w-full rounded-[6px] border border-[var(--op-divider)] bg-[var(--op-bg)] px-3 text-[13.5px]"
            />
          </div>

          {error && (
            <p
              role="alert"
              className="rounded-[8px] border border-[var(--op-negative)]/30 bg-[var(--op-negative-soft)] px-3 py-2 text-[12.5px] text-[var(--op-negative)]"
            >
              {error}
            </p>
          )}

          <button
            type="submit"
            disabled={submitting || !username.trim() || password.length === 0}
            className="min-h-[40px] w-full rounded-[6px] bg-[#2563EB] px-4 text-[13.5px] font-medium text-white transition-colors hover:bg-[#1D4ED8] disabled:opacity-45"
          >
            {submitting ? 'Anmeldung läuft…' : 'Anmelden'}
          </button>
        </form>

        <p className="mt-4 text-[11.5px] leading-relaxed text-[var(--op-muted)]">
          Die Sitzung endet automatisch. Zugangsdaten werden ausschließlich verschlüsselt geprüft und niemals angezeigt.
        </p>
      </div>
    </main>
  );
}
