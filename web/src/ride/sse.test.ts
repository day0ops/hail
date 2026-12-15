import { describe, expect, it } from "vitest";
import { initialSSEState, parseSSE, type SSEEvent, type SSEState } from "./sse";

function feed(chunks: string[]): SSEEvent[] {
  let state: SSEState = initialSSEState;
  const out: SSEEvent[] = [];
  for (const chunk of chunks) {
    const r = parseSSE(chunk, state);
    out.push(...r.events);
    state = r.state;
  }
  return out;
}

const stream = 'event: snapshot\ndata: {"trip":null}\n\nevent: trip\ndata: {"id":"t1"}\n\n';

describe("parseSSE", () => {
  it("parses whole events", () => {
    expect(feed([stream])).toEqual([
      { event: "snapshot", data: '{"trip":null}' },
      { event: "trip", data: '{"id":"t1"}' },
    ]);
  });

  it("gives the same result for every split point, including inside a field name and value", () => {
    const want = feed([stream]);
    for (let i = 1; i < stream.length; i++) {
      expect(feed([stream.slice(0, i), stream.slice(i)])).toEqual(want);
    }
  });

  it("handles one character at a time", () => {
    expect(feed([...stream])).toEqual(feed([stream]));
  });

  it("accepts CRLF and bare CR line endings, including a CRLF split across chunks", () => {
    const crlf = stream.replace(/\n/g, "\r\n");
    expect(feed([crlf])).toEqual(feed([stream]));
    // A final bare CR could still become CRLF, so it resolves with the next chunk.
    expect(feed([stream.replace(/\n/g, "\r"), ": hb"])).toEqual(feed([stream]));
    const cut = crlf.indexOf("\r\n") + 1;
    expect(feed([crlf.slice(0, cut), crlf.slice(cut)])).toEqual(feed([stream]));
  });

  it("ignores heartbeat comments", () => {
    expect(feed([": hb\n\n", stream, ": hb\n\n"])).toEqual(feed([stream]));
  });

  it("joins multi-line data with newlines and defaults the event name", () => {
    expect(feed(["data: a\ndata:b\ndata\n\n"])).toEqual([{ event: "message", data: "a\nb\n" }]);
  });

  it("drops an event with no data and keeps an unterminated one pending", () => {
    const first = parseSSE("event: trip\n\nevent: trip\ndata: x\n", initialSSEState);
    expect(first.events).toEqual([]);
    expect(parseSSE("\n", first.state).events).toEqual([{ event: "trip", data: "x" }]);
  });
});
