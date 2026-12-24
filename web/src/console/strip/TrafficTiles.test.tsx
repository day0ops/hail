import type { UseQueryResult } from "@tanstack/react-query";
import { render, screen } from "@testing-library/react";
import { describe, expect, it } from "vitest";
import type { EvidenceTiles, EvidenceView, ScenarioView } from "../api";
import { evidence } from "../evidence/fixtures";
import { zeroTrust } from "../rail/fixtures";
import { TrafficTiles } from "./TrafficTiles";

type Query = UseQueryResult<EvidenceView>;

const T0 = 1_798_000_000_000;

/** An evidence answer received s seconds in. */
const answer = (tiles: Partial<EvidenceTiles> = {}, s = 0) =>
  ({
    isSuccess: true,
    data: { ...evidence(), tiles: { tripsPerMinute: 4, http4xxPerMinute: 18, http5xxPerMinute: 0, ...tiles } },
    dataUpdatedAt: T0 + s * 1000,
    errorUpdatedAt: 0,
    errorUpdateCount: 0,
  }) as Query;

/** A failed poll s seconds in; the last answer is still in the cache. */
const failed = (s: number) => ({ ...answer(), isSuccess: false, isError: true, errorUpdatedAt: T0 + s * 1000, errorUpdateCount: 1 }) as unknown as Query;

const tile = (label: string) => screen.getByText(label).parentElement!;
/** Matches the caption, whose last word has an element of its own. */
const CAPTION = (_: string, el: Element | null) => el?.tagName === "SMALL" && el.textContent === "403s expected during lock-down";
const show = (ev: Query, scenarios?: ScenarioView[]) => render(<TrafficTiles evidence={ev} scenarios={scenarios} />);

describe("values", () => {
  it("shows each rate, with 0 as a real value", () => {
    show(answer({ http4xxPerMinute: 17.6 }));
    expect(tile("Trips / min")).toHaveTextContent("Trips / min4");
    expect(tile("4xx / min")).toHaveTextContent("4xx / min18");
    expect(tile("5xx / min")).toHaveTextContent("5xx / min0");
  });

  it("shows - for null", () => {
    show(answer({ http4xxPerMinute: null, http5xxPerMinute: null }), [zeroTrust({ currentStep: 2 })]);
    expect(tile("4xx / min")).toHaveTextContent(/^4xx \/ min-$/);
    expect(tile("5xx / min")).toHaveTextContent(/^5xx \/ min-$/);
  });

  it("drops every value when a poll fails, and says so", () => {
    show(failed(1));
    for (const label of ["Trips / min", "4xx / min", "5xx / min"]) expect(tile(label).querySelector("b")).toHaveTextContent(/^-$/);
    expect(screen.getByText("No live numbers, retrying…")).toBeInTheDocument();
  });
});

describe("4xx caption", () => {
  it.each([
    [0, false],
    [-1, false],
    [1, false],
    [2, true],
    [3, true],
  ])("at zero-trust step %i: %s", (currentStep, expected) => {
    show(answer(), [zeroTrust({ currentStep })]);
    expect(screen.queryByText(CAPTION) !== null).toBe(expected);
    expect(tile("4xx / min").classList.contains("tile--expected")).toBe(expected);
  });

  it("follows the step both ways", () => {
    const { rerender } = show(answer(), [zeroTrust({ currentStep: 2 })]);
    expect(screen.getByText(CAPTION)).toBeInTheDocument();
    rerender(<TrafficTiles evidence={answer()} scenarios={[zeroTrust()]} />);
    expect(screen.queryByText(CAPTION)).not.toBeInTheDocument();
  });

  it("claims nothing while the steps are unknown", () => {
    show(answer(), undefined);
    expect(screen.queryByText(CAPTION)).not.toBeInTheDocument();
  });
});

describe("trips sparkline", () => {
  const line = () => tile("Trips / min").querySelector("path")?.getAttribute("d") ?? "";
  /** Runs of consecutive samples. */
  const runs = () => line().split("M").length - 1;
  const points = () => line().split(/[ML]/).length - 1;

  it("takes one sample every 10 s, however often it renders", () => {
    const { rerender } = show(answer({}, 0));
    for (const s of [0, 0, 1, 2, 9]) rerender(<TrafficTiles evidence={answer({}, s)} scenarios={undefined} />);
    expect(points()).toBe(1);
    rerender(<TrafficTiles evidence={answer({}, 10)} scenarios={undefined} />);
    expect(points()).toBe(2);
    expect(runs()).toBe(1);
  });

  it("samples a value that has not changed", () => {
    const first = answer({}, 0);
    const { rerender } = show(first);
    // The query cache keeps the same object for an equal answer.
    rerender(<TrafficTiles evidence={{ ...first, dataUpdatedAt: T0 + 10_000 }} scenarios={undefined} />);
    expect(points()).toBe(2);
  });

  it("keeps the last 15 samples", () => {
    const { rerender } = show(answer({}, 0));
    for (let i = 1; i < 20; i++) rerender(<TrafficTiles evidence={answer({ tripsPerMinute: i }, i * 10)} scenarios={undefined} />);
    expect(points()).toBe(15);
  });

  it("leaves a gap where no answer came", () => {
    const { rerender } = show(answer({}, 0));
    rerender(<TrafficTiles evidence={answer({}, 10)} scenarios={undefined} />);
    rerender(<TrafficTiles evidence={failed(20)} scenarios={undefined} />);
    expect(points()).toBe(2);
    rerender(<TrafficTiles evidence={answer({}, 30)} scenarios={undefined} />);
    rerender(<TrafficTiles evidence={answer({}, 40)} scenarios={undefined} />);
    expect(points()).toBe(4);
    expect(runs()).toBe(2);
  });
});
