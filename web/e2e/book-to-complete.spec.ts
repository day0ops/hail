import { expect, type Page } from "@playwright/test";
import {
  ensureRiderIdle,
  expectCarVisible,
  expectNoCSPViolations,
  expectPickupVisible,
  extendTimeout,
  LegSpeeds,
  legSeconds,
  login,
  MARGIN_S,
  MATCH_S,
  MAX_ROAD_METERS,
  MAX_TRIP_METERS,
  ridePanel,
  SCREENSHOTS,
  settled,
  test,
  watchPage,
} from "./helpers";

// Login, planning and quoting take seconds; matching, reading each leg's speed, the arrive dwell and payment are
// bounded below. Clearing a leftover trip and driving each leg extend the timeout once their pace is published.
test.setTimeout((60 + MATCH_S + 5 * MARGIN_S) * 1000);

const METERS_PER_MILE = 1609.344;

/** Parses the first displayed distance ("1.1 mi", "350 ft") in a line of copy into meters. */
function distanceMeters(text: string): number {
  const m = /([\d.]+) (mi|ft)/.exec(text);
  if (!m) throw new Error(`no distance in "${text}"`);
  return Number(m[1]) * (m[2] === "mi" ? METERS_PER_MILE : 0.3048);
}

test("books a ride and follows it to completion", async ({ page, rider, theme, isMobile }, info) => {
  const phone = isMobile;
  const seen = watchPage(page);
  const noCSPViolations = await expectNoCSPViolations(page);
  let shot = 0;

  /**
   * Per-stage checks, then a full-page screenshot once the layout has settled.
   * camera: false skips waiting for the camera, for stages shorter than its move.
   */
  const stage = async (name: string, label: string, opts: { car?: boolean; pickup?: boolean; camera?: boolean } = {}) => {
    const heading = ridePanel(page).getByText(label, { exact: true });
    await expect(heading).toBeVisible();
    await settled(page, { camera: opts.camera });
    if (opts.car) await expectCarVisible(page, phone);
    if (opts.pickup) await expectPickupVisible(page, phone);
    expect(seen.errors, "console errors").toEqual([]);
    expect(seen.foreign, "requests to other origins").toEqual([]);
    shot += 1;
    await page.screenshot({
      path: `${SCREENSHOTS}${info.project.name}/${String(shot).padStart(2, "0")}-${name}.png`,
      fullPage: true,
    });
    // Still showing after the shot, so the screenshot cannot belong to the next stage.
    expect(await heading.isVisible(), `${label} still showing after its screenshot`).toBe(true);
  };

  await ensureRiderIdle(rider);
  await page.addInitScript((t) => localStorage.setItem("hail.theme", t), theme);
  await login(page, rider);
  await expect(page.locator("html")).toHaveAttribute("data-theme", theme);

  await expect(ridePanel(page).getByRole("heading", { name: "Where to?" })).toBeVisible();
  await stage("plan", "Plan your ride");

  const destination = ridePanel(page).getByRole("combobox", { name: "Drop-off" });
  await destination.fill("Ferry Building");
  await ridePanel(page).getByRole("option").first().click();
  const summary = ridePanel(page).getByText(/ · about .* trip$/);
  await expect(summary).toBeVisible();
  expect(distanceMeters((await summary.textContent()) ?? "")).toBeLessThanOrEqual(MAX_TRIP_METERS);
  await stage("plan-route", "Plan your ride");

  await ridePanel(page).getByRole("button", { name: "See price" }).click();
  const confirm = ridePanel(page).getByRole("button", { name: "Confirm ride" });
  await expect(confirm).toBeEnabled();
  await stage("quote", "Your ride");

  // Ceilings from each leg's published pace; a passing run finishes each wait as soon as the stage shows.
  const legs = await LegSpeeds.watch(rider);
  try {
    await confirm.click();
    await expect(ridePanel(page).getByText("Driver arriving", { exact: true })).toBeVisible({ timeout: MATCH_S * 1000 });
    await stage("arriving", "Driver arriving", { car: true, pickup: true });

    const pickupS = legSeconds(MAX_ROAD_METERS, await legs.speed("pickup"), "pickup") + MARGIN_S;
    extendTimeout(pickupS);
    await expect(ridePanel(page).getByText("Driver arrived", { exact: true })).toBeVisible({ timeout: pickupS * 1000 });
    // The arrived dwell is 3 s, shorter than waiting out the camera's re-frame.
    await stage("arrived", "Driver arrived", { car: true, camera: false });

    await expect(ridePanel(page).getByText("On your way", { exact: true })).toBeVisible({ timeout: MARGIN_S * 1000 });
    await stage("in-trip", "On your way", { car: true });

    const tripS = legSeconds(MAX_TRIP_METERS, await legs.speed("trip"), "trip") + MARGIN_S;
    extendTimeout(tripS);
    await expect(ridePanel(page).getByText("Trip complete", { exact: true })).toBeVisible({ timeout: tripS * 1000 });
  } finally {
    legs.close();
  }
  await expect(ridePanel(page).getByRole("status").filter({ hasText: "Paid" })).toBeVisible({ timeout: MARGIN_S * 1000 });
  await stage("completed", "Trip complete");
  await expect(ridePanel(page).getByRole("button", { name: "Book again" })).toBeInViewport({ ratio: 1 });

  if (phone) await toggleSheetFromKeyboard(page);
  await noCSPViolations();
});

/** The grabber is a real button: Enter and Space each flip the sheet between expanded and collapsed. */
async function toggleSheetFromKeyboard(page: Page): Promise<void> {
  const grabber = page.locator(".sheet__grabber");
  const expanded = async () => (await grabber.getAttribute("aria-expanded")) === "true";
  const before = await expanded();
  await grabber.focus();
  await page.keyboard.press("Enter");
  await expect(grabber).toHaveAttribute("aria-expanded", String(!before));
  await page.keyboard.press(" ");
  await expect(grabber).toHaveAttribute("aria-expanded", String(before));
}
