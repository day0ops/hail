import { useCallback, useState } from "react";
import { useEventStream, type SSEEvent } from "../api/useEventStream";
import type { FeedItem, FeedKind } from "./api";

const FEED_PATH = "/api/ops/feed";

function toFeedItem(ev: SSEEvent): FeedItem {
  const data = JSON.parse(ev.data) as { at: string };
  return { kind: ev.event as FeedKind, at: data.at, data };
}

/**
 * The console's live event feed over GET /api/ops/feed, newest first and
 * capped at limit. The feed has no snapshot or history, so the stream is
 * live as soon as it connects.
 */
export function useOpsFeed(limit = 200): FeedItem[] {
  const [items, setItems] = useState<FeedItem[]>([]);
  const onEvent = useCallback((ev: SSEEvent) => setItems((prev) => [toFeedItem(ev), ...prev].slice(0, limit)), [limit]);
  useEventStream(FEED_PATH, onEvent, { requiresSnapshot: false });
  return items;
}
