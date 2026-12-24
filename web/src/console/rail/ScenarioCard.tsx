import { useId, useLayoutEffect, useRef, type ReactNode } from "react";
import type { ScenarioOp, ScenarioView } from "../api";
import { Stepper } from "./Stepper";
import { useScenarioActions, useScenarioTitles, type StepRequest } from "./useScenarioActions";
import { YamlPanel } from "./YamlPanel";

const STEP_UNKNOWN = -1;

const RUNNING_VERB: Record<ScenarioOp, string> = { next: "Applying", revert: "Reverting", rerun: "Rerunning" };

interface ScenarioCardProps {
  scenario: ScenarioView;
  expanded: boolean;
  /** The presenter opened the card, or acted in it while it was collapsed. */
  onExpand: () => void;
  onCollapse: () => void;
  /** The scenario's evidence widget, shown while the card is expanded. */
  evidence?: ReactNode;
  /** The evidence at a glance, shown while the scenario is active and the card collapsed. */
  glance?: ReactNode;
}

/** The scenario's main action: its next step, else a rerun of the last step's action. */
function mainAction({ currentStep, steps }: ScenarioView): { op: ScenarioOp; label: string } | null {
  const next = steps[currentStep];
  if (next) return { op: "next", label: currentStep === 0 ? "Start" : `Next: ${next.label}` };
  const action = steps[currentStep - 1]?.action;
  return action ? { op: "rerun", label: action === "rogue-probe" ? "Rerun probes" : "Rerun" } : null;
}

/**
 * One scenario in the rail. Collapsed, it is a line with the current step and
 * a button for the next one; expanded, it adds the stepper, every action, the
 * evidence and the applied YAML. A scenario in an unknown state offers only a revert.
 */
export function ScenarioCard({ scenario, expanded, onExpand, onCollapse, evidence, glance }: ScenarioCardProps) {
  const { act, running, busy } = useScenarioActions(scenario);
  const titles = useScenarioTitles();
  const id = useId();
  const ref = useRef<HTMLElement>(null);
  const hadFocus = useRef(false);

  const { title, summary, steps, currentStep, blockedBy } = scenario;
  const unknown = currentStep === STEP_UNKNOWN;
  const active = currentStep !== 0;
  const blocked = blockedBy.length > 0;
  const open = expanded && !unknown;
  const main = unknown ? null : mainAction(scenario);

  // Collapsing the card above can move this one out of the rail's view, and a step grows it past the end.
  useLayoutEffect(() => {
    if (open) ref.current?.scrollIntoView({ block: "nearest" });
  }, [open, currentStep]);

  // A pressed button can disappear with its step, which drops focus to the page.
  useLayoutEffect(() => {
    if (hadFocus.current && document.activeElement === document.body) ref.current?.querySelector("button")?.focus();
  });

  const status = () => {
    if (unknown) return "State is unclear after a manual change.";
    if (blocked) return `Blocked by ${titles(blockedBy)}`;
    return active ? `Step ${currentStep} of ${steps.length} · ${steps[currentStep - 1]?.label}` : summary;
  };

  const run = (op: ScenarioOp) => {
    if (busy) return;
    if (!expanded) onExpand();
    act(op);
  };

  const actionButton = (op: ScenarioOp, label: string, look: string, disabled = false) => (
    <button
      type="button"
      className={`scenario__btn ${look}`}
      aria-describedby={`${id}-title`}
      disabled={disabled}
      // Not disabled while a step runs, or the pressed button would lose focus.
      aria-disabled={(busy && !disabled) || undefined}
      aria-busy={running?.op === op || undefined}
      onClick={() => run(op)}
    >
      {label}
    </button>
  );

  const className = [
    "scenario",
    active && "scenario--active",
    open && "scenario--open",
    unknown && "scenario--unknown",
    blocked && !active && "scenario--blocked",
  ]
    .filter(Boolean)
    .join(" ");

  return (
    <article
      ref={ref}
      className={className}
      aria-labelledby={`${id}-title`}
      aria-busy={running !== undefined}
      onFocus={() => (hadFocus.current = true)}
      onBlur={() => (hadFocus.current = false)}
    >
      <div className="scenario__row">
        <div className="scenario__text">
          <h3 id={`${id}-title`} className="scenario__title">
            {unknown ? (
              title
            ) : (
              <button type="button" className="scenario__toggle" aria-expanded={open} onClick={open ? onCollapse : onExpand}>
                {title}
              </button>
            )}
          </h3>
          <p className="scenario__sub">{running ? <Running {...running} /> : status()}</p>
        </div>
        {open && active && <span className="scenario__badge">Active</span>}
        {!open && main?.op === "next" && actionButton("next", main.label, active ? "scenario__btn--go" : "", blocked)}
        {!open && active && !unknown && <Chevron />}
      </div>

      {!open && active && !unknown && glance}

      {unknown && <div className="scenario__actions">{actionButton("revert", "Revert scenario", "scenario__btn--go")}</div>}

      {open && (
        <>
          <Stepper steps={steps} currentStep={currentStep} />
          <div className="scenario__actions">
            {main && actionButton(main.op, main.label, "scenario__btn--go", blocked && main.op === "next")}
            {active && actionButton("revert", "Revert", "scenario__btn--revert")}
          </div>
          {evidence}
          <YamlPanel scenario={scenario} />
        </>
      )}
    </article>
  );
}

function Running({ op, label }: StepRequest) {
  return (
    <span className="scenario__running">
      <span className="btn__spinner" aria-hidden="true" />
      <span>
        {RUNNING_VERB[op]} {label}…
      </span>
    </span>
  );
}

function Chevron() {
  return (
    <span className="scenario__chevron" aria-hidden="true">
      <svg width="12" height="12" viewBox="0 0 12 12" fill="none" stroke="currentColor" strokeWidth="1.8" strokeLinecap="round" strokeLinejoin="round">
        <path d="M2.5 4.5 6 8l3.5-3.5" />
      </svg>
    </span>
  );
}
