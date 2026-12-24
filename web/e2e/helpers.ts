import { randomUUID } from "node:crypto";
import { fileURLToPath } from "node:url";
import { test as base, expect, type Locator, type Page } from "@playwright/test";
import type { FeatureCollection, Point } from "geojson";
import type { GeoJSONSource } from "maplibre-gl";
import type { ScenarioView } from "../src/console/api";
import type { CarProps } from "../src/console/map/fleetMotion";
import type {} from "../src/console/map/mapHandle";
import type { DriverPosition, PositionEvent, RiderView } from "../src/ride/types";

/** Per-project options: which fixture user logs in and which app theme is shown. */
export interface RideOptions {
  rider: string;
  theme: "night" | "soft";
}

/** The suite's test, with the per-project rider and theme options. */
export const test = base.extend<RideOptions>({
  rider: ["demo-rider-1", { option: true }],
  theme: ["night", { option: true }],
});

/** Screenshot root; each project writes to its own subdirectory. */
export const SCREENSHOTS = fileURLToPath(new URL("screenshots/", import.meta.url));

/** Where the suite points; `make e2e-ui` passes PUBLIC_URL through. */
export const PUBLIC_URL = (process.env.PUBLIC_URL || "http://localhost:8080").replace(/\/$/, "");

/** Test budgets, not app behaviour: the leg targets and speed cap of pkg/sim/pacing.go, which the simulator paces legs by. */
const PACING = { pickupTargetS: 20, tripTargetS: 60, maxSpeedMps: 25 };

/**
 * Longest a leg of at most meters takes at speedMps, the paced speed every
 * moving position of the leg publishes. A leg paced below the cap meets its
 * target (or beats it at the minimum speed); only a leg at the cap takes longer.
 */
export function legSeconds(meters: number, speedMps: number, leg: "pickup" | "trip"): number {
  if (speedMps < PACING.maxSpeedMps) return leg === "pickup" ? PACING.pickupTargetS : PACING.tripTargetS;
  return Math.ceil(meters / speedMps);
}

/** Extends the running test's timeout by seconds, for a wait sized at runtime. */
export function extendTimeout(seconds: number): void {
  const info = test.info();
  info.setTimeout(info.timeout + seconds * 1000);
}

/**
 * Longest road route between two points in the service area: OSRM gives about
 * 21.5 km from Fort Funston to Pier 39, the farthest corners of the city. A
 * pickup can never be longer, wherever the matched driver is.
 */
export const MAX_ROAD_METERS = 24000;

/** Longest booked trip the suite allows for; the spec asserts the route is shorter. */
export const MAX_TRIP_METERS = 3000;

/** Slack per wait for matching, event delivery and the browser. */
export const MARGIN_S = 30;

/** Longest wait from booking to a matched driver. */
export const MATCH_S = 30;

/** The fixture users' password; `make e2e-ui` reads it from the Secret keycloak-credentials. */
export function fixturePassword(): string {
  const pw = process.env.HAIL_FIXTURE_PASSWORD;
  if (!pw) throw new Error("HAIL_FIXTURE_PASSWORD is not set; run the suite with `make e2e-ui`, which reads it from the cluster");
  return pw;
}

/** A direct-grant token from the e2e client, for API housekeeping only; the UI logs in through Keycloak. */
async function apiToken(username: string): Promise<string> {
  const res = await fetch(`${PUBLIC_URL}/auth/realms/hail/protocol/openid-connect/token`, {
    method: "POST",
    body: new URLSearchParams({ grant_type: "password", client_id: "hail-e2e", username, password: fixturePassword() }),
  });
  if (!res.ok) throw new Error(`token for ${username}: HTTP ${res.status}`);
  return ((await res.json()) as { access_token: string }).access_token;
}

interface StreamEvent {
  event: string;
  data: unknown;
}

