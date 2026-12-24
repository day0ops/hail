// Wire shapes from services/ops-api/internal/{api,engine,evidence,preflight,reset}
// and pkg/api/probe.go.
import { ApiError, type ApiFetch } from "../api/client";

/** engine.StepView. */
export interface StepView {
  label: string;
  action?: string;
  manifests: string;
  /** The step's request returns only once the mesh denies its verify probes. */
  verified: boolean;
}

/**
 * engine.ScenarioView. currentStep is 1-based; 0 means reverted and -1 means
 * active in an unknown state. blockedBy lists the excluded scenarios that
 * are active now.
 */
export interface ScenarioView {
  name: string;
  title: string;
  summary: string;
  evidence: string;
  currentStep: number;
  steps: StepView[];
  excludes: string[];
  blockedBy: string[];
}

/** api.ProbeResult: a rogue probe's outcome. */
export interface ProbeResult {
  probe: string;
  outcome: "allowed" | "denied" | "error";
  detail: string;
  at: string;
}

/** evidence.VersionCounts. */
export interface VersionCounts {
  v1: number;
  v2: number;
}

/** evidence.QuotesByTier. */
export interface QuotesByTier {
  standard: VersionCounts;
  beta: VersionCounts;
}

/** evidence.VersionValues; null when a version has no data. */
export interface VersionValues {
  v1: number | null;
  v2: number | null;
}

/** evidence.Mirror. */
export interface Mirror {
  etaP50Seconds: VersionValues;
  mirroredPerMinute: number | null;
}

/** evidence.Matching. */
export interface Matching {
  searching: number;
  timeToMatchP50Ms: number | null;
  matchFailuresPerMinute: number;
  matchSuccessRate: number | null;
  retriesPerMinute: number | null;
  ejectionsActive: number | null;
}

/** evidence.Egress. */
export interface Egress {
  capturesPerMinute: number;
  exfil: ProbeResult | null;
}

/** evidence.ReplayEvent. */
export interface ReplayEvent {
  replayed: number;
  total: number;
  durationMs: number;
  pod: string;
  at: string;
}

/** evidence.Replay. */
export interface Replay {
  rebuilding: boolean | null;
  lastReplay: ReplayEvent | null;
}

/** evidence.Scenarios. */
export interface EvidenceScenarios {
  quotes: VersionCounts;
  quotesByTier: QuotesByTier;
  mirror: Mirror;
  matching: Matching;
  egress: Egress;
  probes: Record<string, ProbeResult>;
  replay: Replay;
}

/** evidence.Counters. */
export interface EvidenceCounters {
  activeTrips: number;
  drivers: number;
  eventsPerSecond: number;
}

/** evidence.Tiles; the HTTP rates are null without Prometheus data. */
export interface EvidenceTiles {
  tripsPerMinute: number;
  http4xxPerMinute: number | null;
  http5xxPerMinute: number | null;
}

/** evidence.View, the GET /evidence body. */
export interface EvidenceView {
  counters: EvidenceCounters;
  tiles: EvidenceTiles;
  scenarios: EvidenceScenarios;
}

/** preflight.Check. */
export interface PreflightCheck {
  name: string;
  ok: boolean;
  detail: string;
}

/** preflight.Report, the GET /preflight body. */
export interface PreflightReport {
  ok: boolean;
  checks: PreflightCheck[];
  /** The server's clock when the checks finished, RFC 3339. */
  at: string;
}

/** reset.Step. */
export interface ResetStep {
  name: string;
  durationMs: number;
  /** Set on a step that failed, or a recovery after it that failed too. */
  failed?: boolean;
}

/** reset.Result, the POST /reset body. */
export interface ResetResult {
  durationMs: number;
  steps: ResetStep[];
}

/** reset.EndSessionResult, the POST /end-session body. */
export interface EndSessionResult {
  guestsDeleted: number;
  reset: ResetResult;
}

/** The 500 reset_failed body a failed /reset or /end-session answers with. */
export interface ResetFailure {
  error: { code: string; message: string };
  failedStep: string;
  steps: ResetStep[];
  guestsDeleted?: number;
}

/** A failed reset or end session, carrying the steps that ran before it. */
export class ResetFailedError extends ApiError {
  readonly failure: ResetFailure;

  constructor(err: ApiError, failure: ResetFailure) {
    super(err.status, err.code, err.message, err.body);
    this.name = "ResetFailedError";
    this.failure = failure;
  }
}

function asResetFailure(err: unknown): unknown {
  if (err instanceof ApiError && err.code === "reset_failed") {
    return new ResetFailedError(err, err.body as ResetFailure);
  }
  return err;
}

/** evidence.DomainEvent: a RIDES event, without its trace ID, which the console does not show. */
export interface DomainEvent {
  type: string;
  tripId: string;
  guest: boolean;
  at: string;
}

/** evidence.StepEvent: a scenario moved to step, 0 when reverted. */
export interface StepEvent {
  scenario: string;
  step: number;
  label: string;
  at: string;
}

/** An event off GET /api/ops/feed by its kind (evidence.FeedDomain etc). */
export type FeedPayload =
  | { kind: "domain"; data: DomainEvent }
  | { kind: "probe"; data: ProbeResult }
  | { kind: "step"; data: StepEvent }
  | { kind: "replay"; data: ReplayEvent };

/**
 * One entry of the console's feed: an event, or a "gap" where the connection
 * was lost. seq counts up by one per entry since the page opened, since two
 * events can be otherwise identical.
 */
export type FeedItem = { seq: number } & (FeedPayload | { kind: "gap" });

/** Every scenario with its current step. */
export function listScenarios(api: ApiFetch, signal?: AbortSignal): Promise<ScenarioView[]> {
  return api<ScenarioView[]>("/api/ops/scenarios", { signal });
}

/** What a step request does: apply the next step, revert the scenario, or rerun the current step's action. */
export type ScenarioOp = "next" | "revert" | "rerun";

/** Runs op on a scenario and returns its new state. */
export function stepScenario(api: ApiFetch, name: string, op: ScenarioOp, signal?: AbortSignal): Promise<ScenarioView> {
  return api<ScenarioView>(`/api/ops/scenarios/${encodeURIComponent(name)}/${op}`, { method: "POST", signal });
}

/** The console's live evidence snapshot. */
export function getEvidence(api: ApiFetch, signal?: AbortSignal): Promise<EvidenceView> {
  return api<EvidenceView>("/api/ops/evidence", { signal });
}

/** The server-side preflight report. */
export function getPreflight(api: ApiFetch, signal?: AbortSignal): Promise<PreflightReport> {
  return api<PreflightReport>("/api/ops/preflight", { signal });
}

/** Resets the demo. Throws ResetFailedError on a failed step. */
export async function resetDemo(api: ApiFetch, signal?: AbortSignal): Promise<ResetResult> {
  try {
    return await api<ResetResult>("/api/ops/reset", { method: "POST", signal });
  } catch (err) {
    throw asResetFailure(err);
  }
}

/** Ends the session: rotates the join code, deletes every guest, then resets. */
export async function endSession(api: ApiFetch, signal?: AbortSignal): Promise<EndSessionResult> {
  try {
    return await api<EndSessionResult>("/api/ops/end-session", { method: "POST", signal });
  } catch (err) {
    throw asResetFailure(err);
  }
}
