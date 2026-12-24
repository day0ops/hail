import type { StepView } from "../api";

/** A scenario's steps in order: those behind `currentStep` (1-based, 0 when reverted) are done, those past it pending. */
export function Stepper({ steps, currentStep }: { steps: StepView[]; currentStep: number }) {
  return (
    <ol className="stepper">
      {steps.map(({ label }, i) => {
        const state = i + 1 < currentStep ? "done" : i + 1 === currentStep ? "current" : "pending";
        return (
          <li
            key={i}
            className={state === "pending" ? "stepper__step" : `stepper__step stepper__step--${state}`}
            aria-current={state === "current" ? "step" : undefined}
          >
            <span className="stepper__num" aria-hidden="true">
              {i + 1}
            </span>
            <span className="stepper__label">
              {label}
              {state === "done" && <span className="sr-only"> (done)</span>}
            </span>
          </li>
        );
      })}
    </ol>
  );
}
