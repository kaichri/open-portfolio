import { createContext, useCallback, useContext, useEffect, useMemo, useState, type ReactNode } from 'react';
import { useQueryClient } from '@tanstack/react-query';
import {
  fetchAuthSession,
  loginOwner,
  logoutOwner,
  setCsrfToken,
  setUnauthorizedHandler,
  type AuthSessionDTO,
} from '@/lib/api';

export type AuthStatus = 'loading' | 'authenticated' | 'unauthenticated';

export interface AuthContextValue {
  status: AuthStatus;
  username: string | null;
  expiresAt: string | null;
  expired: boolean;
  login: (username: string, password: string) => Promise<void>;
  logout: () => Promise<void>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

export function AuthProvider({ children }: { children: ReactNode }) {
  const queryClient = useQueryClient();
  const [status, setStatus] = useState<AuthStatus>('loading');
  const [username, setUsername] = useState<string | null>(null);
  const [expiresAt, setExpiresAt] = useState<string | null>(null);
  const [expired, setExpired] = useState(false);

  const applySession = useCallback((session: AuthSessionDTO) => {
    if (session.authenticated) {
      setCsrfToken(session.csrfToken ?? '');
      setUsername(session.username ?? 'owner');
      setExpiresAt(session.expiresAt ?? null);
      setExpired(false);
      setStatus('authenticated');
      return;
    }
    setCsrfToken('');
    setUsername(null);
    setExpiresAt(null);
    setExpired(Boolean(session.expired));
    setStatus('unauthenticated');
  }, []);

  useEffect(() => {
    let active = true;
    fetchAuthSession()
      .then((session) => {
        if (active) applySession(session);
      })
      .catch(() => {
        if (active) {
          setCsrfToken('');
          setUsername(null);
          setExpiresAt(null);
          setStatus('unauthenticated');
        }
      });
    return () => {
      active = false;
    };
  }, [applySession]);

  useEffect(() => {
    setUnauthorizedHandler(() => {
      setCsrfToken('');
      queryClient.clear();
      setUsername(null);
      setExpiresAt(null);
      setExpired(true);
      setStatus('unauthenticated');
    });
    return () => setUnauthorizedHandler(null);
  }, [queryClient]);

  const login = useCallback(
    async (user: string, password: string) => {
      const session = await loginOwner(user, password);
      applySession(session);
    },
    [applySession],
  );

  const logout = useCallback(async () => {
    try {
      await logoutOwner();
    } catch {
      // Local session state is cleared regardless of network/logout errors.
    }
    setCsrfToken('');
    queryClient.clear();
    setUsername(null);
    setExpiresAt(null);
    setExpired(false);
    setStatus('unauthenticated');
  }, [queryClient]);

  const value = useMemo<AuthContextValue>(
    () => ({ status, username, expiresAt, expired, login, logout }),
    [status, username, expiresAt, expired, login, logout],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) {
    throw new Error('useAuth must be used within AuthProvider');
  }
  return ctx;
}
