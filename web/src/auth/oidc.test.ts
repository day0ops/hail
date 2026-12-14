import { describe, expect, it } from "vitest";
import { safeReturnTo } from "./oidc";

describe("safeReturnTo", () => {
  it("keeps same-origin paths", () => {
    expect(safeReturnTo("/ride?x=1#top")).toBe("/ride?x=1#top");
  });

  it.each(["https://evil.example", "//evil.example", "/\\evil.example", "", undefined, 42])(
    "rejects %s",
    (value) => {
      expect(safeReturnTo(value)).toBe("/ride");
    },
  );
});
