// Package api is the trip-service command API: it loads a trip aggregate on
// demand, validates each rider, dispatch or driver-simulator command against
// it, and appends the resulting event with optimistic concurrency, managing
// the active_rides and driver_assignments KV reservations around that
// append. trip-service is the only writer of trip events.
package api

import (
	"errors"
	"net/http"
	"regexp"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/kv"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/trip-service/internal/pricing"
	"github.com/day0ops/hail/services/trip-service/internal/quote"
)

// idPattern is the shape trip-service accepts for a client-minted tripId, a
// driverId or a riderId: each becomes a NATS subject token or KV key, so
// anything outside this set is rejected before it ever reaches NATS.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// validID reports whether id is safe to use as a NATS subject token and KV
// key.
func validID(id string) bool {
	return idPattern.MatchString(id)
}

// ErrTripNotFound is returned when a command targets a trip whose stream has
// no events yet (Version 0), mapped to 404 trip_not_found. trip.ErrNotOwner
// (cancel by a non-owner) maps to the same 404: a non-owner learns nothing
// about whether the trip exists or what state it's in.
var ErrTripNotFound = errors.New("api: trip not found")

// Server is the trip-service command API's dependencies, all injectable so
// tests can wire a real NATS connection (pkg/testutil.StartNATS) alongside
// an httptest fake pricing service.
type Server struct {
	// Store reads and appends a trip aggregate's events on the RIDES stream.
	Store *natsx.Store
	// ActiveRides backs the active_rides KV bucket: one active ride per
	// rider.
	ActiveRides *kv.Reservations
	// DriverAssignments backs the driver_assignments KV bucket: one trip per
	// driver.
	DriverAssignments *kv.Reservations
	// Positions is the driver_positions KV bucket, read for the driver
	// profile copied onto DriverAssigned.
	Positions jetstream.KeyValue
	// Fleet is the in-memory driver_positions copy quotes read their
	// pickup ETA from. A nil Fleet omits the ETA.
	Fleet *Fleet
	// Signer signs quotes and verifies the quote token presented at booking.
	Signer *quote.Signer
	// Pricing calls the pricing service for a quote's fare.
	Pricing *pricing.Client
	// Now returns the current time; tests can override it for determinism.
	Now func() time.Time
	// JS publishes OPS telemetry (ops.quote).
	JS jetstream.JetStream
}

// Handler returns the trip-service HTTP API on root-relative paths, since
// the gateway strips its /api/trips prefix. Routes are registered path-only
// so httpx.AllowMethod answers a wrong method with a JSON 405.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/quotes", postOnly(s.handleQuote))
	mux.HandleFunc("/rides", postOnly(s.handleBook))
	mux.HandleFunc("/rides/{id}/cancel", postOnly(s.handleCancel))
	mux.HandleFunc("/rides/{id}/assign", postOnly(s.handleAssign))
	mux.HandleFunc("/rides/{id}/no-driver", postOnly(s.handleNoDriver))
	mux.HandleFunc("/rides/{id}/arrive", postOnly(s.handleArrive))
	mux.HandleFunc("/rides/{id}/start", postOnly(s.handleStart))
	mux.HandleFunc("/rides/{id}/complete", postOnly(s.handleComplete))
	return mux
}

func postOnly(h http.HandlerFunc) http.HandlerFunc {
	return httpx.AllowMethod(http.MethodPost, h)
}
