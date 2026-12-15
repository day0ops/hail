import { ApiError } from "../api/client";
import { refreshGuest, type Guest, type GuestTokens } from "../api/join";

/** localStorage key for the guest session; guest tokens live nowhere else. */
export const STORAGE_KEY = "hail.guest";

/** A joined guest: their tokens, identity and the join code they used. */
export interface ActiveGuest {
  ended: false;
  code: string;
  guest: Guest;
  accessToken: string;
  refreshToken: string;
  /** Epoch ms after which the access token counts as expired, ahead of its real expiry. */
  expiresAt: number;
}

/** A guest whose session the server ended; only the code survives, for "Join again". */
export interface EndedGuest {
  ended: true;
  code: string;
}

/** What `load` returns: the stored guest session, live or ended. */
export type GuestRecord = ActiveGuest | EndedGuest;

/** Thrown by `accessToken` once the server has ended the guest session. */
export class GuestSessionEndedError extends Error {
  constructor() {
    super("guest: session ended");
    this.name = "GuestSessionEndedError";
  }
}

const EXPIRY_SKEW_MS = 30_000;

const listeners = new Set<(external: boolean) => void>();
let inflight: Promise<ActiveGuest> | null = null;
// The token a forced refresh produced. Forcing again on it cannot help (the
// server rejects fresh tokens too), so it waits for the next expiry instead.
let forcedToken: string | null = null;

function isGuest(v: unknown): v is Guest {
  const g = v as Guest | null;
  return typeof g === "object" && g !== null && typeof g.id === "string" && typeof g.name === "string" && typeof g.tier === "string";
}

function parse(raw: string | null): GuestRecord | null {
  if (!raw) return null;
  let v: Partial<ActiveGuest> | Partial<EndedGuest>;
  try {
    v = JSON.parse(raw) as typeof v;
  } catch {
    return null;
  }
  if (typeof v !== "object" || v === null || typeof v.code !== "string") return null;
  if (v.ended === true) return { ended: true, code: v.code };
  const a = v as Partial<ActiveGuest>;
  if (
    a.ended === false &&
    typeof a.accessToken === "string" &&
    typeof a.refreshToken === "string" &&
    typeof a.expiresAt === "number" &&
    isGuest(a.guest)
  ) {
    return { ended: false, code: a.code!, guest: a.guest, accessToken: a.accessToken, refreshToken: a.refreshToken, expiresAt: a.expiresAt };
  }
  return null;
}

function write(record: GuestRecord | null) {
  if (record) localStorage.setItem(STORAGE_KEY, JSON.stringify(record));
  else localStorage.removeItem(STORAGE_KEY);
  for (const l of [...listeners]) l(false);
}

function toRecord(tokens: GuestTokens, code: string): ActiveGuest {
  const lifetimeMs = tokens.expiresIn * 1_000;
  return {
    ended: false,
    code,
    guest: tokens.guest,
    accessToken: tokens.accessToken,
    refreshToken: tokens.refreshToken,
    expiresAt: Date.now() + Math.max(lifetimeMs - EXPIRY_SKEW_MS, lifetimeMs / 2),
  };
}

/** The /join link for a join code. */
export function joinPath(code: string): string {
  return `/join?code=${encodeURIComponent(code)}`;
}

/** The stored guest session, or null when there is none or it is unreadable. */
export function load(): GuestRecord | null {
  return parse(localStorage.getItem(STORAGE_KEY));
}

/** Stores tokens from a join or refresh, with the join code they came from. */
export function save(tokens: GuestTokens, code: string): void {
  write(toRecord(tokens, code));
}

/** Forgets the guest session entirely (Leave, or a regular sign-in). */
export function clear(): void {
  write(null);
}

/**
 * Calls listener after every change to the stored session; `external` is true
 * when another tab made it. Returns the unsubscribe.
 */
export function subscribe(listener: (external: boolean) => void): () => void {
  const onStorage = (e: StorageEvent) => {
    if (e.key === STORAGE_KEY || e.key === null) listener(true);
  };
  listeners.add(listener);
  window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", onStorage);
  };
}

async function refresh(current: ActiveGuest): Promise<ActiveGuest> {
  // A Leave or another join while the request was out must not be overwritten.
  const stillCurrent = () => {
    const now = load();
    return now !== null && !now.ended && now.refreshToken === current.refreshToken;
  };
  let tokens: GuestTokens;
  try {
    tokens = await refreshGuest(current.refreshToken);
  } catch (err) {
    if (err instanceof ApiError && (err.status === 401 || err.status === 400)) {
      if (stillCurrent()) write({ ended: true, code: current.code });
      throw new GuestSessionEndedError();
    }
    throw err;
  }
  if (!stillCurrent()) throw new Error("guest: session changed during refresh");
  const next = toRecord(tokens, current.code);
  write(next);
  return next;
}

/**
 * The guest's access token, refreshed through join when it has expired or
 * when `refresh` is set after the server rejected it. Concurrent callers
 * share one refresh, and a forced refresh happens at most once per token.
 * Rejects with GuestSessionEndedError once the server has ended the session.
 */
export async function accessToken(opts?: { refresh?: boolean }): Promise<string> {
  if (inflight) return (await inflight).accessToken;
  const current = load();
  if (!current) throw new Error("guest: no session");
  if (current.ended) throw new GuestSessionEndedError();

  const expired = Date.now() >= current.expiresAt;
  const forced = !expired && opts?.refresh === true && current.accessToken !== forcedToken;
  if (!expired && !forced) return current.accessToken;

  const next = await sharedRefresh(current);
  if (forced) forcedToken = next.accessToken;
  return next.accessToken;
}

function sharedRefresh(current: ActiveGuest): Promise<ActiveGuest> {
  inflight ??= refresh(current).finally(() => {
    inflight = null;
  });
  return inflight;
}

/**
 * Refreshes now to prove the guest still exists, sharing any refresh in
 * flight. Unlike a forced `accessToken`, it leaves the new token's one forced
 * refresh available for a later server rejection. Rejects like `accessToken`.
 */
export async function revalidate(): Promise<void> {
  if (inflight) {
    await inflight;
    return;
  }
  const current = load();
  if (!current) throw new Error("guest: no session");
  if (current.ended) throw new GuestSessionEndedError();
  await sharedRefresh(current);
}
