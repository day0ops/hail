import { memo, useLayoutEffect, useRef, useState } from "react";
import type { StreamStatus } from "../../api/useEventStream";
import type { FeedItem, ScenarioView } from "../api";
import { useOpsFeed } from "../useOpsFeed";
import { formatFeed } from "./formatFeed";

/** Shown until the first event; a stream that was never live is still connecting. */
const EMPTY: Record<StreamStatus, string> = {
  connecting: "Connecting to the event feed…",
  live: "No events since this page opened. New ones appear here as they happen.",
  reconnecting: "Connecting to the event feed…",
  unavailable: "Can't reach the event feed. Retrying…",
};

/** The live list of domain events, attacks and scenario steps, newest first. */
export const EventList = memo(function EventList({ scenarios }: { scenarios: ScenarioView[] | undefined }) {
  const { items, status } = useOpsFeed();
  const newest = items[0]?.seq ?? 0;
  const list = useRef<HTMLOListElement>(null);
  const shown = useRef(newest);
  const [scrolled, setScrolled] = useState(false);

  // New rows go in above the ones a scrolled presenter is reading, so scroll down by as much.
  useLayoutEffect(() => {
    const added = newest - shown.current;
    shown.current = newest;
    const el = list.current;
    if (el && el.scrollTop > 0) el.scrollTop += added * (el.firstElementChild as HTMLElement).offsetHeight;
  }, [newest]);

  const toNewest = () => {
    if (!list.current) return;
    list.current.scrollTop = 0;
    // The button is about to go, and would drop the focus.
    list.current.focus();
  };

  return (
    <section className="strip__events" aria-labelledby="events-label">
      <div className="strip__head">
        <h2 id="events-label" className="label">
          Live events
        </h2>
        {items.length > 0 && (status === "reconnecting" || status === "unavailable") && <span className="strip__stale">Not live, reconnecting…</span>}
        {scrolled && (
          <button type="button" className="strip__newest" onClick={toNewest}>
            Back to newest
          </button>
        )}
      </div>
      {items.length > 0 ? (
        <ol ref={list} className="events" aria-labelledby="events-label" tabIndex={0} onScroll={(e) => setScrolled(e.currentTarget.scrollTop > 0)}>
          {items.map((item) => (
            <EventRow key={item.seq} item={item} scenarios={scenarios} />
          ))}
        </ol>
      ) : (
        <p className="strip__empty">{EMPTY[status]}</p>
      )}
    </section>
  );
});

const EventRow = memo(function EventRow({ item, scenarios }: { item: FeedItem; scenarios: ScenarioView[] | undefined }) {
  const { time, type, tone, detail, title } = formatFeed(item, scenarios);
  return (
    <li className="events__row" title={title}>
      <span className="events__time">{time}</span>
      <span className={`events__type events__type--${tone}`}>{type}</span>
      <span className="events__detail">
        {detail.map((part, i) => (
          <span key={i} className={part.tone && `events__${part.tone}`}>
            {part.text}
          </span>
        ))}
      </span>
    </li>
  );
});
