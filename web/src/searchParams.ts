// The router's default search parser JSON-decodes values, which turns a join
// code like "234567" or "2E5678" into a number. Every search value here is a
// plain string, so search params are read and written as-is.

/** Parses a URL query string into string values. */
export function parseSearch(searchStr: string): Record<string, string> {
  return Object.fromEntries(new URLSearchParams(searchStr));
}

/** Serialises string search values into "?a=b", or "" when there are none. */
export function stringifySearch(search: Record<string, unknown>): string {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(search)) {
    if (value !== undefined && value !== null) params.set(key, String(value));
  }
  const str = params.toString();
  return str ? `?${str}` : "";
}
