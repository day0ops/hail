package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	contract "github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/kv"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/trip-service/internal/pricing"
	"github.com/day0ops/hail/services/trip-service/internal/quote"
	"github.com/day0ops/hail/services/trip-service/internal/trip"
)

// quoteExpiry is how long a quote token stays bookable.
const quoteExpiry = 2 * time.Minute

// opsQuoteSubject is the OPS telemetry subject a quote's outcome is
// published to, best-effort.
const opsQuoteSubject = "ops.quote"

// releaseTimeout bounds work run on detachedTimeout: long enough for a
// single KV or JetStream round trip, short enough that a stuck NATS
// connection doesn't hang a handler indefinitely.
const releaseTimeout = 5 * time.Second

// detachedTimeout returns a context carrying releaseTimeout but none of
// ctx's cancellation, for a compensating release or cleanup that must still
// run after the inbound request is cancelled or times out: an unreleased
// reservation is a leak that takeover can't heal (a Version-0 holder is
// never terminal), and the 30-minute KV TTL is only the last resort.
func detachedTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
}

// errorResponse extends httpx.ErrorBody with the current trip state, for the
// 409s whose caller needs it to decide what to do next.
type errorResponse struct {
	httpx.ErrorBody
	Trip *trip.Trip `json:"trip,omitempty"`
}

func writeError(w http.ResponseWriter, status int, code, msg string) {
	httpx.WriteError(w, status, code, msg)
}

func writeErrorWithTrip(w http.ResponseWriter, status int, code, msg string, t trip.Trip) {
	httpx.WriteJSON(w, status, errorResponse{ErrorBody: httpx.ErrorBody{Error: httpx.Error{Code: code, Message: msg}}, Trip: &t})
}

// riderFrom reads the caller's rider identity, writing 401 when it is
// missing and 400 when the id can't be a KV key, and reports whether the
// handler should go on.
func riderFrom(w http.ResponseWriter, r *http.Request) (httpx.Rider, bool) {
	rider, ok := httpx.RiderFrom(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthenticated", "x-rider-id header required")
		return httpx.Rider{}, false
	}
	if !validID(rider.ID) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid rider id")
		return httpx.Rider{}, false
	}
	return rider, true
}

// guestFrom reads x-rider-guest, writing 400 when it is neither "true" nor
// "false", and reports whether the handler should go on. An absent header
// means a non-guest: the gateway always sets it, so only direct callers omit it.
func guestFrom(w http.ResponseWriter, r *http.Request) (guest, ok bool) {
	switch v := r.Header.Get(httpx.RiderGuestHeader); v {
	case "", "false":
		return false, true
	case "true":
		return true, true
	default:
		writeError(w, http.StatusBadRequest, "invalid_identity", "x-rider-guest must be true or false")
		return false, false
	}
}

// opsQuoteEvent is the ops.quote telemetry payload.
type opsQuoteEvent struct {
	Version string `json:"version"`
	Tier    string `json:"tier"`
}

