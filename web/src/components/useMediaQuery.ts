import { useCallback, useSyncExternalStore } from "react";

/** Phone layout (bottom sheet instead of the floating panel); matches the breakpoint in styles.css. */
export const PHONE_QUERY = "(max-width: 767px)";

/** Whether the media query matches, kept in sync as the viewport changes. */
export function useMediaQuery(query: string): boolean {
  const subscribe = useCallback(
    (onChange: () => void) => {
      const mql = window.matchMedia(query);
      mql.addEventListener("change", onChange);
      return () => mql.removeEventListener("change", onChange);
    },
    [query],
  );
  return useSyncExternalStore(subscribe, () => window.matchMedia(query).matches);
}
