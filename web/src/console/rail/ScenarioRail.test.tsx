import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { queryWrapper } from "../../test/query";
import { json } from "../../trips/fixtures";
import type { EvidenceView, ScenarioView } from "../api";
import { ConsoleNoticeProvider } from "../ConsoleNotice";
import { evidence, LOCKED, OPEN } from "../evidence/fixtures";
import { canary, identity, replay, resilience, zeroTrust } from "./fixtures";
import { ScenarioCard } from "./ScenarioCard";
import { ScenarioRail } from "./ScenarioRail";

const fetchMock = vi.fn<typeof fetch>();

/** What GET /scenarios answers. */
let listed: () => Promise<Response>;
/** What GET /evidence answers; nothing until a test sets it. */
let measured: () => Promise<Response>;
/** What a step request answers. */
let stepped: (path: string) => Promise<Response>;

const list = (...views: ScenarioView[]) => {
  listed = () => Promise.resolve(json(views));
};
const measure = (view: EvidenceView) => {
  measured = () => Promise.resolve(json(view));
};
const answer = (body: unknown, status = 200) => {
  stepped = () => Promise.resolve(json(body, status));
};
const errorBody = (code: string, message = code) => ({ error: { code, message } });

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

const posts = () => fetchMock.mock.calls.filter(([, init]) => init?.method === "POST").map(([path]) => String(path));
const card = (title: string) => screen.getByRole("article", { name: title });
const findCard = (title: string) => screen.findByRole("article", { name: title });
const button = (title: string, name: string | RegExp) => within(card(title)).getByRole("button", { name });
const queryButton = (title: string, name: string | RegExp) => within(card(title)).queryByRole("button", { name });
const toggle = (title: string) => button(title, title);
const poll = () => act(() => vi.advanceTimersByTimeAsync(2_000));

function renderRail(ui: ReactNode = <ScenarioRail />) {
  const Query = queryWrapper();
  return render(ui, {
    wrapper: ({ children }) => (
      <Query>
        <ConsoleNoticeProvider>{children}</ConsoleNoticeProvider>
      </Query>
    ),
  });
}

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.stubGlobal("fetch", fetchMock);
  fetchMock.mockReset();
  measured = () => new Promise(() => {});
  fetchMock.mockImplementation((input, init) => {
    const path = String(input);
    if (init?.method === "POST") return stepped(path);
    if (path === "/api/ops/evidence") return measured();
    return path === "/api/ops/scenarios" ? listed() : new Promise(() => {});
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

const user = () => userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) });

describe("collapsed cards", () => {
  it("shows an idle card's title and summary, and Start applies the first step", async () => {
    list(canary());
    answer(canary({ currentStep: 1 }));
    renderRail();

    expect(await findCard("Pricing canary")).toHaveTextContent("Shift fares to pricing v2 in steps");
    await user().click(button("Pricing canary", "Start"));

    expect(posts()).toEqual(["/api/ops/scenarios/pricing-canary/next"]);
  });

  it("shows an active card's step and an inline Next", async () => {
    list(canary({ currentStep: 2 }));
    renderRail();

    expect(await findCard("Pricing canary")).toHaveTextContent("Step 2 of 4 · 20%");
    expect(button("Pricing canary", "Next: 50%")).toBeEnabled();
    expect(screen.getByText("1 active")).toBeInTheDocument();
  });

  it.each([
    ["without an action", canary({ currentStep: 4 })],
    ["with an action", zeroTrust({ currentStep: 3 })],
  ])("has no action button at a last step %s", async (_, view) => {
    list(view);
    renderRail();
    await findCard(view.title);

    expect(within(card(view.title)).getAllByRole("button")).toEqual([toggle(view.title)]);
  });

  it("greys a blocked card and names what blocks it", async () => {
    list(canary({ currentStep: 2 }), identity({ blockedBy: ["pricing-canary"] }));
    renderRail();

    expect(await findCard("Identity routing")).toHaveClass("scenario--blocked");
    expect(card("Identity routing")).toHaveTextContent("Blocked by Pricing canary");
    expect(button("Identity routing", "Start")).toBeDisabled();
  });

  it("offers only a revert when the step is unknown", async () => {
    list(canary({ currentStep: -1 }));
    answer(canary());
    renderRail();

    expect(await findCard("Pricing canary")).toHaveTextContent("State is unclear after a manual change.");
    expect(within(card("Pricing canary")).getAllByRole("button")).toHaveLength(1);
    await user().click(button("Pricing canary", "Revert scenario"));

    expect(posts()).toEqual(["/api/ops/scenarios/pricing-canary/revert"]);
    expect(button("Pricing canary", "Start")).toBeInTheDocument();
  });

  it("lists the scenarios in the demo's order, not the server's", async () => {
    list(identity(), canary(), replay(), zeroTrust());
    renderRail();
    await findCard("Pricing canary");

    expect(screen.getAllByRole("article").map((el) => el.querySelector("h3")?.textContent)).toEqual([
      "Zero-trust lock-down",
      "Pricing canary",
      "Identity routing",
      "Replay read model",
    ]);
  });
});