// handleQuote serves POST /quotes: it calls pricing and returns a signed
// quote token binding the fare the rider saw to riderID, so booking presents
// back exactly what was quoted, plus a pickup ETA computed locally from
// Fleet so a slow matching never slows a quote.
func (s *Server) handleQuote(w http.ResponseWriter, r *http.Request) {
	rider, ok := riderFrom(w, r)
	if !ok {
		return
	}
	tier := rider.Tier
	if tier == "" {
		tier = "standard"
	}
	rider.Tier = tier

	var body contract.QuoteRequest
	if err := httpx.ReadJSON(r, &body); err != nil {
		httpx.WriteBodyError(w, err)
		return
	}

	ctx := r.Context()
	fareCents, currency, version, err := s.Pricing.Quote(ctx, rider, body.Pickup, body.Dropoff)
	switch {
	case errors.Is(err, pricing.ErrOutsideServiceArea):
		writeError(w, http.StatusBadRequest, "outside_service_area", "pickup and dropoff must both be inside the service area")
		return
	case err != nil:
		log.Printf("api: quote: pricing: %v", err)
		writeError(w, http.StatusBadGateway, "pricing_unavailable", "pricing service is unavailable")
		return
	}

	now := s.Now()
	expiresAt := now.Add(quoteExpiry)
	token, err := s.Signer.Sign(quote.Claims{
		RiderID:        rider.ID,
		RiderTier:      tier,
		Pickup:         body.Pickup,
		Dropoff:        body.Dropoff,
		FareCents:      fareCents,
		Currency:       currency,
		PricingVersion: version,
		ExpiresAt:      expiresAt,
	})
	if err != nil {
		log.Printf("api: quote: sign: %v", err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to sign quote")
		return
	}

	// Best-effort and off the response path: the console's live split
	// tolerates a dropped sample, but a quote shouldn't wait on telemetry.
	go func() {
		pctx, cancel := detachedTimeout(ctx)
		defer cancel()
		if err := natsx.Publish(pctx, s.JS, opsQuoteSubject, opsQuoteEvent{Version: version, Tier: tier}); err != nil {
			log.Printf("api: quote: publish %s: %v", opsQuoteSubject, err)
		}
	}()

	resp := contract.QuoteResponse{
		QuoteToken:       token,
		FareCents:        fareCents,
		Currency:         currency,
		PricingVersion:   version,
		ExpiresAt:        expiresAt,
		ExpiresInSeconds: int(quoteExpiry / time.Second),
	}
	if eta, ok := s.Fleet.PickupETA(body.Pickup, now); ok {
		resp.PickupEtaSeconds = &eta
	}
	httpx.WriteJSON(w, http.StatusOK, resp)
}

// handleBook serves POST /rides: verify the quote, reserve
// active_rides/<riderId>, then append RideRequested at expected sequence 0.
func (s *Server) handleBook(w http.ResponseWriter, r *http.Request) {
	rider, ok := riderFrom(w, r)
	if !ok {
		return
	}
	guest, ok := guestFrom(w, r)
	if !ok {
		return
	}

	var body contract.BookRequest
	if err := httpx.ReadJSON(r, &body); err != nil {
		httpx.WriteBodyError(w, err)
		return
	}
	if !validID(body.TripID) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid trip id")
		return
	}

	ctx := r.Context()
	now := s.Now()

	claims, err := s.Signer.Verify(body.QuoteToken, now)
	switch {
	case errors.Is(err, quote.ErrExpired):
		writeError(w, http.StatusBadRequest, "expired_quote", "quote has expired")
		return
	case errors.Is(err, quote.ErrInvalid):
		writeError(w, http.StatusBadRequest, "invalid_quote", "quote token is invalid")
		return
	case err != nil:
		log.Printf("api: book %s: verify quote: %v", body.TripID, err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to verify quote")
		return
	}
	if claims.RiderID != rider.ID {
		writeError(w, http.StatusForbidden, "quote_rider_mismatch", "quote was issued to a different rider")
		return
	}

	if err := s.reserveOrTakeover(ctx, s.ActiveRides, rider.ID, body.TripID); err != nil {
		var held *kv.HeldError
		if errors.As(err, &held) {
			holder := s.loadTripBestEffort(ctx, held.Holder)
			// A holder with no events (Version 0) has nothing meaningful to
			// show; the 409 alone still conveys the conflict.
			if holder != nil && holder.Version > 0 {
				writeErrorWithTrip(w, http.StatusConflict, "ride_active", "rider already has an active ride", *holder)
				return
			}
			writeError(w, http.StatusConflict, "ride_active", "rider already has an active ride")
			return
		}
		log.Printf("api: book %s: reserve active ride: %v", body.TripID, err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to reserve ride")
		return
	}

	subject := natsx.TripSubject(body.TripID)
	data := events.RideRequestedData{
		RiderID:        rider.ID,
		RiderTier:      claims.RiderTier,
		Guest:          guest,
		Pickup:         claims.Pickup,
		Dropoff:        claims.Dropoff,
		FareCents:      claims.FareCents,
		Currency:       claims.Currency,
		PricingVersion: claims.PricingVersion,
	}
	e := trip.Request(body.TripID, data, now)

	if _, err := s.Store.Append(ctx, subject, 0, e); err != nil {
		if errors.Is(err, natsx.ErrConflict) {
			// Another call (or this request's own retry) already created
			// the trip at sequence 0: reload and re-validate once. The
			// same rider means an idempotent double submit; a
			// different rider means this tripId collided with someone
			// else's, which this reservation must not be left holding.
			existing, loadErr := s.loadTrip(ctx, subject)
			if loadErr != nil {
				log.Printf("api: book %s: reload after conflict: %v", body.TripID, loadErr)
				writeError(w, http.StatusInternalServerError, "internal", "failed to book ride")
				return
			}
			if existing.RiderID == rider.ID {
				// Heals a crash between a prior append and its release: if
				// this trip is already terminal, its reservations should
				// never have survived to be seen here.
				s.releaseIfTerminal(ctx, existing)
				httpx.WriteJSON(w, http.StatusOK, existing)
				return
			}
			rctx, cancel := detachedTimeout(ctx)
			defer cancel()
			if relErr := s.ActiveRides.Release(rctx, rider.ID, body.TripID); relErr != nil {
				log.Printf("api: book %s: release active ride after trip conflict: %v", body.TripID, relErr)
			}
			writeError(w, http.StatusConflict, "trip_conflict", "trip id already used by another rider")
			return
		}

		// A non-conflict append failure (e.g. a timeout) doesn't tell us
		// whether the write actually landed: reload before releasing, and
		// release only if it didn't (still Version 0).
		log.Printf("api: book %s: append: %v", body.TripID, err)
		rctx, cancel := detachedTimeout(ctx)
		defer cancel()
		reloaded, reloadErr := s.loadTrip(rctx, subject)
		if reloadErr != nil {
			log.Printf("api: book %s: reload after append failure: %v", body.TripID, reloadErr)
			writeError(w, http.StatusInternalServerError, "internal", "failed to book ride")
			return
		}
		if reloaded.Version == 0 {
			if relErr := s.ActiveRides.Release(rctx, rider.ID, body.TripID); relErr != nil {
				log.Printf("api: book %s: release active ride after append failure: %v", body.TripID, relErr)
			}
			writeError(w, http.StatusInternalServerError, "internal", "failed to book ride")
			return
		}
		if reloaded.RiderID != rider.ID {
			// Mirrors the conflict branch above: the write landed, but for a
			// different rider's identical tripId, not this request's.
			if relErr := s.ActiveRides.Release(rctx, rider.ID, body.TripID); relErr != nil {
				log.Printf("api: book %s: release active ride after trip conflict: %v", body.TripID, relErr)
			}
			writeError(w, http.StatusConflict, "trip_conflict", "trip id already used by another rider")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, reloaded)
		return
	}

	booked, err := trip.Fold([]events.Envelope{e})
	if err != nil {
		log.Printf("api: book %s: fold: %v", body.TripID, err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to book ride")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, booked)
}

// handleCancel serves POST /rides/{id}/cancel: a rider may cancel
// their own trip before InProgress.
func (s *Server) handleCancel(w http.ResponseWriter, r *http.Request) {
	rider, ok := riderFrom(w, r)
	if !ok {
		return
	}
	id := r.PathValue("id")
	if !validID(id) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid trip id")
		return
	}

	now := s.Now()
	t, _, err := s.decideAndAppend(r.Context(), natsx.TripSubject(id), func(cur trip.Trip) (events.Envelope, error) {
		return cur.Cancel("rider", rider.ID, now)
	})
	if s.writeDecisionError(w, "cancel", id, "cancel not allowed from current state", t, err) {
		return
	}

	s.releaseIfTerminal(r.Context(), t)
	httpx.WriteJSON(w, http.StatusOK, t)
}

// handleNoDriver serves POST /rides/{id}/no-driver: dispatch's
// terminal call once the no-candidate deadline passes.
func (s *Server) handleNoDriver(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid trip id")
		return
	}

	now := s.Now()
	t, _, err := s.decideAndAppend(r.Context(), natsx.TripSubject(id), func(cur trip.Trip) (events.Envelope, error) {
		return cur.NoDriver(now)
	})
	if s.writeDecisionError(w, "no-driver", id, "no-driver not allowed from current state", t, err) {
		return
	}

	s.releaseIfTerminal(r.Context(), t)
	httpx.WriteJSON(w, http.StatusOK, t)
}

// handleArrive serves POST /rides/{id}/arrive: driver-simulator's
// DriverAssigned -> DriverArrived transition.
func (s *Server) handleArrive(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid trip id")
		return
	}

	now := s.Now()
	t, _, err := s.decideAndAppend(r.Context(), natsx.TripSubject(id), func(cur trip.Trip) (events.Envelope, error) {
		return cur.Arrive(now)
	})
	if s.writeDecisionError(w, "arrive", id, "arrive not allowed from current state", t, err) {
		return
	}

	httpx.WriteJSON(w, http.StatusOK, t)
}

// handleStart serves POST /rides/{id}/start: driver-simulator's
// DriverArrived -> InProgress transition.
func (s *Server) handleStart(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid trip id")
		return
	}

	now := s.Now()
	t, _, err := s.decideAndAppend(r.Context(), natsx.TripSubject(id), func(cur trip.Trip) (events.Envelope, error) {
		return cur.Start(now)
	})
	if s.writeDecisionError(w, "start", id, "start not allowed from current state", t, err) {
		return
	}

	httpx.WriteJSON(w, http.StatusOK, t)
}

