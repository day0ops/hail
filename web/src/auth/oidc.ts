import { ErrorResponse, UserManager, WebStorageStateStore, type User } from "oidc-client-ts";
import type { AppConfig } from "../config";

/** Where Keycloak redirects after login. The gateway routes /auth to Keycloak, so the callback lives outside it. */
export const CALLBACK_PATH = "/callback";

/** The signed-in rider as the app sees it, from the ID token claims. */
export interface AuthUser {
  id: string;
  name: string;
  tier: string;
  roles: string[];
}

/**
 * Builds the oidc-client-ts UserManager for the rider app: authorization code
 * flow with PKCE against cfg.authority, the session kept in localStorage, and
 * automatic silent renewal with the refresh token.
 */
export function createUserManager(cfg: AppConfig): UserManager {
  return new UserManager({
    authority: cfg.authority,
    client_id: cfg.clientId,
    redirect_uri: `${window.location.origin}${CALLBACK_PATH}`,
    post_logout_redirect_uri: `${window.location.origin}/`,
    response_type: "code",
    scope: "openid profile",
    // Reload and new tabs keep the session.
    userStore: new WebStorageStateStore({ store: window.localStorage }),
    // Public client: Keycloak issues a refresh token, so renewal needs no iframe.
    automaticSilentRenew: true,
  });
}

/** Maps an OIDC user to AuthUser; tier defaults to "standard" and roles keep only strings. */
export function toAuthUser(user: User): AuthUser {
  const { sub, preferred_username, tier, roles } = user.profile as {
    sub: string;
    preferred_username?: string;
    tier?: unknown;
    roles?: unknown;
  };
  return {
    id: sub,
    name: preferred_username ?? sub,
    tier: typeof tier === "string" ? tier : "standard",
    roles: Array.isArray(roles) ? roles.filter((r): r is string => typeof r === "string") : [],
  };
}

/** Accepts only same-origin absolute paths, so a crafted state can't redirect off-site. */
export function safeReturnTo(value: unknown): string {
  if (typeof value === "string" && value.startsWith("/") && !value.startsWith("//") && !value.startsWith("/\\")) {
    return value;
  }
  return "/ride";
}

const AUTH_ERROR_CODES = new Set(["invalid_grant", "invalid_client", "unauthorized_client"]);

/**
 * True when the token endpoint rejected the refresh for good (an OAuth
 * credential error code or HTTP 400/401), so retrying cannot help. Network
 * failures and 5xx, even with a JSON error body, are transient.
 */
export function isAuthError(err: unknown): boolean {
  if (err instanceof ErrorResponse) return err.error !== null && AUTH_ERROR_CODES.has(err.error);
  return err instanceof Error && /\((400|401)\)/.test(err.message);
}
