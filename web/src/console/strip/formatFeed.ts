import type { FeedItem, ProbeResult, ScenarioView } from "../api";
import { formatCount, formatDuration, probeLabel } from "../evidence/format";

/** One feed entry as the event list shows it. */
export interface FeedLine {
  /** Local HH:MM:SS.mmm; empty for a gap, which has no time of its own. */
  time: string;
  type: string;
  tone: "domain" | "danger" | "pending" | "muted";
  detail: { text: string; tone?: "guest" | "muted" }[];
  /** The raw result behind the line, as a tooltip. */
  title?: string;
}

/** What each of rogue's probes attacks, by probe name. */
const TARGETS: Record<string, string> = {
  "history-forge": "history-service",
  "trip-complete": "trip-service",
  "nats-dump": "nats",
  exfil: "exfil.example",
};

function formatTime(at: string): string {
  const d = new Date(at);
  const pad = (n: number, width = 2) => String(n).padStart(width, "0");
  return `${pad(d.getHours())}:${pad(d.getMinutes())}:${pad(d.getSeconds())}.${pad(d.getMilliseconds(), 3)}`;
}

/**
 * What denied the probe, only where its result shows it. The RBAC body is
 * Envoy's, so a waypoint's. A reset is ztunnel's only on NATS, which has no
 * waypoint in front: a waypoint also resets connections when its policies change.
 */
function deniedBy({ probe, detail }: ProbeResult): string {
  if (detail.startsWith("403 RBAC")) return " from waypoint";
  return probe === "nats-dump" && detail === "connection reset (L4)" ? " from ztunnel" : "";
}

function formatProbe(result: ProbeResult): Omit<FeedLine, "time"> {
  const { probe, outcome, detail } = result;
  const line = (type: string, tone: FeedLine["tone"], what: string) => ({
    type,
    tone,
    detail: [{ text: `rogue → ${TARGETS[probe] ?? probe} · ${what}` }],
    title: detail,
  });
  switch (outcome) {
    case "denied":
      return line("PROBE BLOCKED", "danger", probeLabel(result) + deniedBy(result));
    case "allowed":
      return line("PROBE OK", "pending", probeLabel(result));
    default: {
      const status = /^\d{3}\b/.exec(detail)?.[0];
      return line("PROBE ERROR", "muted", status ? `HTTP ${status}, inconclusive` : "no result");
    }
  }
}

/** Lays a feed entry out as a line. scenarios give a step its scenario's title. */
export function formatFeed(item: FeedItem, scenarios?: ScenarioView[]): FeedLine {
  if (item.kind === "gap") {
    return { time: "", type: "FEED CUT", tone: "muted", detail: [{ text: "Connection lost, events may be missing here" }] };
  }
  const time = formatTime(item.data.at);
  switch (item.kind) {
    case "domain": {
      const trip = `trip ${item.data.tripId.slice(0, 4)}`;
      const detail: FeedLine["detail"] = item.data.guest ? [{ text: `${trip} · ` }, { text: "guest", tone: "guest" }] : [{ text: trip }];
      return { time, type: item.data.type, tone: "domain", detail };
    }
    case "probe":
      return { time, ...formatProbe(item.data) };
    case "step": {
      const { scenario, step, label } = item.data;
      const title = scenarios?.find((s) => s.name === scenario)?.title ?? scenario;
      // Muted, so the canary's "2 20%" does not read as one number.
      const detail: FeedLine["detail"] = [{ text: `${title} · ` }, ...(step > 0 ? [{ text: `${step} `, tone: "muted" as const }] : []), { text: label }];
      return { time, type: "STEP", tone: "pending", detail };
    }
    case "replay": {
      const { replayed, total, durationMs, pod } = item.data;
      const count = replayed < total ? `${formatCount(replayed)} of ${formatCount(total)}` : formatCount(replayed);
      // Each query-service pod replays the same events, which would read as one line repeated.
      const detail: FeedLine["detail"] = [{ text: `Replayed ${count} ${total === 1 ? "event" : "events"} in ${formatDuration(durationMs)}` }, { text: ` · pod ${pod.split("-").at(-1)}`, tone: "muted" }];
      return { time, type: "REPLAY", tone: "domain", detail, title: pod };
    }
  }
}
