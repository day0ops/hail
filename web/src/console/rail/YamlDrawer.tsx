import { useEffect, useState } from "react";
import { Dialog } from "../../components/Dialog";
import { highlightYaml } from "./highlightYaml";

const COPY_LABEL = { idle: "Copy", copied: "Copied", failed: "Copy failed" } as const;
const COPY_RESULT_MS = 2_000;

interface YamlDrawerProps {
  /** The scenario's title. */
  title: string;
  step: number;
  /** The step's label. */
  label: string;
  yaml: string;
  onClose: () => void;
}

/** A modal drawer on the right edge with a step's full YAML and a button that copies it. */
export function YamlDrawer({ title, step, label, yaml, onClose }: YamlDrawerProps) {
  const [copy, setCopy] = useState<keyof typeof COPY_LABEL>("idle");

  useEffect(() => {
    if (copy === "idle") return;
    const timer = setTimeout(() => setCopy("idle"), COPY_RESULT_MS);
    return () => clearTimeout(timer);
  }, [copy]);

  const copyYaml = async () => {
    try {
      // Undefined outside a secure context, which lands in the catch as well.
      await navigator.clipboard.writeText(yaml);
      setCopy("copied");
    } catch {
      setCopy("failed");
    }
  };

  const name = `${title} · step ${step} YAML`;
  return (
    <Dialog label={name} className="yaml-drawer" onClose={onClose}>
      <header className="yaml-drawer__head">
        <div className="yaml-drawer__titles">
          <h2>{title}</h2>
          <p>
            Applied · step {step} · {label}
          </p>
        </div>
        <button type="button" className="console__nbtn yaml-drawer__copy" onClick={() => void copyYaml()}>
          <span aria-live="polite">{COPY_LABEL[copy]}</span>
        </button>
        <button type="button" className="yaml-drawer__close" aria-label="Close" onClick={onClose}>
          &times;
        </button>
      </header>
      {/* Focusable, so the keyboard can scroll it. */}
      <pre className="yaml__code yaml-drawer__code" role="region" aria-label={name} tabIndex={0}>
        {highlightYaml(yaml)}
      </pre>
    </Dialog>
  );
}
