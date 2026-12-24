import { expect, type Browser, type Locator, type Page } from "@playwright/test";
import type { PreflightReport } from "../src/console/api";
import {
  cancelOnPhone,
  counter,
  deleteGuest,
  drawnCars,
  drawnFeatures,
  expectFleet,
  expectNoCSPViolations,
  fetchJoinCode,
  LOCKDOWN,
  MARGIN_S,
  MATCH_S,
  openConsole,
  recordTexts,
  revertScenarios,
  ridePanel,
  scenarioCard,
  SCREENSHOTS,
  STEP_S,
  stepCard,
  storedGuest,
  storedRefreshToken,
  test,
  watchPage,
} from "./helpers";

test.setTimeout(4 * MARGIN_S * 1000);

/** The window behind the evidence's rates and splits (windowSpan in ops-api): a full one after a step holds nothing from before it. */
const EVIDENCE_WINDOW_S = 60;

const PHONE = { viewport: { width: 390, height: 844 }, deviceScaleFactor: 3, isMobile: true, hasTouch: true };

const SMALLEST = { width: 1280, height: 800 };

/** Takes a screenshot of the whole console into the project's directory. */
function shoot(page: Page, name: string): Promise<Buffer> {
  return page.screenshot({ path: `${SCREENSHOTS}${test.info().project.name}/console-${name}.png` });
}

/** The strip's event rows that contain text. */
function eventRows(page: Page, text: string | RegExp): Locator {
  return page.getByRole("list", { name: "Live events" }).getByRole("listitem").filter({ hasText: text });
}

async function boxOf(target: Locator) {
  const box = await target.boundingBox();
  if (!box) throw new Error("element has no box");
  return box;
}

/** Fails if the page is wider than the window or the rail has left its place on the right edge. */
async function expectLayoutHolds(page: Page, { width, height }: { width: number; height: number }): Promise<void> {
  const page_ = await page.evaluate(() => ({ width: document.documentElement.scrollWidth, height: document.documentElement.scrollHeight }));
  expect(page_, "page fits the window").toEqual({ width, height });
  const rail = await boxOf(page.getByRole("complementary", { name: "Scenarios" }));
  expect({ width: rail.width, right: rail.x + rail.width }, "rail on the right edge").toEqual({ width: 412, right: width });
}

test("the console loads with the whole fleet, live counters and a preflight result", async ({ page, rider, theme }) => {
  test.setTimeout((EVIDENCE_WINDOW_S + 4 * MARGIN_S) * 1000);
  const seen = watchPage(page);
  await openConsole(page, rider, theme);

  await expectFleet(page);
  await expect(counter(page, "Active trips")).toHaveText(/^[1-9]\d*$/);
  // A reset empties the window this rate is averaged over, so the first few events after one still round to 0.0.
  await expect(counter(page, "Events/s")).toHaveText(/^(0\.[1-9]|[1-9][\d.]*)$/, { timeout: EVIDENCE_WINDOW_S * 1000 });
  await expect(counter(page, "Guests")).toHaveText(/^\d+$/);
  // An active scenario fails the preflight.
  const preflight = LOCKDOWN ? "Preflight: 1 failing" : "Preflight ok";
  await expect(page.getByText(preflight, { exact: true })).toBeVisible({ timeout: MARGIN_S * 1000 });
  await expect(page.getByRole("article")).toHaveCount(8);
  await expect(eventRows(page, /Trip|Driver|Payment/).first()).toBeVisible({ timeout: MARGIN_S * 1000 });

  // detailTiles.ts replaces a MapLibre internal, which an upgrade could undo without any error. Service roads tell
  // at both project sizes: the usual tiles already hold the other minor roads at 1920 px, where the map opens at zoom 12.
  expect(await drawnFeatures(page, "road-drivable-service"), "minor roads at the opening zoom").toBeGreaterThan(0);

  expect(seen.errors, "console errors").toEqual([]);
  expect(seen.foreign, "requests to other origins").toEqual([]);
  await shoot(page, "01-overview");
});

/**
 * Joins with code as an audience member on a phone and runs ride with the
 * app's page and the name the console gives the guest. The guest is gone
 * afterwards, whatever happened.
 */