// handleComplete serves POST /rides/{id}/complete: driver-simulator's
// InProgress -> Completed transition, a terminal event.
func (s *Server) handleComplete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid trip id")
		return
	}

	var body contract.CompleteRequest
	if err := httpx.ReadJSON(r, &body); err != nil {
		httpx.WriteBodyError(w, err)
		return
	}
	if body.DistanceMeters < 0 || body.DurationSeconds < 0 {
		writeError(w, http.StatusBadRequest, "invalid_body", "distanceMeters and durationSeconds must be >= 0")
		return
	}

	now := s.Now()
	t, _, err := s.decideAndAppend(r.Context(), natsx.TripSubject(id), func(cur trip.Trip) (events.Envelope, error) {
		return cur.Complete(body.DistanceMeters, body.DurationSeconds, now)
	})
	if s.writeDecisionError(w, "complete", id, "complete not allowed from current state", t, err) {
		return
	}

	s.releaseIfTerminal(r.Context(), t)
	httpx.WriteJSON(w, http.StatusOK, t)
}

// handleAssign serves POST /rides/{id}/assign: validate the
// transition, read the driver's profile, reserve driver_assignments, then
// append, in that order, releasing the reservation if any step after it
// fails.
func (s *Server) handleAssign(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !validID(id) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid trip id")
		return
	}

	var body contract.AssignRequest
	if err := httpx.ReadJSON(r, &body); err != nil {
		httpx.WriteBodyError(w, err)
		return
	}
	if !validID(body.DriverID) {
		writeError(w, http.StatusBadRequest, "invalid_id", "invalid driver id")
		return
	}
	if body.EtaSeconds < 0 {
		writeError(w, http.StatusBadRequest, "invalid_body", "etaSeconds must be >= 0")
		return
	}

	ctx := r.Context()
	now := s.Now()
	subject := natsx.TripSubject(id)

	evs, lastSeq, err := s.Store.Load(ctx, subject)
	if err != nil {
		log.Printf("api: assign %s: load: %v", id, err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to load trip")
		return
	}
	t, err := trip.Fold(evs)
	if err != nil {
		log.Printf("api: assign %s: fold: %v", id, err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to load trip")
		return
	}
	if t.Version == 0 {
		writeError(w, http.StatusNotFound, "trip_not_found", "trip not found")
		return
	}

	// Validate the transition before touching driver_positions or the
	// reservation. Assign's early checks (already assigned to this driver,
	// or an invalid source state) depend only on t.State and t.DriverID, so
	// a placeholder profile is enough to get the right decision here.
	if _, err := t.Assign(body.DriverID, events.DriverProfile{}, body.EtaSeconds, now); err != nil {
		switch {
		case errors.Is(err, trip.ErrAlreadyApplied):
			httpx.WriteJSON(w, http.StatusOK, t)
		case errors.Is(err, trip.ErrInvalidTransition):
			writeErrorWithTrip(w, http.StatusConflict, "invalid_transition", "assign not allowed from current state", t)
		default:
			log.Printf("api: assign %s: validate: %v", id, err)
			writeError(w, http.StatusInternalServerError, "internal", "failed to validate assignment")
		}
		return
	}

	profile, err := s.driverProfile(ctx, body.DriverID)
	if errors.Is(err, jetstream.ErrKeyNotFound) {
		writeError(w, http.StatusConflict, "driver_unavailable", "driver has no known position")
		return
	}
	if err != nil {
		log.Printf("api: assign %s: driver profile: %v", id, err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to read driver profile")
		return
	}

	if err := s.reserveOrTakeover(ctx, s.DriverAssignments, body.DriverID, id); err != nil {
		var held *kv.HeldError
		if errors.As(err, &held) {
			writeErrorWithTrip(w, http.StatusConflict, "driver_busy", "driver already assigned to another trip", t)
			return
		}
		log.Printf("api: assign %s: reserve driver %s: %v", id, body.DriverID, err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to reserve driver")
		return
	}

	// releaseDriver undoes the reservation just taken above. Every
	// non-success exit from the loop below calls it, except where the trip
	// turns out to already be assigned to body.DriverID: that reservation
	// is this request's own, legitimately held.
	releaseDriver := func() {
		rctx, cancel := detachedTimeout(ctx)
		defer cancel()
		if relErr := s.DriverAssignments.Release(rctx, body.DriverID, id); relErr != nil {
			log.Printf("api: assign %s: release driver %s: %v", id, body.DriverID, relErr)
		}
	}

	// Append, re-deciding once on conflict against the driver
	// reservation already held above.
	for attempt := 0; attempt < 2; attempt++ {
		e, decErr := t.Assign(body.DriverID, profile, body.EtaSeconds, now)
		if decErr != nil {
			// A re-decision after conflict that is no longer assignable:
			// release the driver reservation unless t is still legitimately
			// held by this driver (assigned, and possibly progressed further
			// by another command, such as a concurrent arrive, without ever
			// going terminal).
			if !assignedToDriver(t, body.DriverID) {
				releaseDriver()
			}
			switch {
			case errors.Is(decErr, trip.ErrAlreadyApplied):
				httpx.WriteJSON(w, http.StatusOK, t)
			case errors.Is(decErr, trip.ErrInvalidTransition):
				writeErrorWithTrip(w, http.StatusConflict, "invalid_transition", "assign not allowed from current state", t)
			default:
				log.Printf("api: assign %s: re-decide: %v", id, decErr)
				writeError(w, http.StatusInternalServerError, "internal", "failed to assign driver")
			}
			return
		}

		if _, appendErr := s.Store.Append(ctx, subject, lastSeq, e); appendErr != nil {
			if errors.Is(appendErr, natsx.ErrConflict) {
				newEvs, newLastSeq, loadErr := s.Store.Load(ctx, subject)
				if loadErr != nil {
					log.Printf("api: assign %s: reload after conflict: %v", id, loadErr)
					releaseDriver()
					writeError(w, http.StatusInternalServerError, "internal", "failed to assign driver")
					return
				}
				newT, foldErr := trip.Fold(newEvs)
				if foldErr != nil {
					log.Printf("api: assign %s: refold after conflict: %v", id, foldErr)
					releaseDriver()
					writeError(w, http.StatusInternalServerError, "internal", "failed to assign driver")
					return
				}
				evs, t, lastSeq = newEvs, newT, newLastSeq
				continue
			}

			// A non-conflict append failure doesn't tell us whether the
			// write actually landed: reload before releasing, and release
			// only if the trip didn't end up assigned to this driver. The
			// reload itself runs detached from ctx, since a cancelled or
			// timed-out ctx is exactly the kind of failure this is meant to
			// recover from.
			log.Printf("api: assign %s: append: %v", id, appendErr)
			rctx, cancel := detachedTimeout(ctx)
			defer cancel()
			reloaded, reloadErr := s.loadTrip(rctx, subject)
			if reloadErr != nil {
				log.Printf("api: assign %s: reload after append failure: %v", id, reloadErr)
				releaseDriver()
				writeError(w, http.StatusInternalServerError, "internal", "failed to assign driver")
				return
			}
			if assignedToDriver(reloaded, body.DriverID) {
				httpx.WriteJSON(w, http.StatusOK, reloaded)
				return
			}
			releaseDriver()
			writeError(w, http.StatusInternalServerError, "internal", "failed to assign driver")
			return
		}

		updated, foldErr := trip.Fold(append(evs, e))
		if foldErr != nil {
			// The append itself succeeded, so the trip really is assigned to
			// this driver now; releasing here would strand a legitimate
			// reservation, so only the fold failure is surfaced.
			log.Printf("api: assign %s: fold appended: %v", id, foldErr)
			writeError(w, http.StatusInternalServerError, "internal", "failed to assign driver")
			return
		}
		httpx.WriteJSON(w, http.StatusOK, updated)
		return
	}
	// The retry budget is spent: release unless the last reload already
	// shows this driver legitimately holding the trip (see assignedToDriver).
	if !assignedToDriver(t, body.DriverID) {
		releaseDriver()
	}
	writeError(w, http.StatusInternalServerError, "internal", "assign conflict persisted after retry")
}

// assignedToDriver reports whether t's driver reservation for driverID is
// still legitimately held: t.DriverID is driverID and t hasn't reached a
// terminal state. This holds all the way from DriverAssigned through
// DriverArrived and InProgress, not just at the instant of assignment, so a
// trip that progressed past DriverAssigned with this same driver is never
// mistaken for one that needs its driver_assignments key released.
func assignedToDriver(t trip.Trip, driverID string) bool {
	return t.DriverID == driverID && !t.State.Terminal()
}

// driverProfile reads driverId's profile from driver_positions, the source
// DriverAssigned copies it from.
func (s *Server) driverProfile(ctx context.Context, driverID string) (events.DriverProfile, error) {
	entry, err := s.Positions.Get(ctx, driverID)
	if err != nil {
		return events.DriverProfile{}, fmt.Errorf("api: read driver_positions/%s: %w", driverID, err)
	}
	var pos sim.DriverPosition
	if err := json.Unmarshal(entry.Value(), &pos); err != nil {
		return events.DriverProfile{}, fmt.Errorf("api: decode driver_positions/%s: %w", driverID, err)
	}
	return pos.Profile, nil
}

// reserveOrTakeover reserves key for tripID in res. A key still held by a
// terminal trip (a crash between its terminal append and the key delete) is
// taken over. Losing that takeover to a concurrent caller retries Reserve
// once, which is a no-op if the winner reserved this same tripID. A key held
// by a live trip is reported as *kv.HeldError.
func (s *Server) reserveOrTakeover(ctx context.Context, res *kv.Reservations, key, tripID string) error {
	err := res.Reserve(ctx, key, tripID)
	var held *kv.HeldError
	if !errors.As(err, &held) {
		return err
	}

	holder, foldErr := s.loadTrip(ctx, natsx.TripSubject(held.Holder))
	if foldErr != nil {
		return fmt.Errorf("api: load holder trip %s: %w", held.Holder, foldErr)
	}
	if !holder.State.Terminal() {
		return held
	}

	takeoverErr := res.Takeover(ctx, key, held.Holder, tripID)
	if takeoverErr == nil {
		return nil
	}
	var takeoverHeld *kv.HeldError
	if !errors.Is(takeoverErr, kv.ErrConflict) &&
		!errors.Is(takeoverErr, jetstream.ErrKeyNotFound) &&
		!errors.As(takeoverErr, &takeoverHeld) {
		return fmt.Errorf("api: takeover %s: %w", key, takeoverErr)
	}

	err = res.Reserve(ctx, key, tripID)
	if err == nil {
		return nil
	}
	var retriedHeld *kv.HeldError
	if errors.As(err, &retriedHeld) {
		return retriedHeld
	}
	return err
}

// releaseIfTerminal releases driver_assignments/<driverId> (if t ever had a
// driver) and active_rides/<riderId> once t has reached a terminal state,
// on a context detached from ctx's cancellation: a cancelled
// client or a mesh timeout must not abort this cleanup, since a Version-0
// holder is never terminal and so can't be healed by takeover. Release
// errors are logged, not failed: the 30-minute TTL is the remaining
// fallback, and running this on every terminal result (including an
// ErrAlreadyApplied repeat) heals a crash between a prior append and its
// release.
func (s *Server) releaseIfTerminal(ctx context.Context, t trip.Trip) {
	if !t.State.Terminal() {
		return
	}
	rctx, cancel := detachedTimeout(ctx)
	defer cancel()
	if t.DriverID != "" {
		if err := s.DriverAssignments.Release(rctx, t.DriverID, t.ID); err != nil {
			log.Printf("api: release driver_assignments/%s for trip %s: %v", t.DriverID, t.ID, err)
		}
	}
	if err := s.ActiveRides.Release(rctx, t.RiderID, t.ID); err != nil {
		log.Printf("api: release active_rides/%s for trip %s: %v", t.RiderID, t.ID, err)
	}
}

// loadTrip loads and folds the trip aggregate on subject.
func (s *Server) loadTrip(ctx context.Context, subject string) (trip.Trip, error) {
	evs, _, err := s.Store.Load(ctx, subject)
	if err != nil {
		return trip.Trip{}, fmt.Errorf("api: load %s: %w", subject, err)
	}
	t, err := trip.Fold(evs)
	if err != nil {
		return trip.Trip{}, fmt.Errorf("api: fold %s: %w", subject, err)
	}
	return t, nil
}

// loadTripBestEffort loads tripID's trip for an error response body,
// returning nil (rather than failing the request) if the load itself fails:
// the 409 this backs is still correct without it.
func (s *Server) loadTripBestEffort(ctx context.Context, tripID string) *trip.Trip {
	t, err := s.loadTrip(ctx, natsx.TripSubject(tripID))
	if err != nil {
		log.Printf("api: load holder trip %s for error response: %v", tripID, err)
		return nil
	}
	return &t
}

// decide is a trip aggregate decision (one of Trip's methods), closing over
// whatever extra data the command needs.
type decide func(trip.Trip) (events.Envelope, error)

// decideAndAppend loads subject, applies decide to the folded trip, and
// appends the resulting event with optimistic concurrency, reloading and
// re-deciding once on a conflict. applied is true only when this call wrote
// a new event; ErrAlreadyApplied, ErrInvalidTransition and ErrNotOwner all
// return applied=false with t folded as of the load that produced them, and
// ErrAlreadyApplied folds to nil error since repeating an applied transition
// is success (200 with the current state).
func (s *Server) decideAndAppend(ctx context.Context, subject string, decide decide) (t trip.Trip, applied bool, err error) {
	for attempt := 0; attempt < 2; attempt++ {
		evs, lastSeq, loadErr := s.Store.Load(ctx, subject)
		if loadErr != nil {
			return trip.Trip{}, false, fmt.Errorf("api: load %s: %w", subject, loadErr)
		}
		folded, foldErr := trip.Fold(evs)
		if foldErr != nil {
			return trip.Trip{}, false, fmt.Errorf("api: fold %s: %w", subject, foldErr)
		}
		if folded.Version == 0 {
			return trip.Trip{}, false, ErrTripNotFound
		}

		e, decErr := decide(folded)
		switch {
		case errors.Is(decErr, trip.ErrAlreadyApplied):
			return folded, false, nil
		case errors.Is(decErr, trip.ErrInvalidTransition), errors.Is(decErr, trip.ErrNotOwner):
			return folded, false, decErr
		case decErr != nil:
			return trip.Trip{}, false, fmt.Errorf("api: decide %s: %w", subject, decErr)
		}

		if _, appendErr := s.Store.Append(ctx, subject, lastSeq, e); appendErr != nil {
			if errors.Is(appendErr, natsx.ErrConflict) {
				continue
			}
			return trip.Trip{}, false, fmt.Errorf("api: append %s: %w", subject, appendErr)
		}

		updated, foldErr := trip.Fold(append(evs, e))
		if foldErr != nil {
			return trip.Trip{}, false, fmt.Errorf("api: fold appended %s: %w", subject, foldErr)
		}
		return updated, true, nil
	}
	return trip.Trip{}, false, fmt.Errorf("api: %s: conflict persisted after retry", subject)
}

// writeDecisionError maps decideAndAppend's error to an HTTP response and
// reports whether it wrote one (true means the caller should return without
// writing its own 200). t is only valid for the 409 invalid-transition case;
// other error cases write without it.
func (s *Server) writeDecisionError(w http.ResponseWriter, op, tripID, invalidMsg string, t trip.Trip, err error) bool {
	switch {
	case err == nil:
		return false
	case errors.Is(err, ErrTripNotFound), errors.Is(err, trip.ErrNotOwner):
		// A non-owner's cancel gets the same 404 as a trip that doesn't
		// exist: it learns nothing about the trip's state either way.
		writeError(w, http.StatusNotFound, "trip_not_found", "trip not found")
	case errors.Is(err, trip.ErrInvalidTransition):
		writeErrorWithTrip(w, http.StatusConflict, "invalid_transition", invalidMsg, t)
	default:
		log.Printf("api: %s %s: %v", op, tripID, err)
		writeError(w, http.StatusInternalServerError, "internal", "failed to "+op)
	}
	return true
}
