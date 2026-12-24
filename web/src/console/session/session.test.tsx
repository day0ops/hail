import { act, fireEvent, render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { queryWrapper } from "../../test/query";
import { json } from "../../trips/fixtures";
import { ConsoleNoticeProvider } from "../ConsoleNotice";
import { zeroTrust } from "../rail/fixtures";
import { ScenarioRail } from "../rail/ScenarioRail";
import { EndSessionDialog } from "./EndSessionDialog";
import { ResetDialog } from "./ResetDialog";

const fetchMock = vi.fn<typeof fetch>();
const onReset = vi.fn();

/** What each POST answers, by path. */
let answers: Record<string, () => Promise<Response>>;

const RESET = "/api/ops/reset";
const END = "/api/ops/end-session";

const steps = [
  { name: "revert-scenarios", durationMs: 1_240 },
  { name: "stop-simulators", durationMs: 85 },
];
const failed = (failedStep: string, over: object = {}) => () =>
  Promise.resolve(json({ error: { code: "reset_failed", message: "boom" }, failedStep, steps: [], ...over }, 500));
const resetDone = () => Promise.resolve(json({ durationMs: 18_400, steps }));
const endDone = (guestsDeleted: number) => () => Promise.resolve(json({ guestsDeleted, reset: { durationMs: 21_000, steps } }));

function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>((r) => (resolve = r));
  return { promise, resolve };
}

function Harness({ kind }: { kind: "reset" | "end" }) {
  const [open, setOpen] = useState(false);
  const Shown = kind === "reset" ? ResetDialog : EndSessionDialog;
  return (
    <>
      <button onClick={() => setOpen(true)}>Open</button>
      {open && <Shown onClose={() => setOpen(false)} onReset={onReset} />}
      <ScenarioRail />
    </>
  );
}

const user = () => userEvent.setup({ advanceTimers: (ms) => vi.advanceTimersByTime(ms) });
const press = (name: string) => user().click(within(screen.getByRole("dialog")).getByRole("button", { name }));
const button = (name: string) => within(screen.getByRole("dialog")).getByRole("button", { name });
const posts = () => fetchMock.mock.calls.filter(([, init]) => init?.method === "POST").map(([path]) => String(path));
const gets = (path: string) => fetchMock.mock.calls.filter(([input]) => String(input) === path).length;

async function open(kind: "reset" | "end") {
  const Query = queryWrapper();
  render(<Harness kind={kind} />, {
    wrapper: ({ children }) => (
      <Query>
        <ConsoleNoticeProvider>{children}</ConsoleNoticeProvider>
      </Query>
    ),
  });
  await screen.findByRole("article", { name: "Zero-trust lock-down" });
  await user().click(screen.getByRole("button", { name: "Open" }));
}

beforeEach(() => {
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.stubGlobal("fetch", fetchMock);
  onReset.mockClear();
  fetchMock.mockReset();
  answers = {};
  fetchMock.mockImplementation((input, init) => {
    const path = String(input);
    if (init?.method === "POST") {
      return new Promise((resolve, reject) => {
        init.signal?.addEventListener("abort", () => reject(init.signal!.reason as Error));
        answers[path]!().then(resolve, reject);
      });
    }
    if (path === "/api/join/code") return Promise.resolve(json({ code: "J9SGRJ", joinUrl: "x", guests: 1, cap: 100 }));
    return path === "/api/ops/scenarios" ? Promise.resolve(json([zeroTrust()])) : new Promise(() => {});
  });
});

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.useRealTimers();
});

describe("confirming", () => {
  it.each([
    ["reset", "Reset the demo?", "Reverts every scenario, restarts the simulators and clears live trips. Guests stay joined."],
    ["end", "End the session?", "Rotates the join code, removes every guest and their rides, then resets the demo."],
  ] as const)("says what %s does, and a stray Enter only cancels", async (kind, title, body) => {
    await open(kind);

    expect(screen.getByRole("dialog", { name: title })).toHaveTextContent(body);
    await user().keyboard("{Enter}");

    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(posts()).toEqual([]);
  });

  it("sends one request for a double click", async () => {
    answers[RESET] = () => new Promise(() => {});
    await open("reset");
    const confirm = button("Reset");
    act(() => {
      fireEvent.click(confirm);
      fireEvent.click(confirm);
    });
    await screen.findByRole("timer");
    expect(posts()).toEqual([RESET]);
  });
});

