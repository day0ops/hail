import { useQuery, type UseQueryResult } from "@tanstack/react-query";
import { useApi } from "../api/ApiScope";
import { fetchJoinCode, type JoinCode } from "../api/join";
import { getEvidence, getPreflight, listScenarios, type EvidenceView, type PreflightReport, type ScenarioView } from "./api";

/** ops-api answers within its 3 s check timeout; past this the poll counts as failed. */
const PREFLIGHT_TIMEOUT_MS = 10_000;

/** The console's polled read state: scenarios, evidence, preflight and the join code. */
export interface ConsoleQueries {
  scenarios: UseQueryResult<ScenarioView[]>;
  evidence: UseQueryResult<EvidenceView>;
  preflight: UseQueryResult<PreflightReport>;
  joinCode: UseQueryResult<JoinCode>;
}

/** Polls the presenter console's read endpoints at their own cadence. */
export function useConsoleQueries(): ConsoleQueries {
  const api = useApi();

  const scenarios = useQuery({
    queryKey: ["ops", "scenarios"],
    queryFn: () => listScenarios(api),
    refetchInterval: 2_000,
  });

  const evidence = useQuery({
    queryKey: ["ops", "evidence"],
    queryFn: () => getEvidence(api),
    refetchInterval: 1_000,
  });

  const preflight = useQuery({
    queryKey: ["ops", "preflight"],
    queryFn: () => getPreflight(api, AbortSignal.timeout(PREFLIGHT_TIMEOUT_MS)),
    // A failure is often brief, such as services restarting after a reset, and should not stand for long.
    refetchInterval: ({ state }) => (state.data?.ok === false ? 5_000 : 30_000),
  });

  const joinCode = useQuery({
    queryKey: ["join", "code"],
    queryFn: ({ signal }) => fetchJoinCode(api, signal),
    refetchInterval: 5_000,
  });

  return { scenarios, evidence, preflight, joinCode };
}
