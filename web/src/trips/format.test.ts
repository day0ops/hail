import { describe, expect, it } from "vitest";
import type { HistoryRide } from "../api/history";
import { formatDistance } from "../ride/countdown";
import { formatDuration, formatTime, formatWhen, tripFare } from "./format";

// ICU separates the time from AM/PM with a narrow no-break space.
const plain = (s: string) => s.replace(/\s/g, " ");
const LA = { locale: "en-US", timeZone: "America/Los_Angeles" };

describe("formatWhen", () => {
  it("shows the weekday, date and time in the given locale and time zone", () => {
    expect(plain(formatWhen("2025-12-09T02:42:00Z", LA))).toBe("Mon, Dec 8 · 6:42 PM");
  });

  it("follows the time zone across midnight", () => {
    expect(plain(formatWhen("2025-12-09T02:42:00Z", { locale: "en-US", timeZone: "UTC" }))).toBe("Tue, Dec 9 · 2:42 AM");
  });

  it("uses the locale's own order and clock", () => {
    expect(plain(formatWhen("2025-12-09T02:42:00Z", { locale: "en-GB", timeZone: "Europe/London" }))).toBe("Tue 9 Dec · 2:42");
  });
});

describe("browser time zone", () => {
  it("defaults to the viewer's own locale and time zone", () => {
    const { locale, timeZone } = Intl.DateTimeFormat().resolvedOptions();
    const iso = "2025-12-09T02:42:00Z";
    expect(formatWhen(iso)).toBe(formatWhen(iso, { locale, timeZone }));
    expect(formatTime(iso)).toBe(formatTime(iso, { locale, timeZone }));
  });
});

describe("formatTime", () => {
  it("shows the time only", () => {
    expect(plain(formatTime("2025-12-09T02:42:00Z", LA))).toBe("6:42 PM");
  });
});

describe("formatDuration", () => {
  it("shows minutes under an hour", () => {
    expect(formatDuration(14 * 60)).toBe("14 min");
    expect(formatDuration(14 * 60 + 29)).toBe("14 min");
    expect(formatDuration(59 * 60 + 20)).toBe("59 min");
  });

  it("shows hours and two-digit minutes from an hour", () => {
    expect(formatDuration(65 * 60)).toBe("1 h 05 min");
    expect(formatDuration(59 * 60 + 40)).toBe("1 h 00 min");
    expect(formatDuration(2 * 3600 + 13 * 60)).toBe("2 h 13 min");
  });

  it("never shows zero minutes", () => {
    expect(formatDuration(20)).toBe("<1 min");
    expect(formatDuration(0)).toBe("<1 min");
  });
});

describe("distance", () => {
  it("uses P3's miles and feet", () => {
    expect(formatDistance(5150)).toBe("3.2 mi");
    expect(formatDistance(120)).toBe("400 ft");
  });
});

describe("tripFare", () => {
  const ride = (status: HistoryRide["status"], currency = "USD") =>
    ({ status, fareCents: 1804, currency, paymentStatus: status === "completed" ? "paid" : "none" }) as HistoryRide;

  it("formats a completed ride's fare in its currency as a charge", () => {
    expect(tripFare(ride("completed"))).toEqual({ amount: "$18.04", charged: true });
    expect(tripFare(ride("completed", "EUR"))).toEqual({ amount: "€18.04", charged: true });
  });

  it("never treats a cancelled or no-driver ride's quoted fare as a charge", () => {
    expect(tripFare(ride("cancelled"))).toEqual({ amount: "$18.04", charged: false });
    expect(tripFare(ride("no_driver"))).toEqual({ amount: "$18.04", charged: false });
  });
});