describe("expanded card", () => {
  it("shows the stepper, the next step and Revert", async () => {
    list(canary({ currentStep: 2 }));
    renderRail();
    await findCard("Pricing canary");
    await user().click(toggle("Pricing canary"));

    const steps = within(card("Pricing canary")).getAllByRole("listitem");
    expect(steps.map((li) => li.className)).toEqual(["stepper__step stepper__step--done", "stepper__step stepper__step--current", "stepper__step", "stepper__step"]);
    expect(steps[1]).toHaveAttribute("aria-current", "step");
    expect(button("Pricing canary", "Next: 50%")).toBeEnabled();
    expect(button("Pricing canary", "Revert")).toBeEnabled();
    expect(toggle("Pricing canary")).toHaveAttribute("aria-expanded", "true");
  });

  it("has no Revert while reverted", async () => {
    list(canary());
    renderRail();
    await findCard("Pricing canary");
    await user().click(toggle("Pricing canary"));

    expect(button("Pricing canary", "Start")).toBeEnabled();
    expect(queryButton("Pricing canary", "Revert")).not.toBeInTheDocument();
  });

  it.each([
    ["Rerun probes", zeroTrust({ currentStep: 3 })],
    ["Rerun", replay({ currentStep: 1 })],
  ])("offers %s at a last step with an action", async (label, view) => {
    list(view);
    answer(view);
    renderRail();
    await findCard(view.title);
    await user().click(toggle(view.title));
    await user().click(button(view.title, label));

    expect(posts()).toEqual([`/api/ops/scenarios/${view.name}/rerun`]);
    expect(button(view.title, "Revert")).toBeInTheDocument();
    expect(await screen.findByRole("status")).toHaveTextContent(new RegExp(`^${view.title} · ${view.steps.at(-1)!.label} rerunin \\d+\\.\\d s$`));
  });

  it("has only Revert at a last step without an action", async () => {
    list(canary({ currentStep: 4 }));
    renderRail();
    await findCard("Pricing canary");
    await user().click(toggle("Pricing canary"));

    expect(queryButton("Pricing canary", /Next|Start|Rerun/)).not.toBeInTheDocument();
    expect(button("Pricing canary", "Revert")).toBeEnabled();
  });

  it("renders the evidence it is given", () => {
    const props = { scenario: canary({ currentStep: 1 }), onExpand: vi.fn(), onCollapse: vi.fn(), evidence: <p>79% v1</p> };
    const { rerender } = renderRail(<ScenarioCard {...props} expanded />);
    expect(screen.getByText("79% v1")).toBeInTheDocument();
    rerender(<ScenarioCard {...props} expanded={false} />);
    expect(screen.queryByText("79% v1")).not.toBeInTheDocument();
  });
});

