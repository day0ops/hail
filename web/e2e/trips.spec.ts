import { expect } from "@playwright/test";
import { HISTORY_PAGE_SIZE } from "../src/api/history";
import {
  ensureCompletedRide,
  ensureSecondHistoryPage,
  historyFirstPage,
  login,
  MARGIN_S,
  SCREENSHOTS,
  settled,
  test,
  watchPage,
} from "./helpers";

// Topping up history takes seconds; waiting out a leftover ride or driving a ride to completion extends the timeout.
test.setTimeout(2 * MARGIN_S * 1000);

test("lists past rides, loads more on scroll and shows a ride in full", async ({ page, rider, theme }, info) => {
  const seen = watchPage(page);
  const shot = (name: string) => page.screenshot({ path: `${SCREENSHOTS}${info.project.name}/trips-${name}.png`, fullPage: true });

  await ensureSecondHistoryPage(rider, HISTORY_PAGE_SIZE);
  // After the top-up, so the new ride leads the first page.
  await ensureCompletedRide(rider, HISTORY_PAGE_SIZE);
  const first = await historyFirstPage(rider, HISTORY_PAGE_SIZE);
  const ride = first.rides.find((r) => r.status === "completed" && r.paymentStatus === "paid" && r.driver);
  if (!ride?.driver) throw new Error(`no completed, paid ride on ${rider}'s first history page`);
  const driver = ride.driver;

  await page.addInitScript((t) => localStorage.setItem("hail.theme", t), theme);
  await login(page, rider, "/trips");

  const rows = page.getByRole("list", { name: "Past rides" }).getByRole("listitem");
  // The list follows the API's newest-first first page, seeded rides included.
  for (const [i, r] of first.rides.entries()) {
    await expect(rows.nth(i)).toContainText(r.dropoff.label);
  }
  await settled(page, { camera: false });
  expect(seen.errors, "console errors").toEqual([]);
  await shot("01-list");

  // Asserted on rows, not the cursor request: prefetch can load page 2 before the scroll.
  const scroller = page.locator(".trips");
  await scroller.evaluate((el) => el.scrollTo(0, el.scrollHeight));
  await expect.poll(() => rows.count()).toBeGreaterThan(HISTORY_PAGE_SIZE);
  await scroller.evaluate((el) => el.scrollTo(0, el.scrollHeight));
  await settled(page, { camera: false });
  await shot("02-more");

  const routed = page.waitForResponse((res) => res.url().includes("/api/route/") && res.ok());
  await page.locator(`a[href="/trips/${ride.tripId}"]`).click();
  await page.waitForURL((url) => url.pathname === `/trips/${ride.tripId}`);
  await routed;

  const panel = page.getByRole("region", { name: "Trip" });
  await expect(panel.getByRole("heading", { level: 1, name: ride.dropoff.label })).toBeVisible();
  await expect(panel.locator(".chip")).toHaveText("Completed");
  await expect(panel.locator(".trip__when")).toHaveText(/^\w{3}, \w{3} \d{1,2} · \d{1,2}:\d{2}\s?[AP]M$/);
  await expect(panel.getByText(/^(<1|\d+) (min|h \d{2} min) · [\d.]+ (mi|ft)$/)).toBeVisible();
  const stops = panel.getByRole("list", { name: "Route" });
  await expect(stops).toContainText(ride.pickup.label);
  await expect(stops).toContainText(ride.dropoff.label);
  await expect(stops).toContainText(/Picked up \d{1,2}:\d{2}/);
  await expect(stops).toContainText(/Dropped off \d{1,2}:\d{2}/);
  await expect(panel.locator(".driver__first")).toHaveText(driver.name.split(" ")[0]!);
  await expect(panel.locator(".driver__car")).toHaveText(`${driver.color} ${driver.car}`);
  await expect(panel.getByLabel(`Plate ${driver.plate}`)).toBeVisible();
  const fare = new Intl.NumberFormat("en-US", { style: "currency", currency: ride.currency }).format(ride.fareCents / 100);
  const receipt = panel.locator(".receipt");
  await expect(receipt.locator(".receipt__row", { hasText: "Fare" })).toContainText(fare);
  await expect(receipt.locator(".receipt__row", { hasText: "Pricing" })).toContainText(ride.pricingVersion);
  await expect(receipt.locator(".receipt__row", { hasText: "Payment" })).toContainText("Paid");
  await expect(page.locator(".pin--pickup .pin__mark")).toBeVisible();
  await expect(page.locator(".pin--dropoff .pin__mark")).toBeVisible();

  await settled(page);
  expect(seen.errors, "console errors").toEqual([]);
  expect(seen.foreign, "requests to other origins").toEqual([]);
  await shot("03-detail");
});
