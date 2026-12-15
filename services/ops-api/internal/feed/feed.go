// Package feed fans live events out to the console over Server-Sent
// Events. A stream carries only what happens after it connects.
package feed

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"sync"
	"time"
)

// DefaultHeartbeat is how often an idle stream emits a comment line so
// proxies keep the connection open.
const DefaultHeartbeat = 15 * time.Second

// writeTimeout bounds one write to a stream, so a client that stopped
// reading does not pin its handler.
const writeTimeout = 10 * time.Second

// subscriberBuffer is how many events a stream may fall behind before it is
// dropped; the browser's EventSource reconnects on its own.
const subscriberBuffer = 256

type event struct {
	name string
	data []byte
}

// Hub broadcasts events to every connected stream. The zero value is not
// usable; call New.
type Hub struct {
	heartbeat time.Duration

	mu     sync.Mutex
	subs   map[chan event]struct{}
	closed bool
}

// New returns a Hub whose streams emit a heartbeat comment every heartbeat.
func New(heartbeat time.Duration) *Hub {
	return &Hub{heartbeat: heartbeat, subs: map[chan event]struct{}{}}
}

// Publish sends v, as JSON, to every connected stream as an SSE event named
// name. It never blocks: a stream that has fallen behind is closed.
func (h *Hub) Publish(name string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		log.Printf("ops-api: marshal %s feed event: %v", name, err)
		return
	}
	ev := event{name: name, data: data}
	h.mu.Lock()
	defer h.mu.Unlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
			delete(h.subs, ch)
			close(ch)
		}
	}
}

// Close ends every open stream and any opened later, for server shutdown.
func (h *Hub) Close() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.closed = true
	for ch := range h.subs {
		delete(h.subs, ch)
		close(ch)
	}
}

func (h *Hub) subscribe() (<-chan event, func()) {
	ch := make(chan event, subscriberBuffer)
	h.mu.Lock()
	if h.closed {
		close(ch)
	} else {
		h.subs[ch] = struct{}{}
	}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		defer h.mu.Unlock()
		if _, ok := h.subs[ch]; ok {
			delete(h.subs, ch)
			close(ch)
		}
	}
}

// ServeHTTP streams events published from now on, with heartbeats, until
// the client goes away or falls behind, or the hub closes.
func (h *Hub) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	ch, cancel := h.subscribe()
	defer cancel()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	// write sets a fresh deadline, writes and flushes; false ends the stream.
	write := func(fn func() error) bool {
		if err := rc.SetWriteDeadline(time.Now().Add(writeTimeout)); err != nil && !errors.Is(err, http.ErrNotSupported) {
			return false
		}
		if err := fn(); err != nil {
			return false
		}
		return rc.Flush() == nil
	}
	if !write(func() error { w.WriteHeader(http.StatusOK); return nil }) {
		return
	}

	tick := time.NewTicker(h.heartbeat)
	defer tick.Stop()
	for {
		var ok bool
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			ok = write(func() error {
				_, err := io.WriteString(w, ": hb\n\n")
				return err
			})
		case ev, open := <-ch:
			ok = open && write(func() error {
				_, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, ev.data)
				return err
			})
		}
		if !ok {
			return
		}
	}
}
