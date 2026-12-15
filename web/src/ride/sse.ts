/** One dispatched Server-Sent Event. */
export interface SSEEvent {
  event: string;
  data: string;
}

/** Parser state carried between chunks. */
export interface SSEState {
  /** Unterminated tail of the previous chunk. */
  buffer: string;
  event: string;
  data: string[];
}

/** State for a fresh connection. */
export const initialSSEState: SSEState = { buffer: "", event: "", data: [] };

/**
 * Incrementally parses a text/event-stream chunk per the WHATWG rules:
 * lines may be split across chunks and end in LF, CRLF or CR; comment lines
 * (": hb") are ignored; multi-line `data:` fields join with "\n"; a blank
 * line dispatches the pending event, or drops it when it has no data.
 */
export function parseSSE(chunk: string, state: SSEState): { events: SSEEvent[]; state: SSEState } {
  let text = state.buffer + chunk;
  let { event, data } = state;
  data = [...data];
  const events: SSEEvent[] = [];

  // A trailing CR may be the first half of a CRLF split across chunks.
  let held = "";
  if (text.endsWith("\r")) {
    held = "\r";
    text = text.slice(0, -1);
  }

  const lines = text.split(/\r\n|\r|\n/);
  const rest = lines.pop() ?? "";
  for (const line of lines) {
    if (line === "") {
      if (data.length > 0) events.push({ event: event || "message", data: data.join("\n") });
      event = "";
      data = [];
      continue;
    }
    if (line.startsWith(":")) continue;
    const colon = line.indexOf(":");
    const field = colon === -1 ? line : line.slice(0, colon);
    let value = colon === -1 ? "" : line.slice(colon + 1);
    if (value.startsWith(" ")) value = value.slice(1);
    if (field === "event") event = value;
    else if (field === "data") data.push(value);
  }

  return { events, state: { buffer: rest + held, event, data } };
}