describe("running", () => {
  it("counts the seconds, and Escape, the backdrop and the buttons do nothing", async () => {
    answers[RESET] = () => new Promise(() => {});
    await open("reset");
    await press("Reset");

    expect(screen.getByRole("heading", { name: "Resetting the demo" })).toHaveFocus();
    expect(button("Cancel")).toBeDisabled();
    expect(button("Reset")).toBeDisabled();
    await act(() => vi.advanceTimersByTimeAsync(12_200));
    expect(screen.getByRole("timer")).toHaveTextContent(/^12 s$/);

    await user().keyboard("{Escape}");
    fireEvent.click(screen.getByRole("dialog"));
    expect(screen.getByRole("dialog")).toBeInTheDocument();
  });

  it("holds back every step while it runs", async () => {
    const answer = deferred<Response>();
    answers[RESET] = () => answer.promise;
    await open("reset");
    const start = screen.getByRole("button", { name: "Start", hidden: true });
    await press("Reset");

    expect(start).toHaveAttribute("aria-disabled", "true");
    fireEvent.click(start);
    expect(posts()).toEqual([RESET]);

    await act(async () => answer.resolve(await resetDone()));
    await vi.waitFor(() => expect(start).not.toHaveAttribute("aria-disabled"));
  });

  it("names the step it waits for, until that step ends", async () => {
    const step = deferred<Response>();
    answers["/api/ops/scenarios/zero-trust/next"] = () => step.promise;
    answers[RESET] = () => new Promise(() => {});
    await open("reset");
    fireEvent.click(screen.getByRole("button", { name: "Start", hidden: true }));
    await press("Reset");

    expect(screen.getByText("Waiting for Zero-trust lock-down to finish its step")).toBeInTheDocument();
    await act(async () => step.resolve(json(zeroTrust({ currentStep: 1 }))));
    expect(await screen.findByText("Keeps running if this page is closed")).toBeInTheDocument();
  });
});

describe("success", () => {
  it("closes, says how long the reset took and refetches the console", async () => {
    answers[RESET] = resetDone;
    await open("reset");
    const before = [gets("/api/ops/scenarios"), gets("/api/join/code")];
    await press("Reset");

    expect(await screen.findByText("Demo reset in 18.4 s")).toBeInTheDocument();
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(onReset).toHaveBeenCalledOnce();
    expect(gets("/api/ops/scenarios")).toBeGreaterThan(before[0]!);
    expect(gets("/api/join/code")).toBeGreaterThan(before[1]!);
  });

  it.each([
    [12, "12 guests"],
    [1, "1 guest"],
    [0, "0 guests"],
  ])("counts %s removed", async (n, shown) => {
    answers[END] = endDone(n);
    await open("end");
    await press("End session");

    expect(await screen.findByText(`Session ended · ${shown} removed · reset in 21.0 s`)).toBeInTheDocument();
  });
});

