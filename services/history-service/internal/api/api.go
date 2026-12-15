// Package api serves history-service's HTTP API: a rider-scoped history on
// the public port, and deletes on an admin port that no route exposes.
package api

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/history-service/internal/store"
)

const (
	defaultLimit = 20
	maxLimit     = 50
)

// Store is the part of store.Store the API uses.
type Store interface {
	List(ctx context.Context, riderID string, before *store.Cursor, limit int) ([]store.Ride, *store.Cursor, error)
	Get(ctx context.Context, riderID, tripID string) (store.Ride, error)
	DeleteRider(ctx context.Context, riderID string) (int64, error)
	DeleteGuests(ctx context.Context) (int64, error)
	Ping(ctx context.Context) error
}

// DBHealth is the GET /db body when the database answers.
type DBHealth struct {
	OK bool `json:"ok"`
}

// API serves the history endpoints over a Store.
type API struct {
	Store Store
}

// PublicHandler serves GET /rides and GET /rides/{id}, scoped to the rider
// in the gateway's x-rider-id header. A non-integer limit is 400
// invalid_limit; other values are clamped to 1..50.
func (a *API) PublicHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /rides", a.list)
	mux.HandleFunc("GET /rides/{id}", a.get)
	return mux
}

// AdminHandler serves the internal deletes, DELETE /riders/{riderId} and
// DELETE /guest-rides, and GET /db, ops-api's database health check.
func (a *API) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("DELETE /riders/{riderId}", a.deleteRider)
	mux.HandleFunc("DELETE /guest-rides", a.deleteGuests)
	mux.HandleFunc("GET /db", a.db)
	return mux
}

func (a *API) list(w http.ResponseWriter, r *http.Request) {
	rider, ok := httpx.RiderFrom(r)
	if !ok {
		unauthenticated(w)
		return
	}
	limit, err := parseLimit(r.URL.Query().Get("limit"))
	if err != nil {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_limit", "limit must be an integer")
		return
	}
	var before *store.Cursor
	if raw := r.URL.Query().Get("cursor"); raw != "" {
		c, err := decodeCursor(raw)
		if err != nil {
			httpx.WriteError(w, http.StatusBadRequest, "invalid_cursor", "cursor is not valid")
			return
		}
		before = &c
	}
	rides, next, err := a.Store.List(r.Context(), rider.ID, before, limit)
	if err != nil {
		internal(w, err)
		return
	}
	page := api.HistoryPage{Rides: make([]api.HistoryRide, len(rides))}
	for i, ride := range rides {
		page.Rides[i] = toAPI(ride)
	}
	if next != nil {
		page.NextCursor = encodeCursor(*next)
	}
	httpx.WriteJSON(w, http.StatusOK, page)
}

func (a *API) get(w http.ResponseWriter, r *http.Request) {
	rider, ok := httpx.RiderFrom(r)
	if !ok {
		unauthenticated(w)
		return
	}
	ride, err := a.Store.Get(r.Context(), rider.ID, r.PathValue("id"))
	if errors.Is(err, store.ErrNotFound) {
		httpx.WriteError(w, http.StatusNotFound, "not_found", "ride not found")
		return
	}
	if err != nil {
		internal(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, toAPI(ride))
}

func (a *API) deleteRider(w http.ResponseWriter, r *http.Request) {
	n, err := a.Store.DeleteRider(r.Context(), r.PathValue("riderId"))
	if err != nil {
		internal(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.HistoryDeleted{Deleted: n})
}

func (a *API) deleteGuests(w http.ResponseWriter, r *http.Request) {
	n, err := a.Store.DeleteGuests(r.Context())
	if err != nil {
		internal(w, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, api.HistoryDeleted{Deleted: n})
}

func (a *API) db(w http.ResponseWriter, r *http.Request) {
	if err := a.Store.Ping(r.Context()); err != nil {
		log.Printf("history: %v", err)
		httpx.WriteError(w, http.StatusServiceUnavailable, "db_unavailable", "the database is not answering")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, DBHealth{OK: true})
}

// parseLimit returns the page size for raw, clamped to 1..maxLimit.
func parseLimit(raw string) (int, error) {
	if raw == "" {
		return defaultLimit, nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return 0, err
	}
	return min(max(n, 1), maxLimit), nil
}

type cursorJSON struct {
	EndedAt time.Time `json:"e"`
	TripID  string    `json:"t"`
}

func encodeCursor(c store.Cursor) string {
	b, _ := json.Marshal(cursorJSON{EndedAt: c.EndedAt, TripID: c.TripID})
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(s string) (store.Cursor, error) {
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return store.Cursor{}, err
	}
	var c cursorJSON
	if err := json.Unmarshal(b, &c); err != nil {
		return store.Cursor{}, err
	}
	if c.TripID == "" || c.EndedAt.IsZero() {
		return store.Cursor{}, errors.New("incomplete cursor")
	}
	return store.Cursor{EndedAt: c.EndedAt, TripID: c.TripID}, nil
}

func toAPI(r store.Ride) api.HistoryRide {
	out := api.HistoryRide{
		TripID:          r.TripID,
		Status:          r.Status,
		Pickup:          r.Pickup,
		Dropoff:         r.Dropoff,
		RequestedAt:     r.RequestedAt,
		StartedAt:       r.StartedAt,
		EndedAt:         r.EndedAt,
		DurationSeconds: r.DurationSeconds,
		DistanceMeters:  r.DistanceMeters,
		FareCents:       r.FareCents,
		Currency:        r.Currency,
		PricingVersion:  r.PricingVersion,
		PaymentStatus:   r.PaymentStatus,
		ProviderRef:     r.ProviderRef,
	}
	if d := r.Driver; d != nil {
		out.Driver = &api.HistoryDriver{Name: d.Name, Car: d.Car, Color: d.Color, Plate: d.Plate}
	}
	return out
}

func unauthenticated(w http.ResponseWriter) {
	httpx.WriteError(w, http.StatusUnauthorized, "unauthenticated", "missing rider identity")
}

func internal(w http.ResponseWriter, err error) {
	log.Printf("history: %v", err)
	httpx.WriteError(w, http.StatusInternalServerError, "internal", "internal error")
}
