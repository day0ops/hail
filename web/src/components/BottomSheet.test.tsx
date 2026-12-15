import { fireEvent, render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { BottomSheet, DRAG_SLOP, PeekEnd, SHEET_TOP_GAP, settle, snapHeights, type Snap } from "./BottomSheet";

describe("snapHeights", () => {
  it("places peek at the marker, half at half the area and full below the top gap", () => {
    expect(snapHeights({ container: 800, content: 760, peek: 150 })).toEqual({ peek: 150, half: 400, full: 800 - SHEET_TOP_GAP });
  });

  it("collapses half and full onto short content", () => {
    expect(snapHeights({ container: 800, content: 300, peek: 120 })).toEqual({ peek: 120, half: 300, full: 300 });
  });

  it("uses half as peek when the content has no peek marker", () => {
    expect(snapHeights({ container: 800, content: 600, peek: null })).toEqual({ peek: 400, half: 400, full: 600 });
  });
});

describe("settle", () => {
  const heights = { peek: 150, half: 400, full: 744 };

  it("rests on the nearest snap when released still", () => {
    expect(settle(heights, 260, 0)).toBe("peek");
    expect(settle(heights, 300, 0)).toBe("half");
    expect(settle(heights, 600, 0)).toBe("full");
  });

  it("follows a fling past the nearest snap", () => {
    expect(settle(heights, 200, 0.6)).toBe("half");
    expect(settle(heights, 200, 1.5)).toBe("full");
    expect(settle(heights, 700, -1.2)).toBe("peek");
  });
});

// Layout jsdom does not compute: the map area, the content and the peek marker.
const LAYOUT = { container: 800, grabber: 24, inner: 560, marker: 110, gap: 12, padBottom: 18 };

class StubResizeObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
}

function stubLayout() {
  vi.stubGlobal("ResizeObserver", StubResizeObserver);
  vi.spyOn(HTMLElement.prototype, "clientHeight", "get").mockImplementation(function (this: HTMLElement) {
    return this.dataset.testid === "area" ? LAYOUT.container : 0;
  });
  vi.spyOn(HTMLElement.prototype, "offsetHeight", "get").mockImplementation(function (this: HTMLElement) {
    if (this.classList.contains("sheet__grabber")) return LAYOUT.grabber;
    if (this.classList.contains("sheet__inner")) return LAYOUT.inner;
    return 0;
  });
  vi.spyOn(HTMLElement.prototype, "offsetTop", "get").mockImplementation(function (this: HTMLElement) {
    if (this.hasAttribute("data-sheet-peek")) return LAYOUT.marker;
    if (this.previousElementSibling?.hasAttribute("data-sheet-peek")) return LAYOUT.marker + LAYOUT.gap;
    return 0;
  });
  vi.spyOn(HTMLElement.prototype, "offsetParent", "get").mockImplementation(function (this: HTMLElement) {
    return this.parentElement?.closest(".sheet__inner") ?? null;
  });
  const real = window.getComputedStyle;
  vi.spyOn(window, "getComputedStyle").mockImplementation((el, pseudo) => {
    const style = real(el, pseudo);
    if ((el as HTMLElement).classList.contains("sheet__inner")) {
      return { ...style, paddingBottom: `${LAYOUT.padBottom}px`, transform: style.transform } as CSSStyleDeclaration;
    }
    return style;
  });
}

// peek = grabber + top of the block after the marker; half = 50% of 800; full = grabber + inner.
const PEEK = LAYOUT.grabber + LAYOUT.marker + LAYOUT.gap;
const HALF = 400;
const FULL = LAYOUT.grabber + LAYOUT.inner;

function Harness({ initial, onSnap, onHeight }: { initial: Snap; onSnap?: (s: Snap) => void; onHeight?: (h: number) => void }) {
  const [snap, setSnap] = useState<Snap>(initial);
  return (
    <div data-testid="area">
      <BottomSheet
        label="Ride"
        snap={snap}
        onSnapChange={(s) => {
          onSnap?.(s);
          setSnap(s);
        }}
        onHeightChange={onHeight}
      >
        <p>Summary</p>
        <PeekEnd />
        <button type="button">Cancel</button>
      </BottomSheet>
    </div>
  );
}

