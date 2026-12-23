import { act, fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ConsoleNoticeProvider, useConsoleNotice } from "./ConsoleNotice";

function Buttons() {
  const show = useConsoleNotice();
  return (
    <>
      <button onClick={() => show({ tone: "ok", title: "Demo reset", detail: "in 18.4 s" })}>first</button>
      <button onClick={() => show({ tone: "ok", title: "Reverted" })}>second</button>
      <button onClick={() => show({ tone: "warn", title: "Busy, try again" })}>refused</button>
      <button onClick={() => show({ tone: "danger", title: "Step failed" })}>failed</button>
    </>
  );
}

const click = (name: string) => fireEvent.click(screen.getByRole("button", { name }));
const advance = (ms: number) => act(() => vi.advanceTimersByTime(ms));

beforeEach(() => {
  vi.useFakeTimers();
});

afterEach(() => {
  vi.useRealTimers();
  vi.restoreAllMocks();
});

describe("ConsoleNotice", () => {
  it("shows a notice and hides it after 4 s", () => {
    render(<Buttons />, { wrapper: ConsoleNoticeProvider });
    expect(screen.queryByRole("status")).not.toBeInTheDocument();

    click("first");
    expect(screen.getByRole("status")).toHaveTextContent("Demo resetin 18.4 s");
    advance(3_999);
    expect(screen.getByRole("status")).toBeInTheDocument();
    advance(1);
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("gives a newer notice its own full 4 s", () => {
    render(<Buttons />, { wrapper: ConsoleNoticeProvider });
    click("first");
    advance(3_000);
    click("second");
    advance(3_999);

    expect(screen.getByRole("status")).toHaveTextContent(/^Reverted$/);
    advance(1);
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it.each(["failed", "refused"])("keeps a step that %s on screen until it is dismissed", (name) => {
    render(<Buttons />, { wrapper: ConsoleNoticeProvider });
    // A timer left from the notice it replaces must not take it down.
    click("first");
    click(name);
    advance(60_000);
    expect(screen.getByRole("status")).toBeInTheDocument();

    click("Dismiss");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("replaces a failure with the next notice, which goes by itself again", () => {
    render(<Buttons />, { wrapper: ConsoleNoticeProvider });
    click("failed");
    click("second");
    expect(screen.getByRole("status")).toHaveTextContent(/^Reverted$/);
    expect(screen.queryByRole("button", { name: "Dismiss" })).not.toBeInTheDocument();
    advance(4_000);
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("can be dismissed from the keyboard", async () => {
    vi.useRealTimers();
    render(<Buttons />, { wrapper: ConsoleNoticeProvider });
    click("failed");
    screen.getByRole("button", { name: "failed" }).focus();
    await userEvent.tab();
    expect(screen.getByRole("button", { name: "Dismiss" })).toHaveFocus();
    await userEvent.keyboard("{Enter}");
    expect(screen.queryByRole("status")).not.toBeInTheDocument();
  });

  it("throws outside its provider", () => {
    vi.spyOn(console, "error").mockImplementation(() => {});
    expect(() => render(<Buttons />)).toThrow("useConsoleNotice must be used inside ConsoleNoticeProvider");
  });
});