/** The rider stream's events, from its snapshot on, until signal aborts. */
async function* riderEvents(token: string, signal: AbortSignal): AsyncGenerator<StreamEvent> {
  const res = await fetch(`${PUBLIC_URL}/api/query/me/stream`, { headers: { Authorization: `Bearer ${token}` }, signal });
  if (!res.ok || !res.body) throw new Error(`rider stream: HTTP ${res.status}`);
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) throw new Error("rider stream closed");
    buf += decoder.decode(value, { stream: true });
    for (let end = buf.search(/\r?\n\r?\n/); end >= 0; end = buf.search(/\r?\n\r?\n/)) {
      const block = buf.slice(0, end);
      buf = buf.slice(end).replace(/^\r?\n\r?\n/, "");
      const event = /^event: (.*)$/m.exec(block)?.[1];
      const data = /^data: (.*)$/m.exec(block)?.[1];
      if (event && data !== undefined) yield { event, data: JSON.parse(data) };
    }
  }
}

/** The rider's current trip and driver from the rider stream's snapshot. */
async function riderView(token: string): Promise<RiderView> {
  const ctrl = new AbortController();
  try {
    for await (const e of riderEvents(token, ctrl.signal)) {
      if (e.event === "snapshot") return e.data as RiderView;
    }
    throw new Error("rider stream ended before its snapshot");
  } finally {
    ctrl.abort();
  }
}

/**
 * The paced speed of each leg of the rider's next ride, read from the rider
 * stream as the driver publishes it. Create it before booking so no leg's
 * first moving position is missed, and close it when the ride is over.
 */
export class LegSpeeds {
  private readonly speeds: { pickup?: number; trip?: number } = {};
  private readonly ctrl = new AbortController();
  private error?: unknown;

  private constructor(token: string) {
    void this.read(token);
  }

  /** Starts watching username's rider stream. */
  static async watch(username: string): Promise<LegSpeeds> {
    return new LegSpeeds(await apiToken(username));
  }

  private async read(token: string): Promise<void> {
    try {
      for await (const e of riderEvents(token, this.ctrl.signal)) {
        const p = e.event === "snapshot" ? (e.data as RiderView).driver : e.event === "position" ? (e.data as PositionEvent).position : undefined;
        if (p) this.record(p);
      }
    } catch (err) {
      if (!this.ctrl.signal.aborted) this.error = err;
    }
  }

  private record(p: DriverPosition): void {
    if (p.speed <= 0) return;
    if (p.status === "enroute") this.speeds.pickup ??= p.speed;
    if (p.status === "ontrip") this.speeds.trip ??= p.speed;
  }

  /** Waits for leg's paced speed in m/s, which its first moving position carries. */
  async speed(leg: "pickup" | "trip"): Promise<number> {
    await expect
      .poll(
        () => {
          if (this.error) throw this.error;
          return this.speeds[leg] ?? 0;
        },
        { message: `${leg} leg speed on the rider stream`, timeout: MARGIN_S * 1000 },
      )
      .toBeGreaterThan(0);
    return this.speeds[leg]!;
  }

  /** Stops watching. */
  close(): void {
    this.ctrl.abort();
  }
}

const TERMINAL = new Set(["Completed", "Cancelled", "NoDriverFound"]);
const CANCELLABLE = new Set(["Requested", "DriverAssigned", "DriverArrived"]);

/** Cancels a trip, unless it has moved on (started or ended) since it was read, which answers 409. */
async function cancelTrip(token: string, tripId: string): Promise<void> {
  const res = await fetch(`${PUBLIC_URL}/api/trips/rides/${encodeURIComponent(tripId)}/cancel`, {
    method: "POST",
    headers: { Authorization: `Bearer ${token}` },
  });
  if (!res.ok && res.status !== 409) throw new Error(`cancel trip ${tripId}: HTTP ${res.status}`);
}

/**
 * Leaves the rider with no active trip, so a run that failed mid-ride cannot
 * wedge the next one: a trip that can still be cancelled is cancelled, and one
 * already in progress is waited out at its published pace, extending the
 * test's timeout to match.
 */
