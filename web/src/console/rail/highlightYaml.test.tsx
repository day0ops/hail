import { render } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import { highlightYaml } from "./highlightYaml";

function highlight(src: string) {
  const { container } = render(<pre>{highlightYaml(src)}</pre>);
  const texts = (cls: string) => [...container.querySelectorAll(cls)].map((el) => el.textContent);
  return { text: container.textContent, keys: texts(".yaml__key"), values: texts(".yaml__value") };
}

describe("highlightYaml", () => {
  it("colours keys and scalar values and keeps the text as it is", () => {
    const src = `# Only from the waypoint: see spec
apiVersion: security.istio.io/v1
metadata:
  labels:
    hail.demo/scenario: zero-trust # marker
spec:
  rules:
    - from:
        - source:
            principals:
              - cluster.local/ns/app/sa/waypoint
---
kind: Service
`;
    const { text, keys, values } = highlight(src);

    expect(text).toBe(src);
    expect(keys).toEqual(["apiVersion:", "metadata:", "labels:", "hail.demo/scenario:", "spec:", "rules:", "from:", "source:", "principals:", "kind:"]);
    expect(values).toEqual(["security.istio.io/v1", "zero-trust", "cluster.local/ns/app/sa/waypoint", "Service"]);
  });

  it("colours inside flow collections and leaves their punctuation alone", () => {
    const src = `- { name: history, ports: ["9102", '9090'] }\nurl: http://exfil.example:80/a#b`;
    const { text, keys, values } = highlight(src);

    expect(text).toBe(src);
    expect(keys).toEqual(["name:", "ports:", "url:"]);
    expect(values).toEqual(["history", '"9102"', "'9090'", "http://exfil.example:80/a#b"]);
  });
});
