// Package api serves join's HTTP API: guest join, refresh and self-delete
// plus the ops-only join code on the public port, and deleting every guest
// and rotating the code on an admin port that no route exposes.
package api

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/join/internal/guests"
)

// Guests is the part of guests.Service the API uses.
type Guests interface {
	Join(ctx context.Context, code, clientIP string) (api.GuestTokens, error)
	Refresh(ctx context.Context, refreshToken string) (api.GuestTokens, error)
	Count(ctx context.Context) (int, error)
	End(ctx context.Context) (int, error)
	DeleteGuest(ctx context.Context, id string) error
}

// Codes reads and rotates the join code.
type Codes interface {
	Get(ctx context.Context) (string, error)
	Rotate(ctx context.Context) (string, error)
}

// API serves the join endpoints.
type API struct {
	Guests Guests
	Codes  Codes
	// PublicURL is the origin the join link points at.
	PublicURL string
	// Cap is the guest cap, reported with the code.
	Cap int
}

// PublicHandler serves POST / (join), POST /refresh, DELETE /me (a guest
// deleting itself), and the ops-only GET /code and POST /code/rotate, whose
// role check is the gateway's.
func (a *API) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{$}", a.join)
	mux.HandleFunc("POST /refresh", a.refresh)
	mux.HandleFunc("DELETE /me", a.deleteMe)
	mux.HandleFunc("GET /code", a.code)
	mux.HandleFunc("POST /code/rotate", a.rotate)
	return mux
}

// AdminHandler serves DELETE /guests, which deletes every guest and its
// history, and POST /code/rotate, for ops-api's end session.
func (a *API) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /guests", a.deleteGuests)
	mux.HandleFunc("POST /code/rotate", a.rotate)
	return mux
}

func (a *API) join(w http.ResponseWriter, r *http.Request) {
	var req api.JoinRequest
	if err := httpx.ReadJSON(r, &req); err != nil || req.Code == "" {
		invalidRequest(w, "body must be {\"code\": \"...\"}")
		return
	}
	tok, err := a.Guests.Join(r.Context(), req.Code, clientIP(r))
	var limited *guests.RateLimitedError
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, tok)
	case errors.Is(err, guests.ErrInvalidCode):
		httpx.WriteError(w, http.StatusForbidden, "invalid_code", "the join code is not valid")
	case errors.Is(err, guests.ErrCapReached):
		httpx.WriteError(w, http.StatusConflict, "guest_cap_reached", "the session is full")
	case errors.As(err, &limited):
		w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(limited.RetryAfter.Seconds()))))
		httpx.WriteError(w, http.StatusTooManyRequests, "rate_limited", "too many joins, retry shortly")
	default:
		internal(w, err)
	}
}

// clientIP is the address kgateway saw the request come from: the last
// X-Forwarded-For entry, which kgateway appends (the waypoint appends none),
// so a client of the gateway cannot forge it. Without one it is the peer
// address.
//
// In-mesh callers could forge X-Forwarded-For; that is out of scope, since in
// the open state NATS exposes the join code anyway.
func clientIP(r *http.Request) string {
	if xff := r.Header.Values("X-Forwarded-For"); len(xff) > 0 {
		last := xff[len(xff)-1]
		last = last[strings.LastIndexByte(last, ',')+1:]
		if ip, err := netip.ParseAddr(strings.TrimSpace(last)); err == nil {
			return ip.Unmap().String()
		}
	}
	if ap, err := netip.ParseAddrPort(r.RemoteAddr); err == nil {
		return ap.Addr().Unmap().String()
	}
	return r.RemoteAddr
}

func (a *API) refresh(w http.ResponseWriter, r *http.Request) {
	var req api.RefreshRequest
	if err := httpx.ReadJSON(r, &req); err != nil || req.RefreshToken == "" {
		invalidRequest(w, "body must be {\"refreshToken\": \"...\"}")
		return
	}
	tok, err := a.Guests.Refresh(r.Context(), req.RefreshToken)
	switch {
	case err == nil:
		httpx.WriteJSON(w, http.StatusOK, tok)
	case errors.Is(err, guests.ErrSessionEnded):
		httpx.WriteError(w, http.StatusUnauthorized, "session_ended", "your guest session has ended")
	default:
		internal(w, err)
	}
}

// deleteMe deletes the calling guest, identified by the gateway's rider
// headers from its token.
func (a *API) deleteMe(w http.ResponseWriter, r *http.Request) {
	rider, ok := httpx.RiderFrom(r)
	if !ok {
		httpx.WriteError(w, http.StatusUnauthorized, "unauthenticated", "missing rider identity")
		return
	}
	if r.Header.Get(httpx.RiderGuestHeader) != "true" {
		notGuest(w)
		return
	}
	err := a.Guests.DeleteGuest(r.Context(), rider.ID)
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, guests.ErrNotGuest):
		notGuest(w)
	default:
		internal(w, err)
	}
}

func notGuest(w http.ResponseWriter) {
	httpx.WriteError(w, http.StatusForbidden, "not_guest", "only a guest can delete itself")
}

func (a *API) code(w http.ResponseWriter, r *http.Request) {
	c, err := a.Codes.Get(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	a.writeCode(w, r, c)
}

func (a *API) rotate(w http.ResponseWriter, r *http.Request) {
	c, err := a.Codes.Rotate(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	a.writeCode(w, r, c)
}

func (a *API) writeCode(w http.ResponseWriter, r *http.Request, c string) {
	n, err := a.Guests.Count(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.JoinCode{
		Code:    c,
		JoinURL: a.PublicURL + "/join?" + url.Values{"code": {c}}.Encode(),
		Guests:  n,
		Cap:     a.Cap,
	})
}

func (a *API) deleteGuests(w http.ResponseWriter, r *http.Request) {
	n, err := a.Guests.End(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.GuestsDeleted{Deleted: n})
}

func invalidRequest(w http.ResponseWriter, msg string) {
	httpx.WriteError(w, http.StatusBadRequest, "invalid_request", msg)
}

// internal logs err, which by construction never carries a secret or
// token, and answers 500.
func internal(w http.ResponseWriter, err error) {
	log.Printf("join: %v", err)
	httpx.WriteError(w, http.StatusInternalServerError, "internal", "internal error")
}
