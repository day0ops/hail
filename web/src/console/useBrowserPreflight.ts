import { useQuery } from "@tanstack/react-query";
import type { PreflightCheck } from "./api";
import { useConsoleQueries, type ConsoleQueries } from "./useConsoleQueries";

/** Sign-in tokens start failing once the browser's clock drifts further than this. */
const CLOCK_TOLERANCE_MS = 5_000;
const PUBLIC_URL_TIMEOUT_MS = 5_000;

function clockCheck(preflight: ConsoleQueries["preflight"]): PreflightCheck | undefined {
  if (!preflight.isSuccess) return undefined;
  const { at, sentAt, answeredAt } = preflight.data;
  const server = Date.parse(at);
  // The server stamps `at` somewhere between send and answer, so a slow run alone cannot fail this.
  const ok = server >= sentAt - CLOCK_TOLERANCE_MS && server <= answeredAt + CLOCK_TOLERANCE_MS;
  // The stamp is taken just before the answer, which makes the answer time the best estimate of the drift.
  const drift = server - answeredAt;
  const seconds = Math.round(Math.abs(drift) / 1000);
  const detail = ok
    ? "Browser clock agrees with the server"
    : `Browser clock is ${seconds} s ${drift > 0 ? "behind" : "ahead of"} the server`;
  return { name: "browser-clock", ok, detail };
}

/** Any response counts, opaque ones included: only a network error or timeout means unreachable. */
async function reaches(origin: string): Promise<boolean> {
  try {
    await fetch(origin, { mode: "no-cors", cache: "no-store", signal: AbortSignal.timeout(PUBLIC_URL_TIMEOUT_MS) });
    return true;
  } catch {
    return false;
  }
}

function usePublicUrlCheck(joinCode: ConsoleQueries["joinCode"]): PreflightCheck | undefined {
  const origin = joinCode.data ? new URL(joinCode.data.joinUrl).origin : undefined;
  const reachable = useQuery({
    queryKey: ["ops", "browser-public-url", origin],
    queryFn: () => reaches(origin!),
    enabled: origin !== undefined,
    refetchInterval: 30_000,
    // An offline browser must fail this check, not pause it.
    networkMode: "always",
  });

  const name = "browser-public-url";
  if (origin === undefined) {
    // errorUpdatedAt outlives the refetches that put a dataless query back into pending.
    if (joinCode.errorUpdatedAt === 0) return undefined;
    return { name, ok: false, detail: "No join link to test: the join code didn't load" };
  }
  if (reachable.data === undefined) return undefined;
  const detail = reachable.data ? `Reached ${origin}` : `Can't reach ${origin} from this browser`;
  return { name, ok: reachable.data, detail };
}

/**
 * The preflight checks only the presenter's browser can run: `browser-clock`
 * and `browser-public-url`, in the server checks' shape.
 *
 * @returns The finished checks; one still running is left out.
 */
export function useBrowserPreflight(): PreflightCheck[] {
  const { preflight, joinCode } = useConsoleQueries();
  const publicUrl = usePublicUrlCheck(joinCode);
  return [clockCheck(preflight), publicUrl].filter((check) => check !== undefined);
}
