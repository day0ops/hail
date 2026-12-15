// Package api serves join's HTTP API: guest join and refresh plus the
// ops-only join code on the public port, and deleting every guest on an
// admin port that no route exposes.
package api

import (
	"context"
	"errors"
	"log"
	"math"
	"net/http"
	"net/url"
	"strconv"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/join/internal/guests"
)

// Guests is the part of guests.Service the API uses.
type Guests interface {
	Join(ctx context.Context, code string) (api.GuestTokens, error)
	Refresh(ctx context.Context, refreshToken string) (api.GuestTokens, error)
	Count(ctx context.Context) (int, error)
	End(ctx context.Context) (int, error)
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

// PublicHandler serves POST / (join), POST /refresh, and the ops-only
// GET /code and POST /code/rotate, whose role check is the gateway's.
func (a *API) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /{$}", a.join)
	mux.HandleFunc("POST /refresh", a.refresh)
	mux.HandleFunc("GET /code", a.code)
	mux.HandleFunc("POST /code/rotate", a.rotate)
	return mux
}

// AdminHandler serves DELETE /guests, which deletes every guest and its
// history.
func (a *API) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /guests", a.deleteGuests)
	return mux
}

func (a *API) join(w http.ResponseWriter, r *http.Request) {
	var req api.JoinRequest
	if err := httpx.ReadJSON(r, &req); err != nil || req.Code == "" {
		invalidRequest(w, "body must be {\"code\": \"...\"}")
		return
	}
	tok, err := a.Guests.Join(r.Context(), req.Code)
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
