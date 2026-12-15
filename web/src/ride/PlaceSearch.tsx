import { skipToken, useQuery } from "@tanstack/react-query";
import { useEffect, useId, useState, type KeyboardEvent } from "react";
import { useApi } from "../api/ApiScope";
import type { ApiFetch } from "../api/client";
import type { LngLat } from "../map/interpolate";
import { formatDistance, haversineMeters } from "./countdown";
import { categoryLabel } from "./format";
import type { Place, PlaceResult } from "./types";

/** Delay between the last keystroke and the search request. */
export const SEARCH_DEBOUNCE_MS = 250;

/** Same-name results of one category closer than this are one place mapped twice (a node and a building). */
const SAME_PLACE_M = 150;

type Status = "idle" | "loading" | "done" | "error";

/**
 * Drops a result that repeats the name and category of a kept one within
 * SAME_PLACE_M; distinct branches of a chain stay.
 */
function dedupe(results: PlaceResult[]): PlaceResult[] {
  const kept: PlaceResult[] = [];
  for (const r of results) {
    const twin = kept.some((k) => k.label === r.label && k.category === r.category && haversineMeters(k, r) < SAME_PLACE_M);
    if (!twin) kept.push(r);
  }
  return kept;
}

/** A search request; near is rounded to about a metre so the query key stays stable. */
interface SearchInput {
  q: string;
  lat?: string;
  lng?: string;
}

function searchInput(q: string, near: LngLat | undefined): SearchInput {
  return { q: q.slice(0, 100), lat: near?.lat.toFixed(5), lng: near?.lng.toFixed(5) };
}

async function searchPlaces(api: ApiFetch, { q, lat, lng }: SearchInput, signal: AbortSignal): Promise<PlaceResult[]> {
  const params = new URLSearchParams({ q, limit: "8" });
  if (lat && lng) {
    params.set("lat", lat);
    params.set("lng", lng);
  }
  try {
    const body = await api<{ results: PlaceResult[] }>(`/api/places/search?${params}`, { signal });
    return dedupe(body.results);
  } catch (err) {
    if (!signal.aborted) console.warn("place search:", err);
    throw err;
  }
}

/** value, once it has stopped changing for ms. */
function useDebounced<T>(value: T, ms: number): T {
  const [settled, setSettled] = useState(value);
  useEffect(() => {
    const id = setTimeout(() => setSettled(value), ms);
    return () => clearTimeout(id);
  }, [value, ms]);
  return settled;
}

interface PlaceSearchProps {
  /** Visible field label, also the accessible name. */
  label: string;
  placeholder: string;
  value: Place | null;
  onSelect: (place: Place) => void;
  onFocus?: () => void;
  /** Ranks results near this point first. */
  near?: LngLat;
  /** Marks the field the next map click fills. */
  active?: boolean;
}

/**
 * Search-as-you-type place field over /api/places/search, following the
 * ARIA combobox pattern: arrows move through results, Enter picks, Escape
 * closes and then restores the chosen place.
 */
