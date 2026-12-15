import { useCallback, useEffect, useLayoutEffect, useRef, useState, type FocusEvent, type PointerEvent as ReactPointerEvent, type ReactNode } from "react";

/** Resting positions, smallest first. */
export type Snap = "peek" | "half" | "full";

const SNAPS: readonly Snap[] = ["peek", "half", "full"];

/** Map strip kept above the full sheet so the attribution and some context stay visible. */
export const SHEET_TOP_GAP = 56;

/** Half never covers more than this share of the map area. */
const HALF_RATIO = 0.5;

/** Movement before a press becomes a drag, so taps on the grabber and buttons still click. */
export const DRAG_SLOP = 6;

/** Share of the finger's travel applied past the first or last snap. */
const RUBBER_BAND = 0.25;

/** Velocity samples older than this are ignored, so a pause before release reads as a stop. */
const VELOCITY_WINDOW_MS = 80;

/** UIScrollView's normal deceleration rate per millisecond, used to project a fling. */
const DECELERATION = 0.998;

/** Measured sizes, all in CSS pixels. */
export interface SheetMetrics {
  /** Height of the area the sheet sits in. */
  container: number;
  /** Natural height of the sheet with all of its content. */
  content: number;
  /** Visible height that shows exactly the peek summary, or null when the content has none. */
  peek: number | null;
}

/** Visible height of the sheet at each snap. Snaps collapse onto each other when the content is short. */
export function snapHeights({ container, content, peek }: SheetMetrics): Record<Snap, number> {
  const full = Math.max(0, Math.min(content, container - SHEET_TOP_GAP));
  const half = Math.min(full, Math.round(container * HALF_RATIO));
  return { peek: peek === null ? half : Math.min(half, peek), half, full };
}

/**
 * Where a released sheet comes to rest: the snap nearest to where a fling at
 * this velocity would coast to. Velocity is in px/ms, positive while the sheet grows.
 */
export function settle(heights: Record<Snap, number>, visible: number, velocity: number): Snap {
  const projected = visible + (velocity * DECELERATION) / (1 - DECELERATION);
  let best: Snap = "peek";
  for (const s of SNAPS) {
    if (Math.abs(heights[s] - projected) < Math.abs(heights[best] - projected)) best = s;
  }
  return best;
}

/** Marks the end of a panel's peek summary; the peek snap shows everything above it. */
export function PeekEnd() {
  return <span data-sheet-peek="" aria-hidden="true" />;
}

interface BottomSheetProps {
  /** Accessible name of the sheet region. */
  label: string;
  snap: Snap;
  onSnapChange: (snap: Snap) => void;
  /** Visible height once the sheet settles, for camera padding and overlays. */
  onHeightChange?: (visible: number) => void;
  children: ReactNode;
}

interface Drag {
  pointerId: number;
  startY: number;
  /** Visible height when the press began. */
  startVisible: number;
  active: boolean;
  samples: { t: number; y: number }[];
}

/** Text inputs keep their own touch handling; everything else in the sheet can start a drag. */
const NO_DRAG = "input, textarea, select, [role='listbox']";

/**
 * Layout offset of el from the top of ancestor. offsetTop ignores transforms,
 * so a panel's entrance animation cannot skew the peek.
 */
function offsetWithin(el: HTMLElement, ancestor: HTMLElement): number {
  let y = 0;
  for (let n: Element | null = el; n && n !== ancestor; n = (n as HTMLElement).offsetParent) {
    y += (n as HTMLElement).offsetTop;
  }
  return y;
}

function translateOf(el: HTMLElement): number | null {
  const t = getComputedStyle(el).transform;
  const m = /^matrix(3d)?\((.+)\)$/.exec(t);
  if (m) {
    const v = m[2]!.split(",").map(Number);
    const y = m[1] ? v[13] : v[5];
    return y === undefined || Number.isNaN(y) ? null : y;
  }
  const ty = /translateY\((-?[\d.]+)px\)/.exec(t || el.style.transform);
  return ty ? Number(ty[1]) : null;
}

