import { useCallback, useState } from "react";
import { useEventStream, type SSEEvent, type StreamStatus } from "../api/useEventStream";
import type { FeedItem, FeedPayload } from "./api";

const FEED_PATH = "/api/ops/feed";

const KINDS: Record<FeedPayload["kind"], true> = { domain: true, probe: true, step: true, replay: true };

function prepend(items: FeedItem[], entry: FeedPayload | { kind: "gap" }, limit: number): FeedItem[] {
  const seq = (items[0]?.seq ?? 0) + 1;
  return [{ seq, ...entry }, ...items].slice(0, limit);
}

/**
 * The console's live event feed over GET /api/ops/feed, newest first and
 * capped at limit, with the connection's status. The feed has no snapshot or
 * history: the stream is live as soon as it connects, and events sent while
 * it is down never arrive, so every lost connection adds a "gap" entry.
 */
export function useOpsFeed(limit = 200): { items: FeedItem[]; status: StreamStatus } {
  const [items, setItems] = useState<FeedItem[]>([]);
  const onEvent = useCallback(
    (ev: SSEEvent) => {
      // A newer server can send kinds this page has no line for.
      if (!Object.hasOwn(KINDS, ev.event)) return;
      const payload = { kind: ev.event, data: JSON.parse(ev.data) as unknown } as FeedPayload;
      setItems((prev) => prepend(prev, payload, limit));
    },
    [limit],
  );
  const status = useEventStream(FEED_PATH, onEvent, { requiresSnapshot: false });

  const [lastStatus, setLastStatus] = useState(status);
  if (status !== lastStatus) {
    setLastStatus(status);
    if (lastStatus === "live") setItems((prev) => prepend(prev, { kind: "gap" }, limit));
  }
  return { items, status };
}
