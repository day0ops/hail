import { describe, expect, it } from "vitest";
import { parseSearch, stringifySearch } from "./searchParams";

describe("search params", () => {
  it.each(["J9SGRJ", "234567", "2E5678"])("keeps the join code %s a string both ways", (code) => {
    expect(parseSearch(`?code=${code}`)).toEqual({ code });
    expect(stringifySearch({ code })).toBe(`?code=${code}`);
  });

  it("writes nothing for empty search", () => {
    expect(stringifySearch({})).toBe("");
    expect(stringifySearch({ code: undefined })).toBe("");
    expect(parseSearch("")).toEqual({});
  });
});