describe("expansion", () => {
  it("expands one card at a time, and a second click collapses it", async () => {
    list(canary({ currentStep: 1 }), zeroTrust());
    renderRail();
    await findCard("Pricing canary");

    await user().click(toggle("Pricing canary"));
    await user().click(toggle("Zero-trust lock-down"));
    expect(toggle("Pricing canary")).toHaveAttribute("aria-expanded", "false");
    expect(toggle("Zero-trust lock-down")).toHaveAttribute("aria-expanded", "true");

    await user().click(toggle("Zero-trust lock-down"));
    expect(toggle("Zero-trust lock-down")).toHaveAttribute("aria-expanded", "false");
  });

  it("expands the card acted on, and polls never move it", async () => {
    list(canary({ currentStep: 1 }), zeroTrust());
    answer(canary({ currentStep: 2 }));
    renderRail();
    await findCard("Pricing canary");
    await user().click(button("Pricing canary", "Next: 20%"));
    expect(toggle("Pricing canary")).toHaveAttribute("aria-expanded", "true");

    list(canary(), zeroTrust({ currentStep: 2 }));
    await poll();
    expect(card("Zero-trust lock-down")).toHaveTextContent("Step 2 of 3");
    expect(toggle("Pricing canary")).toHaveAttribute("aria-expanded", "true");
    expect(toggle("Zero-trust lock-down")).toHaveAttribute("aria-expanded", "false");
  });

  it("keeps focus in the card when the pressed button goes away", async () => {
    list(canary({ currentStep: 3 }));
    answer(canary({ currentStep: 4 }));
    renderRail();
    await findCard("Pricing canary");
    const keys = user();
    button("Pricing canary", "Next: 100%").focus();
    await keys.keyboard("{Enter}");

    expect(await screen.findByRole("status")).toBeInTheDocument();
    expect(toggle("Pricing canary")).toHaveFocus();
  });
});