export function PlaceSearch({ label, placeholder, value, onSelect, onFocus, near, active }: PlaceSearchProps) {
  const id = useId();
  const listId = `${id}-list`;
  const [text, setText] = useState(value?.label ?? "");
  const [shownValue, setShownValue] = useState(value);
  const [open, setOpen] = useState(false);
  const [activeIndex, setActiveIndex] = useState(-1);

  // A place chosen elsewhere (a map click, a swap) replaces the typed text.
  if (value !== shownValue) {
    setShownValue(value);
    setText(value?.label ?? "");
    setOpen(false);
  }

  const query = text.trim();
  const searching = open && query !== "" && query !== value?.label;
  const debounced = useDebounced(query, SEARCH_DEBOUNCE_MS);
  // Until typing settles, the previous query's results stay.
  const enabled = searching && debounced !== "";
  const input = searchInput(debounced, near);
  const api = useApi();
  const search = useQuery({
    queryKey: ["places", "search", input],
    queryFn: enabled ? ({ signal }) => searchPlaces(api, input, signal) : skipToken,
  });
  const status: Status = !enabled ? "idle" : search.isPending ? "loading" : search.isError ? "error" : "done";
  const results = (enabled && search.data) || [];

  // Highlight the option Enter will pick whenever new results arrive.
  const [seenResults, setSeenResults] = useState(search.data);
  if (search.data !== seenResults) {
    setSeenResults(search.data);
    setActiveIndex(0);
  }

  const showList = searching && (status === "done" || status === "error");

  const choose = (r: PlaceResult) => {
    setOpen(false);
    setText(r.label);
    onSelect({ lat: r.lat, lng: r.lng, label: r.label });
  };

  const restore = () => {
    setOpen(false);
    setText(value?.label ?? "");
  };

  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    const count = showList ? results.length : 0;
    switch (e.key) {
      case "ArrowDown":
        e.preventDefault();
        setOpen(true);
        if (count) setActiveIndex((i) => (i + 1) % count);
        break;
      case "ArrowUp":
        e.preventDefault();
        if (count) setActiveIndex((i) => (i <= 0 ? count - 1 : i - 1));
        break;
      case "Enter": {
        const pick = count ? results[activeIndex] : undefined;
        if (pick) {
          e.preventDefault();
          choose(pick);
        }
        break;
      }
      case "Escape":
        if (showList) {
          e.preventDefault();
          setOpen(false);
        } else if (text !== (value?.label ?? "")) {
          e.preventDefault();
          restore();
        }
        break;
    }
  };

  // Branches of one chain share a name, so their distance from pickup tells them apart.
  const repeated = new Set(results.filter((r, i) => results.findIndex((o) => o.label === r.label) !== i).map((r) => r.label));
  const meta = (r: PlaceResult) =>
    [r.category ? categoryLabel(r.category) : null, near && repeated.has(r.label) ? `${formatDistance(haversineMeters(near, r))} away` : null]
      .filter(Boolean)
      .join(" · ");

  const activeId = showList && activeIndex >= 0 ? `${id}-opt-${activeIndex}` : undefined;

  return (
    <div className={`search${active ? " search--active" : ""}`}>
      <label className="search__label" htmlFor={`${id}-input`}>
        {label}
        {status === "loading" && searching && <span className="search__spinner" aria-hidden="true" />}
      </label>
      <input
        id={`${id}-input`}
        className="search__input"
        type="text"
        role="combobox"
        autoComplete="off"
        spellCheck={false}
        placeholder={placeholder}
        aria-autocomplete="list"
        aria-expanded={showList}
        aria-controls={listId}
        aria-activedescendant={activeId}
        value={text}
        onChange={(e) => {
          setText(e.target.value);
          setOpen(true);
        }}
        onFocus={(e) => {
          e.target.select();
          onFocus?.();
        }}
        onBlur={restore}
        onKeyDown={onKeyDown}
      />
      <ul id={listId} role="listbox" aria-label={`${label} suggestions`} className="search__list" hidden={!showList}>
        {showList && status === "error" && (
          <li className="search__note" role="presentation">
            Search is unavailable right now. Try again in a moment.
          </li>
        )}
        {showList && status === "done" && results.length === 0 && (
          <li className="search__note" role="presentation">
            No places match “{query}” in San Francisco.
          </li>
        )}
        {showList &&
          results.map((r, i) => (
            <li
              key={`${r.label}|${r.category}|${r.lat}|${r.lng}`}
              id={`${id}-opt-${i}`}
              role="option"
              aria-selected={i === activeIndex}
              className="search__option"
              // Keeps focus in the input so blur does not close the list first.
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => choose(r)}
              onMouseMove={() => setActiveIndex(i)}
            >
              <span className="search__option-icon" aria-hidden="true">
                <svg width="14" height="14" viewBox="0 0 24 24" fill="none" stroke="currentColor" strokeWidth="2.2" strokeLinecap="round" strokeLinejoin="round">
                  <path d="M12 21s-7-6.2-7-11.5A7 7 0 0 1 19 9.5C19 14.8 12 21 12 21z" />
                  <circle cx="12" cy="9.5" r="2.5" />
                </svg>
              </span>
              <span className="search__option-text">
                <span className="search__option-label">{r.label}</span>
                {meta(r) && <span className="search__option-meta">{meta(r)}</span>}
              </span>
            </li>
          ))}
      </ul>
    </div>
  );
}