async function withGuest(browser: Browser, code: string, ride: (app: Page, name: string) => Promise<void>): Promise<void> {
  const phone = await browser.newContext(PHONE);
  let refreshToken: string | undefined;
  try {
    const app = await phone.newPage();
    await app.goto(`/join?${new URLSearchParams({ code })}`);
    await app.getByRole("button", { name: "Start riding" }).click();
    await app.waitForURL((url) => url.pathname === "/ride");
    refreshToken = await storedRefreshToken(app);
    const guest = await storedGuest(app);
    if (!guest) throw new Error("no guest stored after joining");
    await ride(app, `Guest ${guest.id.slice(0, 4).toUpperCase()}`);
  } finally {
    if (refreshToken) await deleteGuest(refreshToken);
    await phone.close();
  }
}

/** Books a ride in the guest's app, up to the confirmed request. */
async function book(app: Page): Promise<void> {
  const panel = ridePanel(app);
  await panel.getByRole("combobox", { name: "Drop-off" }).fill("Ferry Building");
  await panel.getByRole("option").first().click();
  await panel.getByRole("button", { name: "See price" }).click();
  await panel.getByRole("button", { name: "Confirm ride" }).click();
}

test("a guest's ride shows on the console, and leaving frees the slot", async ({ page, browser, rider, theme }) => {
  test.setTimeout((MATCH_S + 5 * MARGIN_S) * 1000);
  const seen = watchPage(page);
  const noCSPViolations = await expectNoCSPViolations(page);
  await openConsole(page, rider, theme);
  await expectFleet(page);
  const join = await fetchJoinCode();
  const guests = counter(page, "Guests");
  await expect(guests).toHaveText(String(join.guests));

  await page.getByRole("button", { name: "Join the ride" }).click();
  const overlay = page.getByRole("dialog", { name: "Join the ride" });
  await expect(overlay.getByRole("img", { name: `QR code for ${join.joinUrl}` })).toBeVisible();
  await expect(overlay.getByText(join.code, { exact: true })).toBeVisible();
  await overlay.getByRole("button", { name: "Close" }).click();
  await expect(overlay).toBeHidden();

  await withGuest(browser, join.code, async (app, name) => {
    await expect(guests).toHaveText(String(join.guests + 1), { timeout: MARGIN_S * 1000 });
    await book(app);
    const label = page.locator(".console__guest", { hasText: name });
    await expect(label).toHaveText(new RegExp(`^${name} · driver .+ away$`), { timeout: MATCH_S * 1000 });
    await expect(label).toBeInViewport({ ratio: 1 });
    await expect.poll(() => drawnCars(page, "guest"), { message: "the guest's car is pink" }).toBe(1);
    await expect(eventRows(page, /DriverAssigned.*guest/).first()).toBeVisible();
    await shoot(page, "02-guest");

    await cancelOnPhone(app);
    await expect(label).toBeHidden();
    await expect.poll(() => drawnCars(page, "guest"), { message: "no pink car is left" }).toBe(0);
    await app.getByRole("button", { name: "Account menu" }).click();
    await app.getByRole("menuitem", { name: "Leave" }).click();
    await expect(guests).toHaveText(String(join.guests), { timeout: MARGIN_S * 1000 });
  });
  expect(seen.errors, "console errors").toEqual([]);
  expect(seen.foreign, "requests to other origins").toEqual([]);
  await noCSPViolations();
});

test("a failing preflight opens its details over the map", async ({ page, rider, theme }) => {
  // The checks pass on a healthy cluster, so the answer is made up.
  const check = { name: "e2e-check", ok: false, detail: "Failed on purpose by the e2e suite" };
  await page.route("**/api/ops/preflight", (route) => {
    const report: PreflightReport = { ok: false, checks: [check], at: new Date().toISOString() };
    return route.fulfill({ json: report });
  });
  await openConsole(page, rider, theme);
  await expectFleet(page);
  await page.getByRole("button", { name: "Preflight: 1 failing" }).click();

  const popover = page.getByLabel("Failing preflight checks");
  await expect(popover.getByText(check.detail)).toBeVisible();
  const box = await boxOf(popover);
  const map = await boxOf(page.locator(".console__map"));
  expect(box.y + box.height, "popover reaches over the map").toBeGreaterThan(map.y + 20);
  const covered = await popover.evaluate((el) => {
    const { left, right, top, bottom } = el.getBoundingClientRect();
    const xs = [left + 16, (left + right) / 2, right - 16];
    const ys = [top + 16, (top + bottom) / 2, bottom - 16];
    return xs.flatMap((x) => ys.map((y) => [x, y] as const)).filter(([x, y]) => !el.contains(document.elementFromPoint(x, y)));
  });
  expect(covered, "points of the popover under something else").toEqual([]);
  await shoot(page, "06-preflight");
});