/**
 * Phone bottom sheet with peek, half and full snaps. It tracks the finger 1:1,
 * settles on the snap a release velocity projects to, and can be caught
 * mid-settle. Content scrolls only at the full snap. The grabber is a button:
 * Enter or Space expands to full, or collapses to peek once expanded. Focus
 * landing on content below the screen edge expands it to full.
 */
export function BottomSheet({ label, snap, onSnapChange, onHeightChange, children }: BottomSheetProps) {
  const sheetRef = useRef<HTMLElement>(null);
  const innerRef = useRef<HTMLDivElement>(null);
  const grabberRef = useRef<HTMLButtonElement>(null);
  const drag = useRef<Drag | null>(null);
  const suppressClick = useRef(false);
  const [metrics, setMetrics] = useState<SheetMetrics>({ container: 0, content: 0, peek: null });
  const heights = snapHeights(metrics);
  const visible = heights[snap];
  const full = heights.full;
  const overflows = metrics.content > full;

  const measure = useCallback(() => {
    const sheet = sheetRef.current;
    const inner = innerRef.current;
    const parent = sheet?.parentElement;
    if (!sheet || !inner || !parent) return;
    const grabber = grabberRef.current?.offsetHeight ?? 0;
    // The sheet's own bottom padding is the safe-area inset, kept clear at every snap.
    const safe = parseFloat(getComputedStyle(sheet).paddingBottom) || 0;
    const marker = inner.querySelector<HTMLElement>("[data-sheet-peek]");
    // Peek ends where the next block starts, so its top margin is the gap and none of it shows.
    const after = marker?.nextElementSibling as HTMLElement | null | undefined;
    const peekEnd = !marker
      ? null
      : after
        ? offsetWithin(after, inner)
        : offsetWithin(marker, inner) + (parseFloat(getComputedStyle(inner).paddingBottom) || 0);
    const next: SheetMetrics = {
      container: parent.clientHeight,
      content: grabber + inner.offsetHeight + safe,
      peek: peekEnd === null ? null : grabber + peekEnd + safe,
    };
    setMetrics((cur) => (cur.container === next.container && cur.content === next.content && cur.peek === next.peek ? cur : next));
  }, []);

  useLayoutEffect(() => {
    const sheet = sheetRef.current;
    const inner = innerRef.current;
    const parent = sheet?.parentElement;
    if (!inner || !parent) return;
    const ro = new ResizeObserver(measure);
    ro.observe(inner);
    ro.observe(parent);
    // Panels swap their content without resizing the wrapper, which can move the peek marker.
    const mo = new MutationObserver(measure);
    mo.observe(inner, { childList: true, subtree: true });
    measure();
    return () => {
      ro.disconnect();
      mo.disconnect();
    };
  }, [measure]);

  // The transform is written imperatively so a re-render never fights an active drag.
  useLayoutEffect(() => {
    const sheet = sheetRef.current;
    if (!sheet || drag.current?.active) return;
    sheet.style.transform = `translateY(${full - visible}px)`;
  }, [full, visible]);

  useEffect(() => {
    onHeightChange?.(visible);
  }, [visible, onHeightChange]);

  const scrolls = snap === "full" && overflows;
  // Short content makes half and full the same height; it already counts as expanded then.
  const expanded = visible >= full && heights.peek < full;
  useEffect(() => {
    if (!scrolls) innerRef.current?.parentElement?.scrollTo?.(0, 0);
  }, [scrolls]);

  const setTranslate = (sheet: HTMLElement, shown: number) => {
    sheet.style.transform = `translateY(${full - shown}px)`;
  };

  const onPointerDown = (e: ReactPointerEvent<HTMLElement>) => {
    suppressClick.current = false;
    if (!e.isPrimary || e.button !== 0) return;
    const target = e.target as Element;
    if (target.closest(NO_DRAG)) return;
    // At full the content scrolls natively; only the grabber drags.
    if (scrolls && !target.closest(".sheet__grabber")) return;
    const sheet = e.currentTarget;
    drag.current = {
      pointerId: e.pointerId,
      startY: e.clientY,
      startVisible: full - (translateOf(sheet) ?? full - visible),
      active: false,
      samples: [{ t: performance.now(), y: e.clientY }],
    };
  };

  const onPointerMove = (e: ReactPointerEvent<HTMLElement>) => {
    const d = drag.current;
    if (!d || e.pointerId !== d.pointerId) return;
    const sheet = e.currentTarget;
    const dy = e.clientY - d.startY;
    if (!d.active) {
      if (Math.abs(dy) < DRAG_SLOP) return;
      d.active = true;
      sheet.dataset.dragging = "";
      sheet.setPointerCapture?.(e.pointerId);
    }
    const now = performance.now();
    d.samples.push({ t: now, y: e.clientY });
    while (d.samples.length > 2 && now - d.samples[0]!.t > VELOCITY_WINDOW_MS) d.samples.shift();
    let shown = d.startVisible - dy;
    const lo = heights.peek;
    if (shown > full) shown = full + (shown - full) * RUBBER_BAND;
    else if (shown < lo) shown = lo - (lo - shown) * RUBBER_BAND;
    setTranslate(sheet, shown);
  };

  const finish = (e: ReactPointerEvent<HTMLElement>, cancelled: boolean) => {
    const d = drag.current;
    if (!d || e.pointerId !== d.pointerId) return;
    drag.current = null;
    if (!d.active) return;
    const sheet = e.currentTarget;
    delete sheet.dataset.dragging;
    sheet.releasePointerCapture?.(e.pointerId);
    // Swallow only the click this pointerup produces; a touch drag produces none.
    suppressClick.current = true;
    setTimeout(() => {
      suppressClick.current = false;
    });
    const now = performance.now();
    const recent = d.samples.filter((s) => now - s.t <= VELOCITY_WINDOW_MS);
    const first = recent[0];
    const last = recent[recent.length - 1];
    const dt = first && last ? last.t - first.t : 0;
    const velocity = cancelled || !first || !last || dt <= 0 ? 0 : (first.y - last.y) / dt;
    const shown = Math.min(full, Math.max(heights.peek, d.startVisible - (e.clientY - d.startY)));
    const next = settle(heights, shown, velocity);
    if (next === snap) setTranslate(sheet, heights[snap]);
    else onSnapChange(next);
  };

  // Keyboard and switch users must never land on a control hidden below the screen edge.
  const revealFocus = (e: FocusEvent<HTMLElement>) => {
    const parent = sheetRef.current?.parentElement;
    if (snap === "full" || !parent) return;
    if (e.target.getBoundingClientRect().bottom > parent.getBoundingClientRect().bottom) onSnapChange("full");
  };

  const toggle = () => {
    onSnapChange(expanded ? "peek" : "full");
  };

  return (
    <section
      ref={sheetRef}
      className="sheet"
      aria-label={label}
      data-snap={snap}
      data-scroll={scrolls ? "" : undefined}
      style={{ height: full || undefined }}
      onPointerDown={onPointerDown}
      onPointerMove={onPointerMove}
      onPointerUp={(e) => finish(e, false)}
      onPointerCancel={(e) => finish(e, true)}
      onFocus={revealFocus}
      onClickCapture={(e) => {
        // A drag that ends over a button must not also press it.
        if (suppressClick.current) {
          suppressClick.current = false;
          e.preventDefault();
          e.stopPropagation();
        }
      }}
    >
      <button
        ref={grabberRef}
        type="button"
        className="sheet__grabber"
        aria-label={expanded ? "Collapse ride details" : "Expand ride details"}
        aria-expanded={expanded}
        onClick={toggle}
      >
        <span className="sheet__handle" aria-hidden="true" />
      </button>
      <div className="sheet__content">
        <div ref={innerRef} className="sheet__inner">
          {children}
        </div>
      </div>
    </section>
  );
}