const pointer = { pointerId: 1, isPrimary: true, button: 0 };

describe("BottomSheet", () => {
  beforeEach(() => {
    stubLayout();
    vi.useFakeTimers({ toFake: ["performance"] });
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it("reports the visible height of each snap", () => {
    const onHeight = vi.fn();
    const { rerender } = render(<Harness initial="peek" onHeight={onHeight} />);
    expect(onHeight).toHaveBeenLastCalledWith(PEEK);
    const sheet = screen.getByRole("region", { name: "Ride" });
    expect(sheet.style.transform).toBe(`translateY(${FULL - PEEK}px)`);
    expect(sheet.style.height).toBe(`${FULL}px`);
    rerender(<div />);
    render(<Harness initial="half" onHeight={onHeight} />);
    expect(onHeight).toHaveBeenLastCalledWith(HALF);
  });

  it("pads a peek marker with nothing after it like the end of the content", () => {
    const onHeight = vi.fn();
    render(
      <div data-testid="area">
        <BottomSheet label="Ride" snap="peek" onSnapChange={() => {}} onHeightChange={onHeight}>
          <p>Summary</p>
          <PeekEnd />
        </BottomSheet>
      </div>,
    );
    expect(onHeight).toHaveBeenLastCalledWith(LAYOUT.grabber + LAYOUT.marker + LAYOUT.padBottom);
  });

  it("toggles between full and peek with Enter and Space on the grabber", async () => {
    vi.useRealTimers();
    const user = userEvent.setup();
    const onSnap = vi.fn();
    render(<Harness initial="half" onSnap={onSnap} />);
    const grabber = screen.getByRole("button", { name: "Expand ride details" });
    expect(grabber).toHaveAttribute("aria-expanded", "false");
    grabber.focus();
    await user.keyboard("{Enter}");
    expect(onSnap).toHaveBeenLastCalledWith("full");
    const collapse = screen.getByRole("button", { name: "Collapse ride details" });
    expect(collapse).toHaveAttribute("aria-expanded", "true");
    await user.keyboard(" ");
    expect(onSnap).toHaveBeenLastCalledWith("peek");
  });

  it("counts half as expanded when the content is no taller than half", async () => {
    vi.useRealTimers();
    const tall = LAYOUT.inner;
    LAYOUT.inner = 300;
    try {
      const user = userEvent.setup();
      const onSnap = vi.fn();
      render(<Harness initial="half" onSnap={onSnap} />);
      const grabber = screen.getByRole("button", { name: "Collapse ride details" });
      expect(grabber).toHaveAttribute("aria-expanded", "true");
      grabber.focus();
      await user.keyboard("{Enter}");
      expect(onSnap).toHaveBeenLastCalledWith("peek");
    } finally {
      LAYOUT.inner = tall;
    }
  });

  it("snaps to the release point of a slow drag", () => {
    const onSnap = vi.fn();
    render(<Harness initial="peek" onSnap={onSnap} />);
    const sheet = screen.getByRole("region", { name: "Ride" });
    fireEvent.pointerDown(sheet, { ...pointer, clientY: 700 });
    for (let y = 690; y >= 420; y -= 10) {
      vi.advanceTimersByTime(16);
      fireEvent.pointerMove(sheet, { ...pointer, clientY: y });
      // The sheet follows the finger 1:1 while it is down.
      expect(sheet.style.transform).toBe(`translateY(${FULL - (PEEK + 700 - y)}px)`);
    }
    vi.advanceTimersByTime(200);
    fireEvent.pointerMove(sheet, { ...pointer, clientY: 420 });
    fireEvent.pointerUp(sheet, { ...pointer, clientY: 420 });
    expect(onSnap).toHaveBeenLastCalledWith("half");
  });

  it("snaps back when a slow drag does not pass the midpoint to the next snap", () => {
    const onSnap = vi.fn();
    render(<Harness initial="peek" onSnap={onSnap} />);
    const sheet = screen.getByRole("region", { name: "Ride" });
    fireEvent.pointerDown(sheet, { ...pointer, clientY: 700 });
    vi.advanceTimersByTime(16);
    fireEvent.pointerMove(sheet, { ...pointer, clientY: 640 });
    vi.advanceTimersByTime(200);
    fireEvent.pointerMove(sheet, { ...pointer, clientY: 640 });
    fireEvent.pointerUp(sheet, { ...pointer, clientY: 640 });
    expect(onSnap).not.toHaveBeenCalled();
    expect(sheet.style.transform).toBe(`translateY(${FULL - PEEK}px)`);
  });

  it("carries a quick flick past the nearest snap", () => {
    const onSnap = vi.fn();
    render(<Harness initial="peek" onSnap={onSnap} />);
    const sheet = screen.getByRole("region", { name: "Ride" });
    fireEvent.pointerDown(sheet, { ...pointer, clientY: 700 });
    for (const y of [690, 670, 650]) {
      vi.advanceTimersByTime(16);
      fireEvent.pointerMove(sheet, { ...pointer, clientY: y });
    }
    fireEvent.pointerUp(sheet, { ...pointer, clientY: 650 });
    expect(onSnap).toHaveBeenLastCalledWith("full");
  });

  it("does not swallow a later click after a drag that produced none, as touch drags do", async () => {
    const onSnap = vi.fn();
    render(<Harness initial="half" onSnap={onSnap} />);
    const sheet = screen.getByRole("region", { name: "Ride" });
    fireEvent.pointerDown(sheet, { ...pointer, clientY: 500 });
    vi.advanceTimersByTime(16);
    fireEvent.pointerMove(sheet, { ...pointer, clientY: 540 });
    vi.advanceTimersByTime(200);
    fireEvent.pointerUp(sheet, { ...pointer, clientY: 540 });
    await new Promise((r) => setTimeout(r, 0));
    // Enter on the grabber, or an assistive tech click, arrives with no pointerdown first.
    fireEvent.click(screen.getByRole("button", { name: "Expand ride details" }));
    expect(onSnap).toHaveBeenLastCalledWith("full");
  });

  it("expands to full when focus lands on content below the screen edge", () => {
    vi.spyOn(HTMLElement.prototype, "getBoundingClientRect").mockImplementation(function (this: HTMLElement) {
      const bottom = this.dataset.testid === "area" ? LAYOUT.container : this.textContent === "Cancel" ? LAYOUT.container + 100 : 120;
      return { top: bottom - 40, bottom, left: 0, right: 390, width: 390, height: 40, x: 0, y: bottom - 40, toJSON: () => ({}) };
    });
    const onSnap = vi.fn();
    render(<Harness initial="peek" onSnap={onSnap} />);
    screen.getByRole("button", { name: "Expand ride details" }).focus();
    expect(onSnap).not.toHaveBeenCalled();
    screen.getByRole("button", { name: "Cancel" }).focus();
    expect(onSnap).toHaveBeenLastCalledWith("full");
  });

  it("treats movement within the slop as a tap and a longer drag as no tap", () => {
    const onSnap = vi.fn();
    const onCancel = vi.fn();
    render(
      <div data-testid="area">
        <BottomSheet label="Ride" snap="half" onSnapChange={onSnap}>
          <button type="button" onClick={onCancel}>
            Cancel
          </button>
        </BottomSheet>
      </div>,
    );
    const button = screen.getByRole("button", { name: "Cancel" });
    fireEvent.pointerDown(button, { ...pointer, clientY: 500 });
    fireEvent.pointerMove(button, { ...pointer, clientY: 500 - (DRAG_SLOP - 1) });
    fireEvent.pointerUp(button, { ...pointer, clientY: 500 - (DRAG_SLOP - 1) });
    fireEvent.click(button);
    expect(onCancel).toHaveBeenCalledTimes(1);
    expect(onSnap).not.toHaveBeenCalled();

    fireEvent.pointerDown(button, { ...pointer, clientY: 500 });
    vi.advanceTimersByTime(16);
    fireEvent.pointerMove(button, { ...pointer, clientY: 540 });
    vi.advanceTimersByTime(200);
    fireEvent.pointerUp(button, { ...pointer, clientY: 540 });
    fireEvent.click(button);
    expect(onCancel).toHaveBeenCalledTimes(1);
  });
});