export async function ensureRiderIdle(username: string): Promise<void> {
  const token = await apiToken(username);
  let deadline: number | undefined;
  let paced = false;
  for (;;) {
    const { trip, driver } = await riderView(token);
    if (!trip || TERMINAL.has(trip.state)) return;
    if (CANCELLABLE.has(trip.state)) {
      await cancelTrip(token, trip.id);
    } else {
      const speed = driver?.status === "ontrip" ? driver.speed : 0;
      if (deadline === undefined || (!paced && speed > 0)) {
        // Until it publishes the leg's speed, the driver is about to start the leg or has just finished it.
        const waitS = (speed > 0 ? legSeconds(MAX_TRIP_METERS, speed, "trip") : 0) + MARGIN_S;
        extendTimeout(waitS);
        deadline = Date.now() + waitS * 1000;
        paced = speed > 0;
      } else if (Date.now() > deadline) {
        throw new Error(`rider ${username} still has trip ${trip.id} in ${trip.state}`);
      }
    }
    await new Promise((r) => setTimeout(r, 1000));
  }
}

/** Collects console errors, page errors and requests to any origin but PUBLIC_URL. */
export function watchPage(page: Page): { errors: string[]; foreign: string[] } {
  const errors: string[] = [];
  const foreign: string[] = [];
  const origin = new URL(PUBLIC_URL).origin;
  page.on("console", (msg) => {
    if (msg.type() === "error") errors.push(`console.error: ${msg.text()}`);
  });
  page.on("pageerror", (err) => errors.push(`pageerror: ${err.message}`));
  page.on("request", (req) => {
    const url = new URL(req.url());
    if (/^(https?|wss?):$/.test(url.protocol) && url.origin !== origin) foreign.push(req.url());
  });
  return { errors, foreign };
}

/**
 * Collects page's content security policy violations from its first document
 * on, so call it before the first goto. Keycloak's pages under /auth carry
 * their own policy and are left out. Returns the check that there were none.
 */
export async function expectNoCSPViolations(page: Page): Promise<() => Promise<void>> {
  const violations: string[] = [];
  await page.exposeFunction("__hailCSPViolation", (violation: string) => violations.push(violation));
  await page.addInitScript(() => {
    if (location.pathname.startsWith("/auth/")) return;
    const { __hailCSPViolation: report } = window as unknown as { __hailCSPViolation: (violation: string) => void };
    document.addEventListener("securitypolicyviolation", (e) =>
      report(`${e.effectiveDirective} blocked ${e.blockedURI} on ${location.pathname}`),
    );
  });
  // A worker's violations reach neither the document nor page.on("console"), only the browser's log.
  const cdp = await page.context().newCDPSession(page);
  cdp.on("Log.entryAdded", ({ entry }) => {
    if (entry.source === "worker" && entry.text.includes("Content Security Policy")) violations.push(entry.text);
  });
  await cdp.send("Log.enable");
  return async () => {
    // A round trip, so reports still on their way arrive first.
    await page.evaluate(() => 0);
    expect(violations, "content security policy violations").toEqual([]);
  };
}

