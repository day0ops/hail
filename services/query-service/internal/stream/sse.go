// Package stream serves the live read side over HTTP: Server-Sent Events
// streams of snapshot-then-deltas plus JSON snapshot equivalents.
package stream

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/query-service/internal/projection"
)

// DefaultHeartbeat is how often an idle stream emits a comment line so
// proxies keep the connection open.
const DefaultHeartbeat = 15 * time.Second

// Source is the projection surface the handlers need.
type Source interface {
	SubscribeRider(riderID string) (projection.RiderView, <-chan projection.Change, func())
	SubscribeOps() (projection.OpsView, <-chan projection.Change, func())
	RiderView(riderID string) projection.RiderView
	OpsView() projection.OpsView
}

// Handler serves /me/stream, /me/trip, /ops/stream and /ops/snapshot from
// src, with heartbeat as the idle comment interval. Rider identity comes
// from x-rider-id; the gateway enforces ops access, so /ops/* checks no role.
func Handler(src Source, heartbeat time.Duration) http.Handler {
	h := &handler{src: src, heartbeat: heartbeat}
	mux := http.NewServeMux()
	mux.HandleFunc("/me/stream", httpx.AllowMethod(http.MethodGet, h.riderStream))
	mux.HandleFunc("/me/trip", httpx.AllowMethod(http.MethodGet, h.riderTrip))
	mux.HandleFunc("/ops/stream", httpx.AllowMethod(http.MethodGet, h.opsStream))
	mux.HandleFunc("/ops/snapshot", httpx.AllowMethod(http.MethodGet, h.opsSnapshot))
	return mux
}

type handler struct {
	src       Source
	heartbeat time.Duration
}

// positionEvent is the wire form of a position delta; Removed marks a driver
// dropped from the map.
type positionEvent struct {
	DriverID string              `json:"driverId"`
	Position *sim.DriverPosition `json:"position,omitempty"`
	Removed  bool                `json:"removed,omitempty"`
}

func riderID(w http.ResponseWriter, r *http.Request) (string, bool) {
	rid, ok := httpx.RiderFrom(r)
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthenticated", "x-rider-id header required")
	}
	return rid.ID, ok
}

func (h *handler) riderTrip(w http.ResponseWriter, r *http.Request) {
	if id, ok := riderID(w, r); ok {
		httpx.WriteJSON(w, http.StatusOK, h.src.RiderView(id))
	}
}

func (h *handler) opsSnapshot(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, h.src.OpsView())
}

func (h *handler) riderStream(w http.ResponseWriter, r *http.Request) {
	id, ok := riderID(w, r)
	if !ok {
		return
	}
	view, ch, cancel := h.src.SubscribeRider(id)
	defer cancel()
	h.serve(w, r, view, ch)
}

func (h *handler) opsStream(w http.ResponseWriter, r *http.Request) {
	view, ch, cancel := h.src.SubscribeOps()
	defer cancel()
	h.serve(w, r, view, ch)
}

// serve writes snapshot, then every change, with heartbeats. It
// returns when the client goes away or the projection drops the subscriber.
func (h *handler) serve(w http.ResponseWriter, r *http.Request, snapshot any, ch <-chan projection.Change) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		httpx.WriteError(w, http.StatusInternalServerError, "internal", "streaming unsupported")
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)

	send := func(event string, v any) bool {
		data, err := json.Marshal(v)
		if err != nil {
			log.Printf("query: marshal %s event: %v", event, err)
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !send("snapshot", snapshot) {
		return
	}

	tick := time.NewTicker(h.heartbeat)
	defer tick.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
			if _, err := io.WriteString(w, ": hb\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case c, ok := <-ch:
			if !ok {
				return
			}
			var sent bool
			if c.Trip != nil {
				sent = send("trip", c.Trip)
			} else {
				sent = send("position", positionEvent{DriverID: c.DriverID, Position: c.Position, Removed: c.Removed})
			}
			if !sent {
				return
			}
		}
	}
}
