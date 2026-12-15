// Package chaos is matching's resilience-scenario fault injector: an
// admin-only toggle, settable at runtime without a redeploy, that
// makes /match fail or stall so the mesh's retry and outlier-ejection
// mechanisms have something real to react to.
package chaos

import (
	"math/rand/v2"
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
	// ModeMixed fails or stalls each request independently, 50/50: some
	// calls fail fast and some hang, as a sick replica does.
	ModeMixed = "mixed"
)

// stallDuration is how long Middleware sleeps in ModeStall before returning
// 503, long enough to trip the resilience scenario's per-try timeout.
const stallDuration = 5 * time.Second

// Switch holds the current chaos mode, read by every /match request and set
// by the admin endpoint. The zero value is ModeOff.
type Switch struct {
	mode atomic.Value // string
}

// Set changes the current mode. mode must be one of the Mode constants; an
// unrecognized mode is rejected by the admin handler before it reaches Set.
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

// Middleware wraps h so ModeFail returns 503 immediately, ModeStall sleeps
// stallDuration (respecting the request's context) before returning 503,
// and ModeMixed does one or the other at random per request; ModeOff
// passes the request through unchanged. It wraps only /match, never the
// health/readiness/metrics endpoints, so a stalled toggle doesn't make the
// pod look unready.
func (s *Switch) Middleware(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mode := s.Mode()
		if mode == ModeMixed {
			mode = ModeFail
			if rand.IntN(2) == 0 {
				mode = ModeStall
			}
		}
		switch mode {
		case ModeFail:
			w.WriteHeader(http.StatusServiceUnavailable)
		case ModeStall:
			select {
			case <-time.After(stallDuration):
				w.WriteHeader(http.StatusServiceUnavailable)
			case <-r.Context().Done():
				// Client gave up (or the mesh's per-try timeout fired)
				// before the stall finished; nothing left to write to.
			}
		default:
			h.ServeHTTP(w, r)
		}
	})
}

// modeBody is the admin /chaos request and response body.
type modeBody struct {
	Mode string `json:"mode"`
}

// AdminHandler returns the admin server's handler: POST /chaos sets s's
// mode after validating it, and GET /chaos reports it.
func (s *Switch) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /chaos", func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, modeBody{Mode: s.Mode()})
	})
	mux.HandleFunc("POST /chaos", func(w http.ResponseWriter, r *http.Request) {
		var req modeBody
		if err := httpx.ReadJSON(r, &req); err != nil {
			httpx.WriteBodyError(w, err)
			return
		}

		switch req.Mode {
		case ModeOff, ModeFail, ModeStall, ModeMixed:
			s.Set(req.Mode)
			w.WriteHeader(http.StatusOK)
		default:
			httpx.WriteError(w, http.StatusBadRequest, "invalid_mode", "mode must be off, fail, stall or mixed")
		}
	})
	return mux
}