test.describe("at 1280 by 800", () => {
  test.use({ viewport: SMALLEST });

  test("the console fits, with the top bar on one line", async ({ page, rider, theme }) => {
    await openConsole(page, rider, theme);
    await expectFleet(page);
    await expect(page.getByText(/^Preflight/)).toBeVisible();
    await expectLayoutHolds(page, SMALLEST);

    const topBar = await page.locator(".console__nav").evaluate((nav) => {
      const wrapped: string[] = [];
      const walker = document.createTreeWalker(nav, NodeFilter.SHOW_TEXT);
      for (let node = walker.nextNode(); node; node = walker.nextNode()) {
        const range = document.createRange();
        range.selectNodeContents(node);
        if (range.getClientRects().length > 1) wrapped.push(node.textContent ?? "");
      }
      const { bottom, right } = nav.getBoundingClientRect();
      const boxes = [...nav.children].map((el) => el.getBoundingClientRect()).filter((b) => b.width > 0);
      return {
        wrapped,
        outside: boxes.filter((b) => b.bottom > bottom || b.right > right).length,
        overlapping: boxes.filter((b, i) => i > 0 && b.left < boxes[i - 1]!.right).length,
      };
    });
    expect(topBar, "top bar stays on one line").toEqual({ wrapped: [], outside: 0, overlapping: 0 });

    await shoot(page, "07-1280");
  });

  test("a long event is cut off and leaves the rail in place", async ({ page, rider, theme }) => {
    // Longer than any real event, so it cannot fit however wide the strip is.
    const step = { scenario: "zero-trust", step: 2, label: "Lock down ".repeat(40), at: new Date().toISOString() };
    await page.route("**/api/ops/feed", (route) =>
      route.fulfill({ contentType: "text/event-stream", body: `event: step\ndata: ${JSON.stringify(step)}\n\n` }),
    );
    await openConsole(page, rider, theme);

    const detail = eventRows(page, "STEP").first().locator(".events__detail");
    await expect(detail).toBeVisible();
    const cut = await detail.evaluate((el) => ({ overflows: el.scrollWidth > el.clientWidth, ellipsis: getComputedStyle(el).textOverflow }));
    expect(cut).toEqual({ overflows: true, ellipsis: "ellipsis" });
    await expectLayoutHolds(page, SMALLEST);
  });
});