describe("stepping", () => {
  it("shows the card working, blocks other steps and leaves expansion usable", async () => {
    const response = deferred<Response>();
    list(canary({ currentStep: 1 }), zeroTrust());
    stepped = () => response.promise;
    renderRail();
    await findCard("Pricing canary");
    // One tick, so the second click lands before the first has re-rendered.
    const next = button("Pricing canary", "Next: 20%");
    act(() => {
      next.click();
      next.click();
    });

    await waitFor(() => expect(card("Pricing canary")).toHaveTextContent("Applying 20%…"));
    expect(card("Pricing canary")).toHaveAttribute("aria-busy", "true");
    fireEvent.click(button("Zero-trust lock-down", "Start"));
    expect(button("Zero-trust lock-down", "Start")).toHaveAttribute("aria-disabled", "true");
    expect(posts()).toHaveLength(1);
    expect(toggle("Zero-trust lock-down")).toHaveAttribute("aria-expanded", "false");
    fireEvent.click(toggle("Zero-trust lock-down"));
    expect(toggle("Zero-trust lock-down")).toHaveAttribute("aria-expanded", "true");
    expect(card("Pricing canary")).toHaveTextContent("Applying 20%…");

    await act(async () => response.resolve(json(canary({ currentStep: 2 }))));
    await waitFor(() => expect(card("Pricing canary")).toHaveTextContent("Step 2 of 4 · 20%"));
    expect(button("Zero-trust lock-down", "Start")).not.toHaveAttribute("aria-disabled");
  });

  it("announces the step with the time its request took", async () => {
    const response = deferred<Response>();
    list(zeroTrust({ currentStep: 1 }));
    stepped = () => response.promise;
    renderRail();
    await findCard("Zero-trust lock-down");
    fireEvent.click(button("Zero-trust lock-down", "Next: Lock down"));
    await act(() => vi.advanceTimersByTimeAsync(2_400));
    await act(async () => response.resolve(json(zeroTrust({ currentStep: 2 }))));

    const notice = await screen.findByRole("status");
    expect(notice).toHaveTextContent(/^Zero-trust lock-down · Lock down appliedverified in 2\.[45] s$/);
    expect(notice).toHaveClass("console__notice--ok");
  });

  it.each([
    ["Pricing canary · 20% applied", canary({ currentStep: 1 })],
    ["Zero-trust lock-down · Attack (open) done", zeroTrust()],
    ["Zero-trust lock-down · Attack again done", zeroTrust({ currentStep: 2 })],
    ["Replay read model · Kill query service done", replay()],
    ["Resilience · Break one replica done", resilience()],
    ["Resilience · Apply retries done", resilience({ currentStep: 1 })],
  ])("announces %s, without claiming it was verified", async (title, view) => {
    list(view);
    answer({ ...view, currentStep: view.currentStep + 1 });
    renderRail();
    await findCard(view.title);
    fireEvent.click(button(view.title, /^(Start|Next)/));

    const notice = await screen.findByRole("status");
    expect(notice.querySelector("b")).toHaveTextContent(title);
    expect(notice.querySelector("span")?.textContent).toMatch(/^in \d+\.\d s$/);
  });

  it("never announces a step in 0.0 s", async () => {
    list(canary());
    answer(canary({ currentStep: 1 }));
    renderRail();
    await findCard("Pricing canary");
    vi.spyOn(performance, "now").mockReturnValue(1_000);
    fireEvent.click(button("Pricing canary", "Start"));

    expect(await screen.findByRole("status")).toHaveTextContent(/in 0\.1 s$/);
  });

  it.each([0, -1])("announces the step it asked for when the answer is at step %i", async (currentStep) => {
    list(canary());
    answer(canary({ currentStep }));
    renderRail();
    await findCard("Pricing canary");
    await user().click(button("Pricing canary", "Start"));

    expect(await screen.findByRole("status")).toHaveTextContent(/^Pricing canary · 0%in \d+\.\d s$/);
  });

  it("announces a revert", async () => {
    list(canary({ currentStep: 2 }));
    answer(canary());
    renderRail();
    await findCard("Pricing canary");
    await user().click(toggle("Pricing canary"));
    await user().click(button("Pricing canary", "Revert"));

    expect(posts()).toEqual(["/api/ops/scenarios/pricing-canary/revert"]);
    expect(await screen.findByRole("status")).toHaveTextContent(/^Pricing canary · Revertedin \d+\.\d s$/);
    expect(button("Pricing canary", "Start")).toBeInTheDocument();
  });

  it("uses the answer at once, blocks the excluded cards, and drops a poll already in flight", async () => {
    list(canary(), identity());
    renderRail();
    await findCard("Pricing canary");
    const stale = deferred<Response>();
    listed = () => stale.promise;
    await poll();
    answer(canary({ currentStep: 1 }));
    await user().click(button("Pricing canary", "Start"));

    await waitFor(() => expect(card("Pricing canary")).toHaveTextContent("Step 1 of 4 · 0%"));
    expect(card("Identity routing")).toHaveTextContent("Blocked by Pricing canary");

    await act(async () => stale.resolve(json([canary(), identity()])));
    expect(card("Pricing canary")).toHaveTextContent("Step 1 of 4 · 0%");
  });
});

describe("failed steps", () => {
  async function fail(body: unknown, status: number) {
    list(canary({ currentStep: 1 }), identity());
    answer(body, status);
    renderRail();
    await findCard("Pricing canary");
    await user().click(button("Pricing canary", "Next: 20%"));
    return screen.findByRole("status");
  }

  it("asks to try again when the engine is busy, and leaves the card as it was", async () => {
    const notice = await fail(errorBody("engine_busy"), 409);

    expect(notice).toHaveTextContent(/^Busy, try again$/);
    expect(notice).toHaveClass("console__notice--warn");
    expect(card("Pricing canary")).toHaveTextContent("Step 1 of 4 · 0%");
    expect(button("Pricing canary", "Next: 20%")).not.toHaveAttribute("aria-disabled");
  });

  it("names the scenario that blocks a step", async () => {
    const notice = await fail({ ...errorBody("scenario_conflict"), blockedBy: ["identity-routing"] }, 409);

    expect(notice).toHaveTextContent(/^Blocked by Identity routing$/);
    expect(notice).toHaveClass("console__notice--warn");
  });

  it("refetches and shows the unknown state on step_unknown", async () => {
    list(canary({ currentStep: 1 }));
    stepped = () => {
      list(canary({ currentStep: -1 }));
      return Promise.resolve(json(errorBody("step_unknown"), 409));
    };
    renderRail();
    await findCard("Pricing canary");
    await user().click(button("Pricing canary", "Next: 20%"));

    expect(await screen.findByText("State is unclear after a manual change.")).toBeInTheDocument();
    expect(screen.getByRole("status")).toHaveTextContent(/^Pricing canary · State is unclear$/);
  });

  it.each([
    [500, errorBody("internal", "engine: long text"), "HTTP 500, may be partly applied"],
    [403, {}, "presenter access only"],
    [409, errorBody("last_step", "scenario is already at its last step"), "scenario is already at its last step"],
  ])("says what failed on a %i", async (status, body, detail) => {
    const notice = await fail(body, status);

    expect(notice).toHaveTextContent(`Pricing canary · 20% failed${detail}`);
    expect(notice).toHaveClass("console__notice--danger");
  });

  it("says what failed when the server cannot be reached", async () => {
    list(canary({ currentStep: 2 }));
    stepped = () => Promise.reject(new TypeError("Failed to fetch"));
    renderRail();
    await findCard("Pricing canary");
    await user().click(toggle("Pricing canary"));
    await user().click(button("Pricing canary", "Revert"));

    expect(await screen.findByRole("status")).toHaveTextContent(/^Pricing canary · Revert failedno answer from the server$/);
  });
});