/** Opens path and logs in through the real Keycloak page the app redirects to, landing back on path. */
export async function login(page: Page, username: string, path = "/ride"): Promise<void> {
  await page.goto(path);
  await page.waitForURL(/\/auth\/realms\/hail\//);
  await page.locator("#username").fill(username);
  await page.locator("#password").fill(fixturePassword());
  await page.locator("#kc-login").click();
  await page.waitForURL((url) => url.pathname === path);
}

/** The ride panel: the floating card on desktop, the bottom sheet on phones. */
export function ridePanel(page: Page): Locator {
  return page.getByRole("region", { name: "Ride" });
}

/**
 * Waits for the layout to settle before a screenshot or a geometry check: the
 * sheet's snap transition and the panel's entrance animation have finished,
 * and, unless camera is false, the camera has stopped (a static pin holds
 * still between polls).
 */
export async function settled(page: Page, { camera = true }: { camera?: boolean } = {}): Promise<void> {
  await expect
    .poll(() =>
      page.evaluate(
        () =>
          document.getAnimations().filter((a) => {
            const target = (a.effect as KeyframeEffect | null)?.target;
            if (a instanceof CSSTransition) return target?.classList.contains("sheet") ?? false;
            return a instanceof CSSAnimation && a.animationName === "stage-in";
          }).length,
      ),
    )
    .toBe(0);
  if (!camera) return;
  const pin = page.locator(".pin").first();
  let last: { x: number; y: number } | null = null;
  await expect
    .poll(
      async () => {
        const box = await pin.boundingBox();
        const still = !!box && !!last && Math.abs(box.x - last.x) < 0.5 && Math.abs(box.y - last.y) < 0.5;
        last = box;
        return still;
      },
      { intervals: [200] },
    )
    .toBe(true);
}

interface Rect {
  x: number;
  y: number;
  width: number;
  height: number;
}

/**
 * The part of the map no overlay covers: right of the desktop panel, or above
 * the phone sheet. The camera padding keeps framed points inside it.
 */
export async function unobscuredMap(page: Page, phone: boolean): Promise<Rect> {
  const map = await page.locator(".map").boundingBox();
  const panel = await ridePanel(page).boundingBox();
  if (!map || !panel) throw new Error("map or panel not rendered");
  if (phone) return { x: map.x, y: map.y, width: map.width, height: panel.y - map.y };
  const left = panel.x + panel.width;
  return { x: left, y: map.y, width: map.x + map.width - left, height: map.height };
}

/** Asserts a map marker is visible and lies wholly inside the unobscured map area. */
export async function expectUnobscured(page: Page, phone: boolean, marker: Locator, what: string): Promise<void> {
  await expect(marker).toBeVisible();
  const area = await unobscuredMap(page, phone);
  const box = await marker.boundingBox();
  if (!box) throw new Error(`${what} has no box`);
  const inside =
    box.x >= area.x && box.y >= area.y && box.x + box.width <= area.x + area.width && box.y + box.height <= area.y + area.height;
  expect(inside, `${what} ${JSON.stringify(box)} outside unobscured map ${JSON.stringify(area)}`).toBe(true);
}

/** Asserts the car marker lies wholly inside the unobscured map area. */
export function expectCarVisible(page: Page, phone: boolean): Promise<void> {
  return expectUnobscured(page, phone, page.locator(".car-marker"), "car");
}

/** Asserts the pickup pin lies wholly inside the unobscured map area. */
export function expectPickupVisible(page: Page, phone: boolean): Promise<void> {
  return expectUnobscured(page, phone, page.locator(".pin--pickup .pin__mark"), "pickup pin");
}

/** Authorized JSON call to the public API for housekeeping, failing on any non-2xx status. */
async function apiJSON<T>(token: string, method: string, path: string, body?: unknown): Promise<T> {
  const res = await fetch(`${PUBLIC_URL}${path}`, {
    method,
    headers: { Authorization: `Bearer ${token}`, ...(body === undefined ? {} : { "Content-Type": "application/json" }) },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  if (!res.ok) throw new Error(`${method} ${path}: HTTP ${res.status}`);
  return (await res.json()) as T;
}

/** A past ride as the history API returns it; only the fields the suite reads. */
export interface HistoryRow {
  tripId: string;
  status: "completed" | "cancelled" | "no_driver";
  paymentStatus: string;
  pickup: { label: string };
  dropoff: { label: string };
  fareCents: number;
  currency: string;
  pricingVersion: string;
  driver?: { name: string; car: string; color: string; plate: string };
}

/** The first page of username's ride history, newest first, at the app's page size. */
export async function historyFirstPage(username: string, limit: number): Promise<{ rides: HistoryRow[]; nextCursor?: string }> {
  return apiJSON(await apiToken(username), "GET", `/api/history/rides?limit=${limit}`);
}

/**
 * Makes sure username has more than one page of history, so infinite scroll
 * has a second page to load on a fresh install: books and at once cancels
 * rides until the first page has a next cursor. Cancelled rides need no driver.
 */
export async function ensureSecondHistoryPage(username: string, pageSize: number): Promise<void> {
  const token = await apiToken(username);
  // pageSize + 1 rides give a second page even from an empty history.
  const maxRides = pageSize + 1;
  for (let booked = 0; !(await historyFirstPage(username, pageSize)).nextCursor; booked++) {
    if (booked === maxRides) throw new Error(`${username} has no second history page after ${maxRides} top-up rides`);
    await ensureRiderIdle(username);
    const quote = await apiJSON<{ quoteToken: string }>(token, "POST", "/api/trips/quotes", {
      pickup: { lat: 37.7599, lng: -122.4148, label: "Mission" },
      dropoff: { lat: 37.743, lng: -122.415, label: "Bernal Heights" },
    });
    const tripId = randomUUID();
    await apiJSON(token, "POST", "/api/trips/rides", { tripId, quoteToken: quote.quoteToken });
    await ensureRiderIdle(username);
    await expect
      .poll(async () => (await fetch(`${PUBLIC_URL}/api/history/rides/${tripId}`, { headers: { Authorization: `Bearer ${token}` } })).status, {
        message: `history row for ${tripId}`,
        timeout: MARGIN_S * 1000,
      })
      .toBe(200);
  }
}

/** Polls username's current trip until it is tripId in one of states, for at most timeoutS seconds. */
async function waitTripState(token: string, tripId: string, states: string[], timeoutS: number): Promise<void> {
  await expect
    .poll(
      async () => {
        const { trip } = await riderView(token);
        return trip?.id === tripId ? trip.state : `no trip ${tripId}`;
      },
      { message: `trip ${tripId} in ${states.join(" or ")}`, timeout: timeoutS * 1000, intervals: [1000] },
    )
    .toMatch(new RegExp(`^(${states.join("|")})$`));
}

/**
 * Makes sure username's first history page holds a completed, paid ride with a driver, as the trips page needs,
 * without relying on another spec having run first: books one through the API and follows it to completion,
 * extending the test's timeout by each wait as its bound becomes known.
 */
export async function ensureCompletedRide(username: string, pageSize: number): Promise<void> {
  const paid = (r: HistoryRow) => r.status === "completed" && r.paymentStatus === "paid" && !!r.driver;
  if ((await historyFirstPage(username, pageSize)).rides.some(paid)) return;
  await ensureRiderIdle(username);
  const token = await apiToken(username);
  const legs = await LegSpeeds.watch(username);
  const tripId = randomUUID();
  let completed = false;
  try {
    const quote = await apiJSON<{ quoteToken: string }>(token, "POST", "/api/trips/quotes", {
      pickup: { lat: 37.7599, lng: -122.4148, label: "Mission" },
      dropoff: { lat: 37.743, lng: -122.415, label: "Bernal Heights" },
    });
    await apiJSON(token, "POST", "/api/trips/rides", { tripId, quoteToken: quote.quoteToken });
    extendTimeout(MATCH_S);
    await waitTripState(token, tripId, ["DriverAssigned", "DriverArrived", "InProgress", "Completed"], MATCH_S);
    const pickupS = legSeconds(MAX_ROAD_METERS, await legs.speed("pickup"), "pickup") + MARGIN_S;
    extendTimeout(pickupS);
    await waitTripState(token, tripId, ["InProgress", "Completed"], pickupS);
    const tripS = legSeconds(MAX_TRIP_METERS, await legs.speed("trip"), "trip") + MARGIN_S;
    extendTimeout(tripS);
    await waitTripState(token, tripId, ["Completed"], tripS);
    completed = true;
  } finally {
    legs.close();
    // A trip left behind would hold the rider until ensureRiderIdle waits it out in a later spec.
    if (!completed) {
      await fetch(`${PUBLIC_URL}/api/trips/rides/${encodeURIComponent(tripId)}/cancel`, {
        method: "POST",
        headers: { Authorization: `Bearer ${token}` },
      }).catch(() => undefined);
    }
  }
  extendTimeout(MARGIN_S);
  await expect
    .poll(async () => (await historyFirstPage(username, pageSize)).rides.some((r) => r.tripId === tripId && paid(r)), {
      message: `paid history row for ${tripId}`,
      timeout: MARGIN_S * 1000,
    })
    .toBe(true);
}

/** The presenter's join code state from GET /api/join/code, as ops. */
export async function fetchJoinCode(): Promise<{ code: string; joinUrl: string; guests: number; cap: number }> {
  return apiJSON(await apiToken("ops"), "GET", "/api/join/code");
}

/**
 * Cancels a guest's ride, which would run on without it, then deletes the guest and its history through join's
 * public self-delete, which also works under the lock-down. The refresh token buys a fresh access token first, so an expired one does not matter; a guest whose session has
 * already ended counts as deleted.
 */
export async function deleteGuest(refreshToken: string): Promise<void> {
  const refreshed = await fetch(`${PUBLIC_URL}/api/join/refresh`, {
    method: "POST",
    headers: { "Content-Type": "application/json" },
    body: JSON.stringify({ refreshToken }),
  });
  if (refreshed.status === 401) return;
  if (!refreshed.ok) throw new Error(`guest refresh: HTTP ${refreshed.status}`);
  const { accessToken } = (await refreshed.json()) as { accessToken: string };
  const { trip } = await riderView(accessToken);
  if (trip && CANCELLABLE.has(trip.state)) await cancelTrip(accessToken, trip.id);
  const res = await fetch(`${PUBLIC_URL}/api/join/me`, { method: "DELETE", headers: { Authorization: `Bearer ${accessToken}` } });
  if (res.status !== 204) throw new Error(`DELETE /api/join/me: HTTP ${res.status}`);
}

/** Cancels the guest's ride on a phone: the arriving sheet peeks, so Cancel is reached by expanding it. */
export async function cancelOnPhone(page: Page): Promise<void> {
  const grabber = page.locator(".sheet__grabber");
  await grabber.click();
  await expect(grabber).toHaveAttribute("aria-expanded", "true");
  await settled(page, { camera: false });
  const panel = ridePanel(page);
  await panel.getByRole("button", { name: "Cancel", exact: true }).click();
  await panel.getByRole("button", { name: "Cancel ride" }).click();
  await expect(panel.getByRole("heading", { name: "Your ride was cancelled" })).toBeVisible();
}

/** The stored guest's refresh token, kept in test memory only to delete the guest afterwards. */
export function storedRefreshToken(page: Page): Promise<string | undefined> {
  return page.evaluate(() => {
    const raw = localStorage.getItem("hail.guest");
    return raw ? (JSON.parse(raw) as { refreshToken?: string }).refreshToken : undefined;
  });
}

/** The stored guest's identity, never its tokens. */
export function storedGuest(page: Page): Promise<{ id: string; name: string } | null> {
  return page.evaluate(() => {
    const raw = localStorage.getItem("hail.guest");
    const guest = raw ? (JSON.parse(raw) as { guest?: { id: string; name: string } }).guest : undefined;
    return guest ? { id: guest.id, name: guest.name } : null;
  });
}

/** True under `make e2e-lockdown`, whose zero-trust scenario no spec may revert. */
export const LOCKDOWN = process.env.HAIL_LOCKDOWN === "1";

/** Longest a scenario step may take: the gateway ends its request after 90 s. */
export const STEP_S = 90;

/**
 * Reverts every scenario, active or not: the engine refuses a revert while a
 * step runs, so this also waits out a step that a failed test left behind.
 */
export async function revertScenarios(): Promise<void> {
  const token = await apiToken("ops");
  const headers = { Authorization: `Bearer ${token}` };
  for (const { name } of await apiJSON<ScenarioView[]>(token, "GET", "/api/ops/scenarios")) {
    await expect
      .poll(async () => (await fetch(`${PUBLIC_URL}/api/ops/scenarios/${name}/revert`, { method: "POST", headers })).status, {
        message: `revert ${name}`,
        timeout: STEP_S * 1000,
      })
      .toBe(200);
  }
}

/** Opens the presenter console in theme, with its map readable by drawnCars. */
export async function openConsole(page: Page, username: string, theme: RideOptions["theme"]): Promise<void> {
  await page.addInitScript((t) => {
    localStorage.setItem("hail.theme", t);
    window.__hailExposeMap = true;
  }, theme);
  await login(page, username, "/ops");
  await expect(page.locator("html")).toHaveAttribute("data-theme", theme);
}

/** How many cars the console map draws, of one kind or in all. */
export function drawnCars(page: Page, kind?: CarProps["kind"]): Promise<number> {
  return page.evaluate((k) => {
    const map = window.__hailConsoleMap;
    if (!map?.getLayer("fleet-cars")) return 0;
    return map.queryRenderedFeatures({ layers: ["fleet-cars"] }).filter((f) => !k || f.properties.kind === k).length;
  }, kind);
}

/** How many features one of the console map's layers draws. */
export function drawnFeatures(page: Page, layer: string): Promise<number> {
  return page.evaluate((id) => window.__hailConsoleMap?.queryRenderedFeatures({ layers: [id] }).length ?? 0, layer);
}

/** One of the console's top bar counters. */
export function counter(page: Page, label: string): Locator {
  return page.locator(".console__counter", { hasText: label }).locator("b");
}

/**
 * Waits until the console's map has loaded and draws the fleet: every driver
 * the top bar counts, at least the starting 20, has its car on the map. A few
 * can be out of view, since the fastest road between two places in the city
 * can leave it. No overlay covers them.
 */
export async function expectFleet(page: Page, timeoutS = MARGIN_S): Promise<void> {
  await expect(async () => {
    const drivers = Number(await counter(page, "Drivers").textContent());
    expect(drivers, "drivers counted").toBeGreaterThanOrEqual(20);
    const { cars, inView, loaded } = await page.evaluate(async () => {
      const map = window.__hailConsoleMap;
      const source = map?.getSource<GeoJSONSource>("fleet-cars");
      if (!map || !source) return { cars: 0, inView: 0, loaded: false };
      const { features } = (await source.getData()) as FeatureCollection<Point>;
      const bounds = map.getBounds();
      const inView = features.filter((f) => bounds.contains(f.geometry.coordinates as [number, number])).length;
      return { cars: features.length, inView, loaded: map.isSourceLoaded("openmaptiles") };
    });
    expect(loaded, "map tiles loaded").toBe(true);
    expect(cars, "cars on the map").toBe(drivers);
    expect(inView, "cars in view").toBeGreaterThanOrEqual(cars - 3);
    expect(await drawnCars(page), "cars drawn").toBeGreaterThanOrEqual(inView);
    expect(await page.locator(".console__rebuilding").count(), "overlays over the map").toBe(0);
  }).toPass({ timeout: timeoutS * 1000 });
}

/** A scenario's card in the console's rail. */
export function scenarioCard(page: Page, title: string): Locator {
  return page.getByRole("article", { name: title, exact: true });
}

/**
 * Presses a button of a scenario's card and waits for the notice that it
 * worked. A lock step's notice says it was verified.
 */
export async function stepCard(page: Page, title: string, button: string, outcome: string, verified = false): Promise<void> {
  await scenarioCard(page, title).getByRole("button", { name: button, exact: true }).click();
  const notice = page.locator(".console__notice--ok");
  await expect(notice.locator("b")).toHaveText(`${title} · ${outcome}`, { timeout: STEP_S * 1000 });
  await expect(notice.locator("span")).toHaveText(verified ? /^verified in \d+\.\d s$/ : /^in \d+\.\d s$/);
}

/**
 * Records every text that elements matching selector show from now on, for
 * states that can come and go between two looks. Returns a reader.
 */
export async function recordTexts(page: Page, selector: string): Promise<() => Promise<string[]>> {
  const texts = await page.evaluateHandle((sel) => {
    const seen: string[] = [];
    const look = () => {
      for (const el of document.querySelectorAll(sel)) {
        const text = el.textContent;
        if (text && el.checkVisibility() && !seen.includes(text)) seen.push(text);
      }
    };
    new MutationObserver(look).observe(document.body, { subtree: true, childList: true, characterData: true });
    look();
    return seen;
  }, selector);
  return () => texts.jsonValue();
}
