import { spawn } from "node:child_process";
import { randomUUID } from "node:crypto";
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { test as base, expect, type Locator, type Page } from "@playwright/test";

/** Per-project options: which demo rider logs in and which app theme is shown. */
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
export const PUBLIC_URL = (process.env.PUBLIC_URL ?? "http://localhost:8080").replace(/\/$/, "");

/**
 * Simulator pacing, mirrored from services/driver-simulator/internal/fleet/pacing.go
 * (spec 6.7): a leg takes its target time unless it would need more than the
 * speed cap, then it takes distance / cap.
 */
export const PACING = { pickupTargetS: 20, tripTargetS: 60, dwellS: 3, maxSpeedMps: 25 };

/** Simulated seconds for a leg of this length. */
export function legSeconds(meters: number, targetS: number): number {
  return Math.max(targetS, meters / PACING.maxSpeedMps);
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

/** Longest ensureRiderIdle can take: a leftover trip already in progress runs to its end. */
export const IDLE_WAIT_S = legSeconds(MAX_TRIP_METERS, PACING.tripTargetS) + MARGIN_S;

/** Reads the fixture password at runtime so it is never copied into the suite. */
export function fixturePassword(): string {
  const fromEnv = process.env.HAIL_FIXTURE_PASSWORD;
  if (fromEnv) return fromEnv;
  const values = readFileSync(new URL("../../deploy/chart/values.yaml", import.meta.url), "utf8");
  const m = /^\s*testPasswords:\s*\n(?:\s+\w+:.*\n)*?\s+fixture:\s*"?([^"\n]+?)"?\s*$/m.exec(values);
  if (!m?.[1]) throw new Error("keycloak.testPasswords.fixture not found in deploy/chart/values.yaml");
  return m[1];
}

/** A direct-grant token from the simulator client, for API housekeeping only; the UI logs in through Keycloak. */
async function apiToken(username: string): Promise<string> {
  const res = await fetch(`${PUBLIC_URL}/auth/realms/hail/protocol/openid-connect/token`, {
    method: "POST",
    body: new URLSearchParams({ grant_type: "password", client_id: "hail-sim", username, password: fixturePassword() }),
  });
  if (!res.ok) throw new Error(`token for ${username}: HTTP ${res.status}`);
  return ((await res.json()) as { access_token: string }).access_token;
}

interface ActiveTrip {
  id: string;
  state: string;
}

/** The rider's current trip from the first event of the rider stream. */
async function currentTrip(token: string): Promise<ActiveTrip | null> {
  const ctrl = new AbortController();
  const res = await fetch(`${PUBLIC_URL}/api/query/me/stream`, { headers: { Authorization: `Bearer ${token}` }, signal: ctrl.signal });
  if (!res.ok || !res.body) throw new Error(`rider stream: HTTP ${res.status}`);
  const reader = res.body.getReader();
  const decoder = new TextDecoder();
  let buf = "";
  try {
    for (;;) {
      const { value, done } = await reader.read();
      if (done) throw new Error("rider stream closed before its snapshot");
      buf += decoder.decode(value, { stream: true });
      const m = /event: snapshot\r?\ndata: (.*)\r?\n/.exec(buf);
      if (m) return (JSON.parse(m[1]!) as { trip: ActiveTrip | null }).trip;
    }
  } finally {
    ctrl.abort();
  }
}

const TERMINAL = new Set(["Completed", "Cancelled", "NoDriverFound"]);
const CANCELLABLE = new Set(["Requested", "DriverAssigned", "DriverArrived"]);

/**
 * Leaves the rider with no active trip, so a run that failed mid-ride cannot
 * wedge the next one: a trip that can still be cancelled is cancelled, and one
 * already in progress is waited out.
 */
export async function ensureRiderIdle(username: string): Promise<void> {
  const token = await apiToken(username);
  const deadline = Date.now() + IDLE_WAIT_S * 1000;
  for (;;) {
    const trip = await currentTrip(token);
    if (!trip || TERMINAL.has(trip.state)) return;
    if (CANCELLABLE.has(trip.state)) {
      const res = await fetch(`${PUBLIC_URL}/api/trips/rides/${encodeURIComponent(trip.id)}/cancel`, {
        method: "POST",
        headers: { Authorization: `Bearer ${token}` },
      });
      // 409 means the trip moved on (started or ended) since the snapshot; look again.
      if (!res.ok && res.status !== 409) throw new Error(`cancel leftover trip ${trip.id}: HTTP ${res.status}`);
    } else if (Date.now() > deadline) {
      throw new Error(`rider ${username} still has trip ${trip.id} in ${trip.state}`);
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

/** The presenter's join code state from GET /api/join/code, as ops. */
export async function fetchJoinCode(): Promise<{ code: string; joinUrl: string; guests: number; cap: number }> {
  return apiJSON(await apiToken("ops"), "GET", "/api/join/code");
}

/**
 * Deletes every guest and its history through join's admin DELETE /guests.
 * No route exposes that port, so this port-forwards to it like the Go suite.
 */
export async function endGuestSession(): Promise<void> {
  const context = process.env.KUBE_CONTEXT ?? "kind-hail";
  const pf = spawn("kubectl", ["--context", context, "-n", "rideshare", "port-forward", "svc/join", ":9090"], {
    stdio: ["ignore", "pipe", "pipe"],
  });
  try {
    const port = await new Promise<string>((resolve, reject) => {
      let out = "";
      let err = "";
      const timer = setTimeout(() => reject(new Error(`port-forward to join not ready: ${err}`)), 20_000);
      pf.stdout.on("data", (chunk: Buffer) => {
        out += chunk.toString();
        const m = /Forwarding from 127\.0\.0\.1:(\d+)/.exec(out);
        if (m) {
          clearTimeout(timer);
          resolve(m[1]!);
        }
      });
      pf.stderr.on("data", (chunk: Buffer) => (err += chunk.toString()));
      pf.on("exit", (code) => {
        clearTimeout(timer);
        reject(new Error(`port-forward to join exited ${code}: ${err}`));
      });
    });
    const res = await fetch(`http://127.0.0.1:${port}/guests`, { method: "DELETE" });
    if (!res.ok) throw new Error(`DELETE /guests: HTTP ${res.status}`);
  } finally {
    pf.kill();
  }
}
