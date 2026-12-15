package api

import (
	"time"

	"github.com/day0ops/hail/pkg/events"
)

// QuoteRequest is the body of trip-service's POST /quotes.
type QuoteRequest struct {
	Pickup  events.Place `json:"pickup"`
	Dropoff events.Place `json:"dropoff"`
}

// QuoteResponse is trip-service's POST /quotes response. QuoteToken binds
// the quoted fare to the rider and is presented back when booking.
// ExpiresInSeconds is the same deadline relative to the response, so a
// client whose clock is skewed from the server's can still time a refresh.
// PickupEtaSeconds estimates how soon the nearest idle driver could reach
// the pickup, and is omitted when no idle driver is known.
type QuoteResponse struct {
	QuoteToken       string    `json:"quoteToken"`
	FareCents        int64     `json:"fareCents"`
	Currency         string    `json:"currency"`
	PricingVersion   string    `json:"pricingVersion"`
	ExpiresAt        time.Time `json:"expiresAt"`
	ExpiresInSeconds int       `json:"expiresInSeconds"`
	PickupEtaSeconds *int      `json:"pickupEtaSeconds,omitempty"`
}

// BookRequest is the body of trip-service's POST /rides. TripID is minted by
// the client, so a resubmitted booking is idempotent.
type BookRequest struct {
	TripID     string `json:"tripId"`
	QuoteToken string `json:"quoteToken"`
}

// AssignRequest is the body of trip-service's POST /rides/{id}/assign.
type AssignRequest struct {
	DriverID   string `json:"driverId"`
	EtaSeconds int    `json:"etaSeconds"`
}

// CompleteRequest is the body of trip-service's POST /rides/{id}/complete.
type CompleteRequest struct {
	DistanceMeters  int64 `json:"distanceMeters"`
	DurationSeconds int64 `json:"durationSeconds"`
}