test.describe("driving the demo", () => {
  test.skip(LOCKDOWN, "the lock-down run holds zero-trust at step 2");
  test.beforeEach(revertScenarios);
  test.afterEach(revertScenarios);

  test("the canary shifts quotes to v2 from the rail", async ({ page, rider, theme }) => {
    test.setTimeout((3 * STEP_S + 180 + 2 * MARGIN_S) * 1000);
    const seen = watchPage(page);
    await openConsole(page, rider, theme);
    const card = scenarioCard(page, "Pricing canary");
    const rival = scenarioCard(page, "Identity routing");
    await stepCard(page, "Pricing canary", "Start", "0% applied");
    await expect(card.getByText("Active", { exact: true })).toBeVisible();
    await expect(rival).toContainText("Blocked by Pricing canary");
    await expect(rival.getByRole("button", { name: "Start" })).toBeDisabled();

    await stepCard(page, "Pricing canary", "Next: 20%", "20% applied");
    const stepped = Date.now();
    await expect(async () => {
      // Only a full window after the step counts: on its way to a wrong share, the split would also pass through 20%.
      expect(Date.now() - stepped, "ms since the step").toBeGreaterThan(EVIDENCE_WINDOW_S * 1000);
      const [, v2] = /v2 (\d+)%/.exec((await card.locator(".split__legend").textContent()) ?? "") ?? [];
      expect(Number(v2), "v2's share of the quotes").toBeGreaterThanOrEqual(10);
      expect(Number(v2), "v2's share of the quotes").toBeLessThanOrEqual(30);
    }).toPass({ timeout: 180_000 });
    await expect(card.getByText("Applied · step 2", { exact: true })).toBeVisible();
    await shoot(page, "03-canary");

    await card.getByRole("button", { name: "Expand" }).click();
    const drawer = page.getByRole("dialog", { name: "Pricing canary · step 2 YAML" });
    await expect(drawer.getByRole("region")).toContainText(/name: pricing-v2\s+port: 80\s+weight: 20\b/);
    await shoot(page, "03-yaml");
    await drawer.getByRole("button", { name: "Close" }).click();
    await expect(drawer).toBeHidden();

    await stepCard(page, "Pricing canary", "Revert", "Reverted");
    await expect(page.getByText("0 active", { exact: true })).toBeVisible();
    await expect(rival.getByRole("button", { name: "Start" })).toBeEnabled();
    expect(seen.errors, "console errors").toEqual([]);
  });

  test("a guest without a driver yet is labelled as searching", async ({ page, browser, rider, theme }) => {
    test.setTimeout((2 * STEP_S + 2 * 90 + 4 * MARGIN_S) * 1000);
    await openConsole(page, rider, theme);
    await expectFleet(page);
    // A healthy match can take less time than the console needs to draw the search, so matching is made to fail.
    await stepCard(page, "Fault injection", "Start", "Inject 100% 503 applied");
    const card = scenarioCard(page, "Fault injection");
    // The card grows with its evidence and YAML once the step is in, past the end of a 900 px high rail.
    await expect(card).toBeInViewport({ ratio: 1 });
    // For some seconds after the step, open connections still match without the fault.
    await expect(card.locator(".stat", { hasText: "Still searching" }).locator("dd")).toHaveText(/^[1-9]/, { timeout: 90_000 });
    const { code } = await fetchJoinCode();
    await withGuest(browser, code, async (app, name) => {
      await book(app);
      const label = page.locator(".console__guest", { hasText: name });
      await expect(label).toHaveText(new RegExp(`^${name} · searching \\d+ s$`));
      await shoot(page, "02-searching");
      await stepCard(page, "Fault injection", "Revert", "Reverted");
      // Failed matches are retried with a growing delay, so the driver comes some time after the fault is gone.
      await expect(label).toHaveText(new RegExp(`^${name} · driver .+ away$`), { timeout: 90_000 });
    });
  });

  test.describe("at 1280 by 800", () => {
    test.use({ viewport: SMALLEST });

    test("the rail scrolls on its own", async ({ page, rider, theme }) => {
      test.setTimeout((STEP_S + 4 * MARGIN_S) * 1000);
      await openConsole(page, rider, theme);
      await stepCard(page, "Pricing canary", "Start", "0% applied");
      const last = page.getByRole("article").last();
      await expect(last).not.toBeInViewport();
      const map = await boxOf(page.locator(".console__map"));
      await page.getByRole("article").first().hover();
      await page.mouse.wheel(0, 2000);
      await expect(last).toBeInViewport({ ratio: 1 });
      expect(await boxOf(page.locator(".console__map")), "map stays put").toEqual(map);
      await expectLayoutHolds(page, SMALLEST);
    });
  });

  test("the lock-down blocks every attack and never covers the map", async ({ page, rider, theme }) => {
    test.setTimeout((4 * STEP_S + 4 * MARGIN_S) * 1000);
    await openConsole(page, rider, theme);
    await expectFleet(page);
    const overlays = await recordTexts(page, ".console__rebuilding");
    const card = scenarioCard(page, "Zero-trust lock-down");
    const chips = card.locator(".evidence__chip");

    await stepCard(page, "Zero-trust lock-down", "Start", "Attack (open) done");
    await expect(chips).toHaveText([/^Got through: 200$/, /^Got through: 200$/, /^Got through: .*events?$/]);

    await stepCard(page, "Zero-trust lock-down", "Next: Lock down", "Lock down applied", true);
    await expect(page.getByText("403s expected during lock-down")).toBeVisible({ timeout: MARGIN_S * 1000 });

    await stepCard(page, "Zero-trust lock-down", "Next: Attack again", "Attack again done");
    await expect(chips).toHaveText(["Blocked: 403 RBAC", "Blocked: 403 RBAC", "Blocked: L4 reset"]);
    await expect(eventRows(page, "PROBE BLOCKED").filter({ hasText: "rogue → history-service · 403 RBAC from waypoint" }).first()).toBeVisible();
    await expect(eventRows(page, "PROBE BLOCKED").filter({ hasText: "rogue → trip-service · 403 RBAC from waypoint" }).first()).toBeVisible();
    await expect(eventRows(page, "PROBE BLOCKED").filter({ hasText: "rogue → nats · L4 reset from ztunnel" }).first()).toBeVisible();
    await shoot(page, "04-zero-trust");

    // The mesh cuts the fleet stream some seconds after the revert; the overlay would show while it is away.
    const reconnected = page.waitForResponse((res) => res.url().endsWith("/api/query/ops/stream") && res.ok(), { timeout: MARGIN_S * 1000 });
    await stepCard(page, "Zero-trust lock-down", "Revert", "Reverted");
    await reconnected;
    await expectFleet(page);
    expect(await overlays(), "overlays over the map").toEqual([]);
  });

  test("a replay covers the map while it rebuilds, then the cars return", async ({ page, rider, theme }) => {
    test.setTimeout((2 * STEP_S + 6 * MARGIN_S) * 1000);
    await openConsole(page, rider, theme);
    await expectFleet(page);
    const card = scenarioCard(page, "Replay read model");
    const overlay = page.locator(".console__rebuilding");
    // Waited for before the step: it can be over by the time the step's notice shows.
    const covered = overlay.waitFor({ timeout: (STEP_S + MARGIN_S) * 1000 }).then(() => shoot(page, "08-replay"));
    await stepCard(page, "Replay read model", "Start", "Kill query service done");
    await covered;
    await expect(overlay).toBeHidden({ timeout: 2 * MARGIN_S * 1000 });
    await expectFleet(page);
    await expect(card.locator(".stat", { hasText: "Events replayed" }).locator("dd")).toHaveText(/^[1-9][\d,]*$/, { timeout: MARGIN_S * 1000 });
    await stepCard(page, "Replay read model", "Revert", "Reverted");
  });

  test("a reset and an end session ask first, and the reset clears the demo", async ({ page, rider, theme }) => {
    test.setTimeout((2 * STEP_S + 5 * MARGIN_S) * 1000);
    await openConsole(page, rider, theme);
    await expectFleet(page);
    const sent: string[] = [];
    page.on("request", (req) => {
      const { pathname } = new URL(req.url());
      if (req.method() === "POST" && pathname.startsWith("/api/")) sent.push(pathname);
    });
    await stepCard(page, "Pricing canary", "Start", "0% applied");
    const { code } = await fetchJoinCode();
    sent.length = 0;

    const nav = page.locator(".console__nav");
    for (const [button, title] of [
      ["End session", "End the session?"],
      ["Reset", "Reset the demo?"],
    ] as const) {
      await nav.getByRole("button", { name: button, exact: true }).click();
      const dialog = page.getByRole("dialog", { name: title });
      await expect(dialog).toBeVisible();
      if (button === "Reset") await shoot(page, "05-confirm");
      await dialog.getByRole("button", { name: "Cancel" }).click();
      await expect(dialog).toBeHidden();
    }
    expect((await fetchJoinCode()).code === code, "join code kept after both cancels").toBe(true);
    await expect(page.getByText("1 active", { exact: true })).toBeVisible();
    expect(sent, "requests sent by a cancelled dialog").toEqual([]);

    await nav.getByRole("button", { name: "Reset", exact: true }).click();
    const dialog = page.getByRole("dialog", { name: "Reset the demo?" });
    await dialog.getByRole("button", { name: "Reset", exact: true }).click();
    await expect(page.locator(".console__notice--ok")).toHaveText(/^Demo reset in \d+\.\d s$/, { timeout: 30_000 });
    await expect(dialog).toBeHidden();
    await expect(page.getByText("0 active", { exact: true })).toBeVisible();
    await shoot(page, "05-reset");
    expect(sent).toEqual(["/api/ops/reset"]);
    await expectFleet(page, 2 * MARGIN_S);
    await expect(page.getByText("Preflight ok", { exact: true })).toBeVisible({ timeout: 2 * MARGIN_S * 1000 });
  });
});