describe("evidence", () => {
  const bar = (title: string) => card(title).querySelector(".scenario__glance");
  const struck = () => [...card("Zero-trust lock-down").querySelectorAll("s")].map((s) => s.textContent);

  it("shows the split as a thin bar on active collapsed quote cards only", async () => {
    list(canary({ currentStep: 2 }), identity(), zeroTrust({ currentStep: 1 }));
    measure(evidence({ quotes: { v1: 79, v2: 21 } }));
    renderRail();
    await waitFor(() => expect(bar("Pricing canary")).toHaveTextContent("Quotes in the last minute: v1 79%, v2 21%"));
    expect(bar("Identity routing")).toBeNull();
    expect(bar("Zero-trust lock-down")).toBeNull();

    await user().click(toggle("Pricing canary"));
    expect(bar("Pricing canary")).toBeNull();
    expect(card("Pricing canary")).toHaveTextContent("v1 79% · 79");
  });

  it("keeps the first attack's results while the card is collapsed, and forgets them on a revert", async () => {
    list(zeroTrust());
    measure(evidence());
    const attack = deferred<Response>();
    stepped = () => attack.promise;
    renderRail();
    await findCard("Zero-trust lock-down");
    await poll();
    fireEvent.click(button("Zero-trust lock-down", "Start"));
    measure(evidence({ probes: OPEN }));
    await poll();
    expect(card("Zero-trust lock-down")).toHaveTextContent("Got through: 200");
    await act(async () => attack.resolve(json(zeroTrust({ currentStep: 1 }))));

    await user().click(toggle("Zero-trust lock-down"));
    list(zeroTrust({ currentStep: 3 }));
    measure(evidence({ probes: LOCKED }));
    await poll();
    await user().click(toggle("Zero-trust lock-down"));
    expect(struck()).toEqual(["200", "200", "5 events"]);

    list(zeroTrust());
    await poll();
    list(zeroTrust({ currentStep: 3 }));
    await poll();
    expect(struck()).toEqual([]);
  });

  it("drops the numbers when a poll fails, and shows them again when one succeeds", async () => {
    list(canary({ currentStep: 2 }));
    measure(evidence({ quotes: { v1: 79, v2: 21 } }));
    renderRail();
    await findCard("Pricing canary");
    await user().click(toggle("Pricing canary"));
    await waitFor(() => expect(card("Pricing canary")).toHaveTextContent("v1 79% · 79"));

    measured = () => Promise.resolve(json(errorBody("internal"), 500));
    await poll();
    expect(card("Pricing canary")).toHaveTextContent("No live numbers, retrying…");
    expect(card("Pricing canary")).not.toHaveTextContent("79%");

    measure(evidence({ quotes: { v1: 1, v2: 1 } }));
    await poll();
    expect(card("Pricing canary")).toHaveTextContent("v1 50% · 1");
  });
});

