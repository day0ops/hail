// Wire shapes from pkg/api/join.go.
import { ApiError, toApiError, type ApiFetch } from "./client";

/** api.Guest: name is the display name ("Guest 7F3A"), tier "standard" or "beta". */
export interface Guest {
  id: string;
  name: string;
  tier: string;
}

/** api.GuestTokens; lifetimes are in seconds. */
export interface GuestTokens {
  accessToken: string;
  refreshToken: string;
  expiresIn: number;
  refreshExpiresIn: number;
  guest: Guest;
}

/** api.JoinCode: the current code, the link its QR encodes, and the live guest count. */
export interface JoinCode {
  code: string;
  joinUrl: string;
  guests: number;
  cap: number;
}

/** A 429 from join, with how long the server asked us to wait. */
export class RateLimitedError extends ApiError {
  readonly retryAfterMs: number;

  constructor(err: ApiError, retryAfterMs: number) {
    super(err.status, err.code, err.message, err.body);
    this.name = "RateLimitedError";
    this.retryAfterMs = retryAfterMs;
  }
}

const RETRY_AFTER_MIN_MS = 1_000;
const RETRY_AFTER_MAX_MS = 30_000;

function retryAfterMs(header: string | null): number {
  const seconds = Number(header);
  if (!Number.isFinite(seconds)) return RETRY_AFTER_MIN_MS;
  return Math.min(Math.max(seconds * 1_000, RETRY_AFTER_MIN_MS), RETRY_AFTER_MAX_MS);
}

async function postPublic<T>(path: string, body: unknown, signal?: AbortSignal): Promise<T> {
  const res = await fetch(path, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify(body),
    cache: "no-store",
    signal,
  });
  if (res.ok) return (await res.json()) as T;
  const err = await toApiError(res);
  if (res.status === 429) throw new RateLimitedError(err, retryAfterMs(res.headers.get("Retry-After")));
  throw err;
}

/**
 * Joins as a new guest with the code from the QR link. Throws ApiError with
 * code invalid_code, guest_cap_reached or invalid_request, or a
 * RateLimitedError carrying the server's Retry-After.
 */
export function joinRide(code: string, signal?: AbortSignal): Promise<GuestTokens> {
  return postPublic<GuestTokens>("/api/join", { code }, signal);
}

/** Exchanges a guest refresh token for fresh tokens; a 401 session_ended means the guest is gone. */
export function refreshGuest(refreshToken: string): Promise<GuestTokens> {
  return postPublic<GuestTokens>("/api/join/refresh", { refreshToken });
}

/** The current join code and guest count (ops only). */
export function fetchJoinCode(api: ApiFetch, signal?: AbortSignal): Promise<JoinCode> {
  return api<JoinCode>("/api/join/code", { signal });
}

/** Replaces the join code; the old one stops admitting new guests (ops only). */
export function rotateJoinCode(api: ApiFetch): Promise<JoinCode> {
  return api<JoinCode>("/api/join/code/rotate", { method: "POST" });
}

/**
 * Ends the calling guest's own session, freeing their slot under the join cap.
 * The request outlives the page, since Leave navigates away at once.
 */
export function deleteGuestSelf(api: ApiFetch): Promise<void> {
  return api<void>("/api/join/me", { method: "DELETE", keepalive: true });
}
