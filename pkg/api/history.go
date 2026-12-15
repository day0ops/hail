package api

import (
	"time"

	"github.com/day0ops/hail/pkg/events"
)

// HistoryDriver is the driver of a past ride. Unlike a live trip's driver
// it carries no rating.
type HistoryDriver struct {
	Name  string `json:"name"`
	Car   string `json:"car"`
	Color string `json:"color"`
	Plate string `json:"plate"`
}

// HistoryRide is one finished trip in a rider's history. Status is
// "completed", "cancelled" or "no_driver"; PaymentStatus is "pending",
// "paid", "failed" or "none". Driver is absent when none was assigned and
// ProviderRef until a payment is captured.
type HistoryRide struct {
	TripID          string         `json:"tripId"`
	Status          string         `json:"status"`
	Pickup          events.Place   `json:"pickup"`
	Dropoff         events.Place   `json:"dropoff"`
	RequestedAt     time.Time      `json:"requestedAt"`
	StartedAt       *time.Time     `json:"startedAt,omitempty"`
	EndedAt         time.Time      `json:"endedAt"`
	DurationSeconds int64          `json:"durationSeconds"`
	DistanceMeters  int64          `json:"distanceMeters"`
	FareCents       int64          `json:"fareCents"`
	Currency        string         `json:"currency"`
	PricingVersion  string         `json:"pricingVersion"`
	Driver          *HistoryDriver `json:"driver,omitempty"`
	PaymentStatus   string         `json:"paymentStatus"`
	ProviderRef     string         `json:"providerRef,omitempty"`
}

// HistoryPage is history-service's GET /rides response. NextCursor is
// absent on the last page.
type HistoryPage struct {
	Rides      []HistoryRide `json:"rides"`
	NextCursor string        `json:"nextCursor,omitempty"`
}

// HistoryDeleted is the response of history-service's admin deletes.
type HistoryDeleted struct {
	Deleted int64 `json:"deleted"`
}
