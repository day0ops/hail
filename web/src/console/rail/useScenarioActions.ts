import { useMutation, useMutationState, useQueryClient, type QueryClient } from "@tanstack/react-query";
import { ApiError } from "../../api/client";
import { useApi } from "../../api/ApiScope";
import { stepScenario, type ScenarioOp, type ScenarioView, type StepView } from "../api";
import { useConsoleNotice, type Notice } from "../ConsoleNotice";
import { SESSION_KEY, useSessionRunning } from "../session/useSessionRunning";
import { SCENARIOS_KEY } from "../useConsoleQueries";

const STEP_KEY = ["ops", "step"] as const;

/** The gateway ends a step request after 90 s; past this the connection is gone. */
const STEP_TIMEOUT_MS = 100_000;

/** A step request, with the label of the step it applies, reverts or reruns. */
export interface StepRequest {
  name: string;
  title: string;
  op: ScenarioOp;
  label: string;
}

/** What a scenario card can do, and what is running. */
export interface ScenarioActions {
  /** Sends the request, unless busy. */
  act: (op: ScenarioOp) => void;
  /** This scenario's running request. */
  running: StepRequest | undefined;
  /** Any scenario's request, a reset or an end session is running. The engine runs one at a time and refuses steps meanwhile. */
  busy: boolean;
}

/** Joins the titles of the named scenarios, falling back to a name the server did not list. */
export function useScenarioTitles(): (names: string[]) => string {
  const client = useQueryClient();
  return (names) => {
    const all = client.getQueryData<ScenarioView[]>(SCENARIOS_KEY);
    return names.map((name) => all?.find((s) => s.name === name)?.title ?? name).join(", ");
  };
}

/** The step request that is running, whichever scenario it is for. */
export function useRunningStep(): StepRequest | undefined {
  const [request] = useMutationState({
    filters: { mutationKey: STEP_KEY, status: "pending" },
    select: (mutation) => mutation.state.variables as StepRequest,
  });
  return request;
}

/** Puts one scenario's new state in the cache, and what it now blocks or frees. */
async function storeView(client: QueryClient, view: ScenarioView): Promise<void> {
  // A poll that read the old step must not put it back.
  await client.cancelQueries({ queryKey: SCENARIOS_KEY });
  client.setQueryData<ScenarioView[]>(SCENARIOS_KEY, (all) => {
    const next = all?.map((s) => (s.name === view.name ? view : s));
    const isActive = (name: string) => next?.some((s) => s.name === name && s.currentStep !== 0);
    return next?.map((s) => ({ ...s, blockedBy: s.excludes.filter(isActive) }));
  });
}

/** "applied" for a step that applies manifests, unless its label already says so ("Apply retries"). */
function outcome({ label, manifests }: StepView): string {
  return `${label} ${manifests === "" || label.startsWith("Apply ") ? "done" : "applied"}`;
}

function successNotice({ title, op, label }: StepRequest, view: ScenarioView, seconds: string): Notice {
  const notice = (what: string, verified = false): Notice => ({
    tone: "ok",
    title: `${title} · ${what}`,
    detail: `${verified ? "verified in" : "in"} ${seconds} s`,
  });
  if (op === "revert") return notice("Reverted");
  if (op === "rerun") return notice(`${label} rerun`);
  // The server's step, which can be past the one this page showed.
  const step = view.steps[view.currentStep - 1];
  return step ? notice(outcome(step), step.verified) : notice(label);
}

function failureDetail(err: unknown, op: ScenarioOp): string {
  if (!(err instanceof ApiError)) return "no answer from the server";
  if (err.status === 403) return "presenter access only";
  if (err.status < 500) return err.message;
  return op === "next" ? `HTTP ${err.status}, may be partly applied` : `HTTP ${err.status}`;
}

function failureNotice({ title, op, label }: StepRequest, err: unknown, titles: (names: string[]) => string): Notice {
  if (err instanceof ApiError) {
    if (err.code === "engine_busy") return { tone: "warn", title: "Busy, try again" };
    if (err.code === "step_unknown") return { tone: "warn", title: `${title} · State is unclear` };
    if (err.code === "scenario_conflict") {
      const { blockedBy } = err.body as { blockedBy: string[] };
      return { tone: "warn", title: `Blocked by ${titles(blockedBy)}` };
    }
  }
  const what = { next: label, revert: "Revert", rerun: "Rerun" }[op];
  return { tone: "danger", title: `${title} · ${what} failed`, detail: failureDetail(err, op) };
}

/** Steps, reverts and reruns one scenario, announces the outcome, and keeps the polled scenarios in line with it. */
export function useScenarioActions(scenario: ScenarioView): ScenarioActions {
  const api = useApi();
  const client = useQueryClient();
  const notify = useConsoleNotice();
  const titles = useScenarioTitles();

  const { mutate } = useMutation({
    mutationKey: STEP_KEY,
    mutationFn: async ({ name, op }: StepRequest) => {
      const start = performance.now();
      const view = await stepScenario(api, name, op, AbortSignal.timeout(STEP_TIMEOUT_MS));
      // At least a tenth: "0.0 s" reads as a broken timer.
      return { view, seconds: Math.max(0.1, (performance.now() - start) / 1000).toFixed(1) };
    },
    onSuccess: async ({ view, seconds }, request) => {
      await storeView(client, view);
      notify(successNotice(request, view, seconds));
    },
    onError: (err, request) => {
      notify(failureNotice(request, err, titles));
      // A refusal means this page was behind, and a failed step may still have changed the cluster.
      void client.invalidateQueries({ queryKey: SCENARIOS_KEY });
    },
  });

  const request = useRunningStep();
  const sessionRunning = useSessionRunning();

  const act = (op: ScenarioOp) => {
    // Read from the cache: a second click can land before the first has rendered.
    if (client.isMutating({ mutationKey: STEP_KEY }) + client.isMutating({ mutationKey: SESSION_KEY }) > 0) return;
    const { name, title, steps, currentStep } = scenario;
    const label = steps[op === "next" ? currentStep : currentStep - 1]?.label ?? "";
    mutate({ name, title, op, label });
  };

  return { act, running: request?.name === scenario.name ? request : undefined, busy: request !== undefined || sessionRunning };
}
