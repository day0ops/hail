import { defineConfig } from "@playwright/test";
import { PUBLIC_URL, type RideOptions } from "./helpers";

const desktop = { viewport: { width: 1440, height: 900 } };
const phone = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true };

const CONSOLE = "console.spec.ts";
const riders = { workers: 1, testIgnore: CONSOLE };
const presenter = { workers: 1, testMatch: CONSOLE };

/**
 * Every spec against a deployed stack. Projects that share a demo rider are
 * chained with dependencies and run their specs one at a time, so with two
 * workers the desktop and phone chains run side by side but one rider never
 * has two runs at once. The console specs step scenarios and reset the demo,
 * which would break any spec beside them, so their chain starts once both
 * rider chains are done.
 */
export default defineConfig<RideOptions>({
  testDir: ".",
  outputDir: "test-results",
  workers: 2,
  retries: 0,
  forbidOnly: true,
  reporter: [["list"]],
  use: {
    baseURL: PUBLIC_URL,
    browserName: "chromium",
    trace: "retain-on-failure",
    reducedMotion: "no-preference",
  },
  projects: [
    { name: "desktop-night", ...riders, use: { ...desktop, rider: "demo-rider-1", theme: "night" } },
    { name: "desktop-soft", ...riders, use: { ...desktop, rider: "demo-rider-1", theme: "soft" }, dependencies: ["desktop-night"] },
    { name: "phone-night", ...riders, use: { ...phone, rider: "demo-rider-2", theme: "night" } },
    { name: "phone-soft", ...riders, use: { ...phone, rider: "demo-rider-2", theme: "soft" }, dependencies: ["phone-night"] },
    {
      name: "console-night",
      ...presenter,
      use: { viewport: { width: 1920, height: 1080 }, rider: "ops", theme: "night" },
      dependencies: ["desktop-soft", "phone-soft"],
    },
    { name: "console-soft", ...presenter, use: { ...desktop, rider: "ops", theme: "soft" }, dependencies: ["console-night"] },
  ],
});
