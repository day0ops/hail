import { defineConfig } from "@playwright/test";
import { PUBLIC_URL, type RideOptions } from "./helpers";

const desktop = { viewport: { width: 1440, height: 900 } };
const phone = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true };

/**
 * Every spec against a deployed stack. Projects that share a demo rider are
 * chained with dependencies and run their specs one at a time, so with two
 * workers the desktop and phone chains run side by side but one rider never
 * has two runs at once.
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
    { name: "desktop-night", workers: 1, use: { ...desktop, rider: "demo-rider-1", theme: "night" } },
    { name: "desktop-soft", workers: 1, use: { ...desktop, rider: "demo-rider-1", theme: "soft" }, dependencies: ["desktop-night"] },
    { name: "phone-night", workers: 1, use: { ...phone, rider: "demo-rider-2", theme: "night" } },
    { name: "phone-soft", workers: 1, use: { ...phone, rider: "demo-rider-2", theme: "soft" }, dependencies: ["phone-night"] },
  ],
});
