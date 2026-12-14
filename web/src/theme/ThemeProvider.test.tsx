import { render, screen } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ThemeProvider, useTheme } from "./ThemeProvider";

function mockPrefersDark(dark: boolean) {
  vi.stubGlobal(
    "matchMedia",
    vi.fn().mockImplementation((query: string) => ({
      matches: dark && query === "(prefers-color-scheme: dark)",
      media: query,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    })),
  );
}

beforeEach(() => {
  document.head.insertAdjacentHTML("beforeend", '<meta name="theme-color" content="">');
});

function Probe() {
  const { theme, setTheme } = useTheme();
  return (
    <button onClick={() => setTheme(theme === "night" ? "soft" : "night")}>{theme}</button>
  );
}

afterEach(() => {
  document.querySelector('meta[name="theme-color"]')?.remove();
  vi.unstubAllGlobals();
});

describe("ThemeProvider", () => {
  it("starts on night when the OS prefers dark", () => {
    mockPrefersDark(true);
    render(<ThemeProvider><Probe /></ThemeProvider>);
    expect(screen.getByRole("button")).toHaveTextContent("night");
    expect(document.documentElement.dataset.theme).toBe("night");
    expect(document.querySelector('meta[name="theme-color"]')).toHaveAttribute("content", "#0b0f14");
  });

  it("starts on soft when the OS prefers light", () => {
    mockPrefersDark(false);
    render(<ThemeProvider><Probe /></ThemeProvider>);
    expect(screen.getByRole("button")).toHaveTextContent("soft");
    expect(document.documentElement.dataset.theme).toBe("soft");
  });

  it("persists the toggle and prefers it over the OS on the next load", async () => {
    mockPrefersDark(true);
    const { unmount } = render(<ThemeProvider><Probe /></ThemeProvider>);
    await userEvent.click(screen.getByRole("button"));
    expect(document.documentElement.dataset.theme).toBe("soft");
    expect(localStorage.getItem("hail.theme")).toBe("soft");
    expect(document.querySelector('meta[name="theme-color"]')).toHaveAttribute("content", "#f6f3ee");
    unmount();

    render(<ThemeProvider><Probe /></ThemeProvider>);
    expect(screen.getByRole("button")).toHaveTextContent("soft");
  });
});
