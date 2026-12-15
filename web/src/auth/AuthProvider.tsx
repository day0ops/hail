import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { User, UserManager } from "oidc-client-ts";
import { setTokenProvider } from "../api/client";
import { loadConfig } from "../config";
import { createUserManager, isAuthError, safeReturnTo, toAuthUser, type AuthUser } from "./oidc";

type Status = "loading" | "anonymous" | "authenticated" | "error";

/** What useAuth returns. */
export interface AuthContextValue {
  status: Status;
  /** True while the access token is expired and renewal keeps failing transiently. */
  renewing: boolean;
  user: AuthUser | null;
  /** Current access token; refresh forces a renewal, for when the server rejected the cached one. */
  accessToken: (opts?: { refresh?: boolean }) => Promise<string>;
  login: (returnTo?: string) => Promise<void>;
  logout: () => Promise<void>;
  /** Finishes the redirect from Keycloak and resolves to the route to return to. */
  completeLogin: () => Promise<string>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

const RETRY_BASE_MS = 2_000;
const RETRY_MAX_MS = 30_000;

function currentRoute(): string {
  const { pathname, search, hash } = window.location;
  return `${pathname}${search}${hash}`;
}

// The authorization code is single use, so a remount must reuse the
// in-flight exchange instead of starting another.
let callbackExchange: Promise<User | undefined> | undefined;

/**
 * Owns the rider's OIDC session: loads it from storage, renews it with the
 * refresh token (one renewal at a time, retried with backoff on transient
 * failures) and registers `accessToken` as apiFetch's token provider. Only an
 * auth error with an expired token sends the rider back to Keycloak.
 */
export function AuthProvider({ children }: { children: ReactNode }) {
  const [status, setStatus] = useState<Status>("loading");
  const [user, setUser] = useState<AuthUser | null>(null);
  const [renewing, setRenewing] = useState(false);
  const managerRef = useRef<UserManager | null>(null);
  const redirecting = useRef(false);
  const renewInflight = useRef<Promise<User | null> | null>(null);

  // One refresh at a time: concurrent callers share it, because a second
  // refresh with the same refresh token can be rejected and log the rider out.
  const renewSession = useCallback((): Promise<User | null> => {
    const manager = managerRef.current;
    if (!manager) return Promise.reject(new Error("auth: not initialised"));
    renewInflight.current ??= manager.signinSilent().finally(() => {
      renewInflight.current = null;
    });
    return renewInflight.current;
  }, []);

  const login = useCallback(async (returnTo: string = currentRoute()) => {
    const manager = managerRef.current;
    if (!manager || redirecting.current) return;
    redirecting.current = true;
    await manager.signinRedirect({ state: { returnTo } });
  }, []);

  useEffect(() => {
    let cancelled = false;
    let manager: UserManager | undefined;
    let retryTimer: ReturnType<typeof setTimeout> | undefined;
    let attempt = 0;
    // Bumped whenever renew state resets, so a failure handler that was
    // awaiting getUser() knows its result is stale.
    let generation = 0;

    const resetRenew = () => {
      generation += 1;
      clearTimeout(retryTimer);
      attempt = 0;
      setRenewing(false);
    };
    const onLoaded = (u: User) => {
      resetRenew();
      setUser(toAuthUser(u));
      setStatus("authenticated");
    };
    const onUnloaded = () => {
      resetRenew();
      setUser(null);
      setStatus("anonymous");
    };

    // A failed renew must not end a session whose token is still valid, and a
    // network blip must never log anyone out: only an auth error with an
    // expired token goes back to Keycloak. Everything else retries with
    // capped backoff.
    const onRenewFailure = async (err: unknown) => {
      if (cancelled || !manager) return;
      console.warn("auth: token renew failed", err);
      const seen = generation;
      const current = await manager.getUser();
      if (cancelled || seen !== generation) return;
      if ((!current || current.expired) && isAuthError(err)) {
        onUnloaded();
        void login();
        return;
      }
      setRenewing(!current || current.expired === true);
      const delay = Math.min(RETRY_BASE_MS * 2 ** attempt, RETRY_MAX_MS);
      attempt += 1;
      clearTimeout(retryTimer);
      retryTimer = setTimeout(renew, delay);
    };

    const renew = () => {
      renewSession().catch(onRenewFailure);
    };

    loadConfig()
      .then(async (cfg) => {
        if (cancelled) return;
        manager = createUserManager(cfg);
        managerRef.current = manager;
        manager.events.addUserLoaded(onLoaded);
        manager.events.addUserUnloaded(onUnloaded);
        manager.events.addSilentRenewError(onRenewFailure);
        manager.events.addAccessTokenExpired(renew);

        const existing = await manager.getUser();
        if (cancelled) return;
        if (existing && !existing.expired) onLoaded(existing);
        else setStatus("anonymous");
      })
      .catch((err: unknown) => {
        console.error("auth: init failed", err);
        if (!cancelled) setStatus("error");
      });

    return () => {
      cancelled = true;
      clearTimeout(retryTimer);
      if (manager) {
        manager.events.removeUserLoaded(onLoaded);
        manager.events.removeUserUnloaded(onUnloaded);
        manager.events.removeSilentRenewError(onRenewFailure);
        manager.events.removeAccessTokenExpired(renew);
        manager.stopSilentRenew();
        if (managerRef.current === manager) managerRef.current = null;
      }
    };
  }, [login, renewSession]);

  const accessToken = useCallback(async (opts?: { refresh?: boolean }) => {
    const manager = managerRef.current;
    if (!manager) throw new Error("auth: not initialised");
    const current = await manager.getUser();
    if (current && !current.expired && !opts?.refresh) return current.access_token;

    try {
      const renewed = await renewSession();
      if (renewed) return renewed.access_token;
    } catch (err) {
      if (isAuthError(err)) await login();
      throw err;
    }
    await login();
    throw new Error("auth: no session");
  }, [login, renewSession]);

  useEffect(() => {
    setTokenProvider(accessToken);
    return () => setTokenProvider(undefined);
  }, [accessToken]);

  const logout = useCallback(async () => {
    const manager = managerRef.current;
    if (!manager) return;
    // signoutRedirect drops the stored user first; without this, RequireAuth
    // sees "anonymous" and its login() redirect beats the logout navigation.
    redirecting.current = true;
    try {
      await manager.signoutRedirect();
    } catch (err) {
      redirecting.current = false;
      throw err;
    }
  }, []);

  const completeLogin = useCallback(async () => {
    const manager = managerRef.current;
    if (!manager) throw new Error("auth: not initialised");
    callbackExchange ??= manager.signinCallback();
    try {
      const u = await callbackExchange;
      return safeReturnTo(u?.state && (u.state as { returnTo?: unknown }).returnTo);
    } finally {
      callbackExchange = undefined;
    }
  }, []);

  const value = useMemo(
    () => ({ status, renewing, user, accessToken, login, logout, completeLogin }),
    [status, renewing, user, accessToken, login, logout, completeLogin],
  );
  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

/** The session state and actions from AuthProvider; throws outside it. */
export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error("useAuth must be used inside AuthProvider");
  return ctx;
}
