import { createContext, useCallback, useContext, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import type { User, UserManager } from "oidc-client-ts";
import { ApiScope } from "../api/ApiScope";
import { createApiFetch } from "../api/client";
import { deleteGuestSelf } from "../api/join";
import { cancelCurrentRide } from "../api/trips";
import { loadConfig } from "../config";
import * as guestSession from "./guestSession";
import { navigateTo, reloadPage } from "./navigation";
import { createUserManager, isAuthError, safeReturnTo, toAuthUser, type AuthUser } from "./oidc";

/** "ended" only happens in guest mode, after the server ended the guest session. */
type Status = "loading" | "anonymous" | "authenticated" | "ended" | "error";

/** Regular riders sign in through Keycloak (oidc); audience guests use tokens injected by join. */
export type AuthMode = "oidc" | "guest";

/** What useAuth returns. */
export interface AuthContextValue {
  mode: AuthMode;
  status: Status;
  /** True while the access token is expired and renewal keeps failing transiently. */
  renewing: boolean;
  user: AuthUser | null;
  /** Current access token; refresh forces a renewal, for when the server rejected the cached one. */
  accessToken: (opts?: { refresh?: boolean }) => Promise<string>;
  login: (returnTo?: string) => Promise<void>;
  /** Signs a regular rider out of Keycloak. A guest leaves: back to /ride as the Keycloak user if there is one, else to /join. */
  logout: () => Promise<void>;
  /** Finishes the redirect from Keycloak and resolves to the route to return to. */
  completeLogin: () => Promise<string>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

const OidcViewContext = createContext<AuthContextValue | null>(null);

const RETRY_BASE_MS = 2_000;
const RETRY_MAX_MS = 30_000;
/** Longest Leave waits for a valid token before it gives up on freeing the guest slot. */
const LEAVE_TOKEN_MS = 3_000;
/** Longest Leave waits for the guest's ride to be cancelled. */
const LEAVE_CANCEL_MS = 1_000;

/** Settles like p, or rejects once ms pass. */
function within<T>(p: Promise<T>, ms: number): Promise<T> {
  let timer: ReturnType<typeof setTimeout> | undefined;
  const timeout = new Promise<never>((_, reject) => {
    timer = setTimeout(() => reject(new Error(`timed out after ${ms} ms`)), ms);
  });
  return Promise.race([p, timeout]).finally(() => clearTimeout(timer));
}

function currentRoute(): string {
  const { pathname, search, hash } = window.location;
  return `${pathname}${search}${hash}`;
}

// The authorization code is single use, so a remount must reuse the
// in-flight exchange instead of starting another.
let callbackExchange: Promise<User | undefined> | undefined;

/**
 * Owns the rider's sessions. The OIDC session is loaded from storage and
 * renewed with the refresh token (one renewal at a time, retried with backoff
 * on transient failures); only an auth error with an expired token sends the
 * rider back to Keycloak. A guest session (guestSession) can coexist with it.
 * Children see the rider view (a stored guest first) through useAuth and
 * useApi; AuthSurface selects the OIDC-only view for a subtree.
 */
export function AuthProvider({ children }: { children: ReactNode }) {
  const [oidcStatus, setStatus] = useState<Status>("loading");
  const [oidcUser, setUser] = useState<AuthUser | null>(null);
  const [guest, setGuest] = useState(guestSession.load);
  const [renewing, setRenewing] = useState(false);
  const managerRef = useRef<UserManager | null>(null);
  const redirecting = useRef(false);
  const renewInflight = useRef<Promise<User | null> | null>(null);
  const [oidcSettled] = useState(() => {
    let resolve!: () => void;
    const promise = new Promise<void>((r) => (resolve = r));
    return { promise, resolve };
  });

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
      })
      .finally(() => {
        if (!cancelled) oidcSettled.resolve();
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
  }, [login, renewSession, oidcSettled]);

  useEffect(() => guestSession.subscribe(() => setGuest(guestSession.load())), []);

  const oidcAccessToken = useCallback(async (opts?: { refresh?: boolean }) => {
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

  // Decided per call so the callback stays stable across a join or a leave.
  const riderAccessToken = useCallback(
    (opts?: { refresh?: boolean }) => (guestSession.load() ? guestSession.accessToken(opts) : oidcAccessToken(opts)),
    [oidcAccessToken],
  );

  const oidcLogout = useCallback(async () => {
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

  const leave = useCallback(async () => {
    const leaving = guestSession.load();
    if (!leaving) return;
    // Decide only once the stored Keycloak session (if any) has loaded.
    await oidcSettled.promise;
    const user = await managerRef.current?.getUser();
    const signedIn = user != null && !user.expired;
    // Blocks RequireAuth's login() while the page navigates away.
    if (!signedIn) redirecting.current = true;
    const warn = (err: unknown) => console.warn("auth: failed to free the guest slot", err);
    try {
      // An expired token can only be refreshed while the session is still stored.
      const token = await within(guestSession.accessToken(), LEAVE_TOKEN_MS);
      const api = createApiFetch(() => Promise.resolve(token));
      // Before the guest is gone, or their ride would run on without them.
      await within(cancelCurrentRide(api), LEAVE_CANCEL_MS).catch((err: unknown) => console.warn("auth: ride not cancelled on leave", err));
      // Fired, not awaited: a slow or failed request must not strand the guest on the page.
      void deleteGuestSelf(api).catch(warn);
    } catch (err) {
      warn(err);
    }
    guestSession.clear();
    // A full load resets the stream and query cache for the next identity.
    navigateTo(signedIn ? "/ride" : guestSession.joinPath(leaving.code));
  }, [oidcSettled]);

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

  const oidc = useMemo<AuthContextValue>(
    () => ({
      mode: "oidc",
      status: oidcStatus,
      renewing,
      user: oidcUser,
      accessToken: oidcAccessToken,
      login,
      logout: oidcLogout,
      completeLogin,
    }),
    [oidcStatus, renewing, oidcUser, oidcAccessToken, login, oidcLogout, completeLogin],
  );

  const rider = useMemo<AuthContextValue>(() => {
    if (!guest) return { ...oidc, accessToken: riderAccessToken };
    return {
      mode: "guest",
      status: guest.ended ? "ended" : "authenticated",
      renewing: false,
      user: guest.ended ? null : { ...guest.guest, roles: [] },
      accessToken: riderAccessToken,
      login,
      logout: leave,
      completeLogin,
    };
  }, [guest, oidc, riderAccessToken, login, leave, completeLogin]);

  return (
    <OidcViewContext.Provider value={oidc}>
      <AuthView value={rider}>{children}</AuthView>
    </OidcViewContext.Provider>
  );
}

/** Provides one auth view to useAuth, and an ApiFetch bound to that view's token to useApi. */
function AuthView({ value, children }: { value: AuthContextValue; children: ReactNode }) {
  return (
    <AuthContext.Provider value={value}>
      <ApiScope token={value.accessToken}>{children}</ApiScope>
    </AuthContext.Provider>
  );
}

const ENDED = "ended";

/** Who the rider view is for: a live guest's id, "ended", or null for the Keycloak user. */
function riderIdentity(record: guestSession.GuestRecord | null): string | null {
  if (!record) return null;
  return record.ended ? ENDED : record.guest.id;
}

/**
 * Selects the session its subtree sees through useAuth and useApi. With
 * `oidcOnly` it is the Keycloak session alone and any stored guest is
 * ignored; the root uses it for /ops/* and /callback. Otherwise it is the
 * rider view, and when another tab changes who that is (a guest joins, leaves
 * or is replaced) the page reloads, so a stream, cache or request never mixes
 * two identities. Token refreshes and a session ending do not reload.
 */
export function AuthSurface({ oidcOnly, children }: { oidcOnly: boolean; children: ReactNode }) {
  const oidc = useContext(OidcViewContext);
  const rider = useContext(AuthContext);
  if (!oidc || !rider) throw new Error("AuthSurface must be used inside AuthProvider");

  useEffect(() => {
    if (oidcOnly) return;
    let seen = riderIdentity(guestSession.load());
    return guestSession.subscribe((external) => {
      const next = riderIdentity(guestSession.load());
      const changed = next !== seen && next !== ENDED;
      seen = next;
      if (external && changed) reloadPage();
    });
  }, [oidcOnly]);

  // Always the same element, so a navigation that flips `oidcOnly` never remounts the subtree.
  return <AuthView value={oidcOnly ? oidc : rider}>{children}</AuthView>;
}

/** The session state and actions from AuthProvider; throws outside it. */
export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) throw new Error("useAuth must be used inside AuthProvider");
  return ctx;
}