describe("reading the scenarios", () => {
  it("shows that it is loading, then that it cannot load, without flickering between the two", async () => {
    const first = deferred<Response>();
    listed = () => first.promise;
    renderRail();
    expect(screen.getByText("Loading scenarios…")).toBeInTheDocument();

    await act(async () => first.resolve(json(errorBody("internal"), 500)));
    expect(await screen.findByText("Can't load the scenarios. Retrying…")).toBeInTheDocument();
    listed = () => new Promise(() => {});
    await poll();
    expect(screen.getByText("Can't load the scenarios. Retrying…")).toBeInTheDocument();
  });

  it("says the steps may be out of date while polls fail", async () => {
    list(canary({ currentStep: 2 }));
    renderRail();
    await findCard("Pricing canary");
    listed = () => Promise.reject(new TypeError("Failed to fetch"));
    await poll();

    expect(await screen.findByText("Not updating, may be out of date")).toBeInTheDocument();
    expect(screen.queryByText("1 active")).not.toBeInTheDocument();
    expect(card("Pricing canary")).toHaveTextContent("Step 2 of 4 · 20%");

    list(canary({ currentStep: 3 }));
    await poll();
    expect(await screen.findByText("1 active")).toBeInTheDocument();
  });
});

describe("YAML", () => {
  const writeText = vi.fn<(text: string) => Promise<void>>();

  async function openDrawer(view: ScenarioView) {
    list(view);
    renderRail();
    await findCard(view.title);
    const person = user();
    Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText } });
    await person.click(toggle(view.title));
    await person.click(button(view.title, "Expand"));
    return person;
  }

  // In braces: Vitest calls a function returned from beforeEach as a teardown.
  beforeEach(() => {
    writeText.mockReset();
  });

  it("shows the current step's manifests", async () => {
    list(canary({ currentStep: 2 }));
    renderRail();
    await findCard("Pricing canary");
    await user().click(toggle("Pricing canary"));

    expect(card("Pricing canary")).toHaveTextContent("Applied · step 2");
    expect(card("Pricing canary")).toHaveTextContent("scn-pricing-canary-20");
  });

  it("keeps showing the last applied manifests at a step that applies none", async () => {
    list(zeroTrust({ currentStep: 3 }));
    renderRail();
    await findCard("Zero-trust lock-down");
    await user().click(toggle("Zero-trust lock-down"));

    expect(card("Zero-trust lock-down")).toHaveTextContent("Applied · step 2");
    expect(card("Zero-trust lock-down")).toHaveTextContent("AuthorizationPolicy");
  });

  it.each([canary(), zeroTrust({ currentStep: 1 })])("shows none before anything is applied", async (view) => {
    list(view);
    renderRail();
    await findCard(view.title);
    await user().click(toggle(view.title));

    expect(queryButton(view.title, "Expand")).not.toBeInTheDocument();
  });

  it("opens the full YAML, copies it, and closes on Escape", async () => {
    const lines = Array.from({ length: 40 }, (_, i) => `key${i}: value`).join("\n");
    const view = canary({ currentStep: 1 });
    view.steps[0]!.manifests = lines;
    writeText.mockResolvedValue();
    const person = await openDrawer(view);

    const drawer = screen.getByRole("dialog", { name: "Pricing canary · step 1 YAML" });
    expect(drawer.querySelector("pre")?.textContent).toBe(lines);
    await person.click(within(drawer).getByRole("button", { name: "Copy" }));
    expect(writeText).toHaveBeenCalledWith(lines);
    expect(within(drawer).getByRole("button", { name: "Copied" })).toBeInTheDocument();
    await act(() => vi.advanceTimersByTimeAsync(2_000));
    expect(within(drawer).getByRole("button", { name: "Copy" })).toBeInTheDocument();

    await person.keyboard("{Escape}");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(button("Pricing canary", "Expand")).toHaveFocus();
  });

  it("says when copying fails", async () => {
    writeText.mockRejectedValue(new Error("denied"));
    const person = await openDrawer(canary({ currentStep: 1 }));
    await person.click(screen.getByRole("button", { name: "Copy" }));

    expect(screen.getByRole("button", { name: "Copy failed" })).toBeInTheDocument();
  });
});
