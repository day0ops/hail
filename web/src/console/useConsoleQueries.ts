import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import { useApi } from "../api/ApiScope";
import { fetchJoinCode, type JoinCode } from "../api/join";
import { getEvidence, getPreflight, listScenarios, type EvidenceView, type PreflightReport, type ScenarioView } from "./api";

/** The scenarios query, which a step's answer also writes to. */
export const SCENARIOS_KEY = ["ops", "scenarios"] as const;

/** The join code query, which rotating the code also writes to. */
export const JOIN_CODE_KEY = ["join", "code"] as const;

/** A hung scenarios poll fails here, so old steps do not stand as current. */
const SCENARIOS_TIMEOUT_MS = 10_000;

/** ops-api answers from memory. A hung poll fails here, so old numbers do not stand as live. */
const EVIDENCE_TIMEOUT_MS = 3_000;

/** ops-api answers within its 3 s check timeout; past this the poll counts as failed. */
const PREFLIGHT_TIMEOUT_MS = 10_000;

/** A hung join code request fails here, so the browser preflight check can report it. */
const JOIN_CODE_TIMEOUT_MS = 10_000;

/** A preflight report with the browser's clock, in epoch ms, around the request that returned it. */
export interface TimedPreflightReport extends PreflightReport {
  sentAt: number;
  answeredAt: number;
}

/** The console's polled read state: scenarios, evidence, preflight and the join code. */
export interface ConsoleQueries {
  scenarios: UseQueryResult<ScenarioView[]>;
  evidence: UseQueryResult<EvidenceView>;
  preflight: UseQueryResult<TimedPreflightReport>;
  joinCode: UseQueryResult<JoinCode>;
}

/** Polls the presenter console's read endpoints at their own cadence. */
export function useConsoleQueries(): ConsoleQueries {
  const api = useApi();

  const scenarios = useQuery({
    queryKey: SCENARIOS_KEY,
    queryFn: ({ signal }) => listScenarios(api, AbortSignal.any([signal, AbortSignal.timeout(SCENARIOS_TIMEOUT_MS)])),
    refetchInterval: 2_000,
  });

  const evidence = useQuery({
    queryKey: ["ops", "evidence"],
    queryFn: ({ signal }) => getEvidence(api, AbortSignal.any([signal, AbortSignal.timeout(EVIDENCE_TIMEOUT_MS)])),
    refetchInterval: 1_000,
  });

  const preflight = useQuery({
    queryKey: ["ops", "preflight"],
    queryFn: async (): Promise<TimedPreflightReport> => {
      const sentAt = Date.now();
      const report = await getPreflight(api, AbortSignal.timeout(PREFLIGHT_TIMEOUT_MS));
      return { ...report, sentAt, answeredAt: Date.now() };
    },
    // A failure is often brief, such as services restarting after a reset, and should not stand for long.
    refetchInterval: ({ state }) => (state.data?.ok === false ? 5_000 : 30_000),
  });

  const joinCode = useQuery({
    queryKey: JOIN_CODE_KEY,
    queryFn: ({ signal }) => fetchJoinCode(api, AbortSignal.any([signal, AbortSignal.timeout(JOIN_CODE_TIMEOUT_MS)])),
    refetchInterval: 5_000,
  });

  return { scenarios, evidence, preflight, joinCode };
}
