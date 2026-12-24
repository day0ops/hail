import { createContext, useCallback, useContext, useMemo, useState, type ReactNode } from "react";

/** The two app themes: Night (dark glass) and Soft (warm light). */
export type Theme = "night" | "soft";

const STORAGE_KEY = "hail.theme";

interface ThemeContextValue {
  theme: Theme;
  setTheme: (theme: Theme) => void;
}

const ThemeContext = createContext<ThemeContextValue | null>(null);

function isTheme(value: unknown): value is Theme {
  return value === "night" || value === "soft";
}

function initialTheme(): Theme {
  try {
    const stored = localStorage.getItem(STORAGE_KEY);
    if (isTheme(stored)) return stored;
  } catch {
    // Storage can be blocked; fall back to the OS preference.
  }
  return window.matchMedia("(prefers-color-scheme: dark)").matches ? "night" : "soft";
}

/** Matches --accent in tokens.css, for map layers and markers that need a literal colour. */
export const ACCENT: Record<Theme, string> = { night: "#c6ff3d", soft: "#5b4cf0" };

/** Matches --guest in tokens.css: guest riders look the same in both themes. */
export const GUEST = "#ff4fa3";

/** Matches --car-idle in tokens.css. */
export const CAR_IDLE = "#8b95a3";

// Matches --bg in tokens.css so the browser chrome follows the theme.
const CHROME_COLOR: Record<Theme, string> = { night: "#0b0f14", soft: "#f6f3ee" };

function apply(theme: Theme) {
  document.documentElement.dataset.theme = theme;
  document.querySelector('meta[name="theme-color"]')?.setAttribute("content", CHROME_COLOR[theme]);
}

/** Applies the theme to <html data-theme>: stored choice first, then the OS preference. */
export function ThemeProvider({ children }: { children: ReactNode }) {
  const [theme, setThemeState] = useState<Theme>(() => {
    const t = initialTheme();
    apply(t);
    return t;
  });

  const setTheme = useCallback((next: Theme) => {
    setThemeState(next);
    apply(next);
    try {
      localStorage.setItem(STORAGE_KEY, next);
    } catch {
      // Not persisted; the choice still applies for this session.
    }
  }, []);

  const value = useMemo(() => ({ theme, setTheme }), [theme, setTheme]);
  return <ThemeContext.Provider value={value}>{children}</ThemeContext.Provider>;
}

/** The current theme and its setter from ThemeProvider; throws outside it. */
export function useTheme(): ThemeContextValue {
  const ctx = useContext(ThemeContext);
  if (!ctx) throw new Error("useTheme must be used inside ThemeProvider");
  return ctx;
}
