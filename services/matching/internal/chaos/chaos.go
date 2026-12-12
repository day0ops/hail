// Package chaos is matching's resilience-scenario fault injector: an
// admin-only toggle, settable at runtime without a redeploy, that
// makes /match fail or stall so the mesh's retry and outlier-ejection
// mechanisms have something real to react to.
package chaos

import (
	"net/http"
	"sync/atomic"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
)

// Mode values accepted by Switch.Set and the admin POST /chaos body.
const (
	ModeOff   = "off"
	ModeFail  = "fail"
	ModeStall = "stall"
)

// stallDuration is how long Middleware sleeps in ModeStall before returning
// 503, long enough to trip the resilience scenario's per-try timeout.
const stallDuration = 5 * time.Second

// Switch holds the current chaos mode, read by every /match request and set
// by the admin endpoint. The zero value is ModeOff.
type Switch struct {
	mode atomic.Value // string
}

// Set changes the current mode. mode must be ModeOff, ModeFail or
// ModeStall; an unrecognized mode is rejected by the admin handler before it
// reaches Set.
func (s *Switch) Set(mode string) {
	s.mode.Store(mode)
}

// Mode returns the current mode, ModeOff if none has been set yet.
func (s *Switch) Mode() string {
	m, _ := s.mode.Load().(string)
	if m == "" {
		return ModeOff
	}
	return m
}

// Middleware wraps h so ModeFail returns 503 immediately and ModeStall
// sleeps stallDuration (respecting the request's context) before returning
// 503; ModeOff passes the request through unchanged. It wraps only /match,
// never the health/readiness/metrics endpoints, so a stalled toggle doesn't
// make the pod look unready.
func (s *Switch) Middleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch s.Mode() {
		case ModeFail:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case ModeStall:
			select {
			case <-time.After(stallDuration):
				w.WriteHeader(http.StatusServiceUnavailable)
			case <-r.Context().Done():
				// Client gave up (or the mesh's per-try timeout fired)
				// before the stall finished; nothing left to write to.
			}
			return
		default:
			h.ServeHTTP(w, r)
		}
	})
}

// setRequest is the admin POST /chaos request body.
type setRequest struct {
	Mode string `json:"mode"`
}

// AdminHandler returns the admin server's POST /chaos handler, which sets
// s's mode after validating it against ModeOff/ModeFail/ModeStall.
func (s *Switch) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/chaos", httpx.AllowMethod(http.MethodPost, func(w http.ResponseWriter, r *http.Request) {
		var req setRequest
		if err := httpx.ReadJSON(r, &req); err != nil {
			httpx.WriteBodyError(w, err)
			return
		}

		switch req.Mode {
		case ModeOff, ModeFail, ModeStall:
			s.Set(req.Mode)
			w.WriteHeader(http.StatusOK)
		default:
			httpx.WriteError(w, http.StatusBadRequest, "invalid_mode", "mode must be off, fail or stall")
		}
	}))
	return mux
}
