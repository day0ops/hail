import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { ApiError, createApiFetch, type ApiFetch } from "./client";

const fetchMock = vi.fn<typeof fetch>();

let apiFetch: ApiFetch;

beforeEach(() => {
  vi.stubGlobal("fetch", fetchMock);
  apiFetch = createApiFetch(() => Promise.resolve("tok-123"));
});

afterEach(() => {
  fetchMock.mockReset();
  vi.unstubAllGlobals();
});

function json(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });
}

describe("apiFetch", () => {
  it("adds the bearer token and parses the JSON body", async () => {
    fetchMock.mockResolvedValue(json({ ok: true }));

    await expect(apiFetch<{ ok: boolean }>("/api/trips")).resolves.toEqual({ ok: true });

    const [path, init] = fetchMock.mock.calls[0]!;
    expect(path).toBe("/api/trips");
    expect(new Headers(init?.headers).get("Authorization")).toBe("Bearer tok-123");
  });

  it("sets a JSON content type when sending a body", async () => {
    fetchMock.mockResolvedValue(json({}));

    await apiFetch("/api/trips", { method: "POST", body: "{}" });

    expect(new Headers(fetchMock.mock.calls[0]![1]?.headers).get("Content-Type")).toBe("application/json");
  });

  it("maps an httpx error body to ApiError", async () => {
    fetchMock.mockResolvedValue(
      json({ error: { code: "outside_service_area", message: "pickup is outside the service area" } }, 400),
    );

    const err = await apiFetch("/api/trips").catch((e: unknown) => e);

    expect(err).toBeInstanceOf(ApiError);
    expect(err).toMatchObject({
      status: 400,
      code: "outside_service_area",
      message: "pickup is outside the service area",
    });
  });

  it("maps a flat OSRM error body to ApiError", async () => {
    fetchMock.mockResolvedValue(json({ code: "NoRoute", message: "Impossible route" }, 400));

    await expect(apiFetch("/api/route/x")).rejects.toMatchObject({ status: 400, code: "NoRoute", message: "Impossible route" });
  });

  it("falls back to the status for a non-JSON error", async () => {
    fetchMock.mockResolvedValue(new Response("upstream down", { status: 503, statusText: "Service Unavailable" }));

    const err = await apiFetch("/api/trips").catch((e: unknown) => e);

    expect(err).toMatchObject({ status: 503, code: "unknown", message: "Service Unavailable" });
  });

  it("retries a 401 once with a renewed token", async () => {
    const provider = vi.fn((opts?: { refresh?: boolean }) => Promise.resolve(opts?.refresh ? "tok-new" : "tok-old"));
    apiFetch = createApiFetch(provider);
    fetchMock.mockResolvedValueOnce(new Response("", { status: 401 })).mockResolvedValueOnce(json({ ok: true }));

    await expect(apiFetch("/api/trips")).resolves.toEqual({ ok: true });

    expect(provider).toHaveBeenLastCalledWith({ refresh: true });
    expect(fetchMock).toHaveBeenCalledTimes(2);
    expect(new Headers(fetchMock.mock.calls[1]![1]?.headers).get("Authorization")).toBe("Bearer tok-new");
  });

  it("gives up after a second 401", async () => {
    fetchMock.mockResolvedValue(new Response("", { status: 401, statusText: "Unauthorized" }));

    await expect(apiFetch("/api/trips")).rejects.toMatchObject({ status: 401 });
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it("passes the abort signal through to fetch", async () => {
    fetchMock.mockResolvedValue(json({}));
    const ctrl = new AbortController();

    await apiFetch("/api/trips", { signal: ctrl.signal });

    expect(fetchMock.mock.calls[0]![1]?.signal).toBe(ctrl.signal);
  });
});
