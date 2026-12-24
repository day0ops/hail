import { createElement, type ReactNode } from "react";

/** Indentation and list dashes, then a key up to its colon, then the rest of the line. */
const LINE = /^(\s*(?:- +)*)(?:((?:"[^"]*"|'[^']*'|[^\s#"'[{-][^#]*?):)(?=\s|$))?(.*)$/;

/** Text between the scalars, then a scalar, or a flow collection's key with its colon. */
const FLOW_TOKEN = /("[^"]*"|'[^']*'|[^\s,[\]{}"']+)/;

/** A scalar with its leading space, and a trailing comment. */
const SCALAR = /^(\s*)(.*?)(\s+#.*|\s*)$/;

const mark = (kind: "key" | "value", text: string, id: string) => createElement("span", { key: id, className: `yaml__${kind}` }, text);

function highlightRest(rest: string, line: number): ReactNode[] {
  const [, space = "", text = "", tail = ""] = SCALAR.exec(rest) ?? [];
  if (text === "" || text.startsWith("#") || text === "---") return [rest];
  if (!/^[[{]/.test(text)) return [space, mark("value", text, `${line}v`), tail];
  // split() with a capture group puts the scalars at the odd indexes.
  const flow = text.split(FLOW_TOKEN).map((part, i) => (i % 2 === 0 ? part : mark(part.endsWith(":") ? "key" : "value", part, `${line}f${i}`)));
  return [space, ...flow, tail];
}

/** Colours the keys and scalar values of the YAML a scenario applies; every other character stays as it is. */
export function highlightYaml(src: string): ReactNode {
  return src.split("\n").flatMap((text, line) => {
    const [, lead = "", key, rest = ""] = LINE.exec(text) ?? [];
    return [line > 0 && "\n", lead, key && mark("key", key, `${line}k`), ...highlightRest(rest, line)];
  });
}