describe("failure", () => {
  it("shows the failed step, the steps with their times and the state, and Retry runs it again", async () => {
    answers[RESET] = failed("purge-streams", {
      steps: [...steps, { name: "purge-streams", durationMs: 75_010, failed: true }, { name: "start-simulators", durationMs: 40 }],
    });
    await open("reset");
    await press("Reset");

    expect(await screen.findByRole("heading", { name: "Failed at Clear live trips" })).toHaveFocus();
    expect(screen.getByText("The scenarios are reverted. Live trips may be only partly cleared.")).toBeInTheDocument();
    const rows = within(screen.getByRole("list", { name: "Steps" })).getAllByRole("listitem");
    expect(rows.map((r) => r.textContent)).toEqual([
      "Revert scenarios1.2 s",
      "Stop simulators85 ms",
      "Clear live trips (failed)75.0 s",
      "Start simulators40 ms",
    ]);
    expect(onReset).not.toHaveBeenCalled();

    answers[RESET] = resetDone;
    await press("Retry");
    expect(await screen.findByText("Demo reset in 18.4 s")).toBeInTheDocument();
  });

  it("says when the simulators could not be started again", async () => {
    answers[RESET] = failed("restart-services", {
      steps: [
        { name: "restart-services", durationMs: 9, failed: true },
        { name: "start-simulators", durationMs: 40, failed: true },
      ],
    });
    await open("reset");
    await press("Reset");

    expect(await screen.findByText(/The simulators may still be stopped\.$/)).toBeInTheDocument();
  });

  it.each([
    ["lock-engine", 0, "Failed at Engine lock", "Another step or reset was still running. Nothing was changed."],
    ["rotate-code", 0, "Failed at Change the join code", "The join code may have changed. No guests were removed and the demo was not reset."],
    // The server cannot say how many were removed before this failed, so neither does the dialog.
    ["delete-guests", 0, "Failed at Remove guests", "The join code changed, but some guests may still be joined. The demo was not reset."],
    [
      "wait-available",
      12,
      "Failed at Wait for services",
      "The join code changed and 12 guests were removed. Everything is cleared, but some services were not ready in time.",
    ],
    ["", 1, "Failed at an unknown step", "The join code changed and 1 guest was removed."],
  ])("says what an end session that failed at %s left behind", async (step, guestsDeleted, title, detail) => {
    answers[END] = failed(step, { guestsDeleted });
    await open("end");
    await press("End session");

    expect(await screen.findByRole("heading", { name: title })).toBeInTheDocument();
    expect(screen.getByText(detail)).toBeInTheDocument();
    expect(screen.queryByRole("list", { name: "Steps" })).not.toBeInTheDocument();
  });

  it.each([
    ["counts the guests a failed try had removed", failed("purge-streams", { guestsDeleted: 12 }), "12 guests"],
    ["gives no count when a try's own is not known", failed("delete-guests", { guestsDeleted: 0 }), "every guest"],
    ["counts from zero after a refusal", () => Promise.resolve(json({}, 403)), "0 guests"],
  ])("on a retry, %s", async (_, first, shown) => {
    answers[END] = first;
    await open("end");
    await press("End session");
    await screen.findByRole("button", { name: "Retry" });

    answers[END] = endDone(0);
    await press("Retry");
    expect(await screen.findByText(`Session ended · ${shown} removed · reset in 21.0 s`)).toBeInTheDocument();
  });

  const MAYBE = "It may still be running. Retry is safe: it waits for that run to finish, then starts over.";

  it.each([
    ["a gateway timeout", () => Promise.resolve(new Response("upstream request timeout", { status: 504 })), "No answer after 90 s; check ops-api", MAYBE],
    ["a 500 without a body", () => Promise.resolve(new Response(null, { status: 500 })), "HTTP 500 from the server", MAYBE],
    ["a lost connection", () => Promise.reject(new TypeError("Failed to fetch")), "No answer from the server", MAYBE],
    ["a 403", () => Promise.resolve(new Response(null, { status: 403 })), "Presenter access only", "This request changed nothing."],
  ])("claims no more than is known after %s", async (_, answer, title, detail) => {
    answers[RESET] = answer;
    await open("reset");
    await press("Reset");

    expect(await screen.findByRole("heading", { name: title })).toBeInTheDocument();
    expect(screen.getByText(detail)).toBeInTheDocument();
    await press("Close");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });

  it("gives up after 90 s without an answer", async () => {
    const timeout = vi.spyOn(AbortSignal, "timeout").mockImplementation((ms) => {
      const ctrl = new AbortController();
      setTimeout(() => ctrl.abort(new DOMException("timed out", "TimeoutError")), ms);
      return ctrl.signal;
    });
    answers[RESET] = () => new Promise(() => {});
    await open("reset");
    await press("Reset");
    expect(timeout).toHaveBeenLastCalledWith(90_000);

    await act(() => vi.advanceTimersByTimeAsync(90_000));
    expect(await screen.findByRole("heading", { name: "No answer after 90 s; check ops-api" })).toBeInTheDocument();
  });
});
