/** Error parsed from the httpx.ErrorBody shape {"error":{"code","message"}} or a flat {"code","message"} body. */
export class ApiError extends Error {
  readonly status: number;
  readonly code: string;

  constructor(status: number, code: string, message: string) {
    super(message);
    this.name = "ApiError";
    this.status = status;
    this.code = code;
  }
}

/** Returns the rider's access token; refresh forces a renewal after the server rejected the cached one. */
export type TokenProvider = (opts?: { refresh?: boolean }) => Promise<string>;

let tokenProvider: TokenProvider | undefined;

/** Registers where apiFetch gets the bearer token; AuthProvider calls this. */
export function setTokenProvider(provider: TokenProvider | undefined) {
  tokenProvider = provider;
}

async function toApiError(res: Response): Promise<ApiError> {
  let code = "unknown";
  let message = res.statusText || `HTTP ${res.status}`;
  try {
    const body = (await res.json()) as {
      error?: { code?: string; message?: string };
      code?: string;
      message?: string;
    };
    // OSRM errors are flat {"code","message"} rather than the httpx shape.
    code = body.error?.code ?? body.code ?? code;
    message = body.error?.message ?? body.message ?? message;
  } catch {
    // Non-JSON error body (a gateway 401/503): keep the status text.
  }
  return new ApiError(res.status, code, message);
}

/**
 * Fetches a same-origin API path with the rider's bearer token and parses the
 * JSON response. A 401 is retried once with a renewed token, since the gateway
 * can reject a token that is still valid by its local expiry (a realm reset, a
 * clock edge). Pass `init.signal` to cancel a superseded request.
 */
export async function apiFetch<T>(path: string, init: RequestInit = {}): Promise<T> {
  const provider = tokenProvider;
  if (!provider) throw new Error("apiFetch: no token provider registered");

  const send = async (refresh: boolean) => {
    const token = await provider(refresh ? { refresh: true } : undefined);
    init.signal?.throwIfAborted();
    const headers = new Headers(init.headers);
    headers.set("Authorization", `Bearer ${token}`);
    if (init.body !== undefined && !headers.has("Content-Type")) {
      headers.set("Content-Type", "application/json");
    }
    return fetch(path, { ...init, headers });
  };

  let res = await send(false);
  if (res.status === 401) {
    // Release the rejected response before retrying.
    await res.body?.cancel();
    res = await send(true);
  }
  if (!res.ok) throw await toApiError(res);
  if (res.status === 204) return undefined as T;
  return (await res.json()) as T;
}
