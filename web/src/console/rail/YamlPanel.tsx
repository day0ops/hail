import { useState } from "react";
import type { ScenarioView } from "../api";
import { highlightYaml } from "./highlightYaml";
import { YamlDrawer } from "./YamlDrawer";

/** More lines than the preview's height shows. */
const PREVIEW_LINES = 12;

/**
 * The start of the YAML a scenario has in the cluster, with a drawer for all
 * of it. A step that only runs an action leaves the manifests of the step
 * before it in place, so the panel keeps showing those.
 */
export function YamlPanel({ scenario: { title, steps, currentStep } }: { scenario: ScenarioView }) {
  const [open, setOpen] = useState(false);

  const applied = steps.slice(0, Math.max(currentStep, 0)).findLastIndex((s) => s.manifests !== "");
  if (applied < 0) return null;
  const step = applied + 1;
  const yaml = steps[applied]!.manifests;

  return (
    <div className="yaml">
      <div className="yaml__bar">
        <span className="label">Applied · step {step}</span>
        <button type="button" className="yaml__expand" aria-haspopup="dialog" onClick={() => setOpen(true)}>
          Expand
        </button>
      </div>
      <pre className="yaml__code yaml__code--preview">{highlightYaml(yaml.split("\n").slice(0, PREVIEW_LINES).join("\n"))}</pre>
      {open && <YamlDrawer title={title} step={step} label={steps[applied]!.label} yaml={yaml} onClose={() => setOpen(false)} />}
    </div>
  );
}
