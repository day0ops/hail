package events

import "time"

// Event types carried in Envelope.Type. These are the only event types
// appended to the RIDES stream.
const (
	RideRequested   = "RideRequested"
	DriverAssigned  = "DriverAssigned"
	DriverArrived   = "DriverArrived"
	TripStarted     = "TripStarted"
	TripCompleted   = "TripCompleted"
	RideCancelled   = "RideCancelled"
	NoDriverFound   = "NoDriverFound"
	PaymentCaptured = "PaymentCaptured"
	PaymentFailed   = "PaymentFailed"
)

// Place is a named point, used for both pickup and dropoff locations.
type Place struct {
	Lat   float64 `json:"lat"`
	Lng   float64 `json:"lng"`
	Label string  `json:"label"`
}

// DriverProfile is the rider-facing description of an assigned driver,
// copied from driver_positions onto DriverAssigned and into every trip
// summary so downstream consumers never need to look the driver up.
type DriverProfile struct {
	Name   string  `json:"name"`
	Rating float64 `json:"rating"`
	Car    string  `json:"car"`
	Color  string  `json:"color"`
	Plate  string  `json:"plate"`
}

// TripSummary is carried on every terminal trip event (TripCompleted,
// RideCancelled, NoDriverFound) so a consumer never needs to replay the
// whole aggregate to learn what happened.
type TripSummary struct {
	RiderID        string         `json:"riderId"`
	RiderTier      string         `json:"riderTier"`
	Guest          bool           `json:"guest"`
	Pickup         Place          `json:"pickup"`
	Dropoff        Place          `json:"dropoff"`
	FareCents      int64          `json:"fareCents"`
	Currency       string         `json:"currency"`
	PricingVersion string         `json:"pricingVersion"`
	DriverID       string         `json:"driverId"`
	Driver         *DriverProfile `json:"driver,omitempty"`
	RequestedAt    *time.Time     `json:"requestedAt,omitempty"`
	AssignedAt     *time.Time     `json:"assignedAt,omitempty"`
	StartedAt      *time.Time     `json:"startedAt,omitempty"`
	EndedAt        *time.Time     `json:"endedAt,omitempty"`
	DistanceMeters int64          `json:"distanceMeters"`
}

// RideRequestedData is the RideRequested payload. Guest is the gateway's
// guest claim; events written before it existed decode as false.
type RideRequestedData struct {
	RiderID        string `json:"riderId"`
	RiderTier      string `json:"riderTier"`
	Guest          bool   `json:"guest"`
	Pickup         Place  `json:"pickup"`
	Dropoff        Place  `json:"dropoff"`
	FareCents      int64  `json:"fareCents"`
	Currency       string `json:"currency"`
	PricingVersion string `json:"pricingVersion"`
}

// DriverAssignedData is the DriverAssigned payload. Driver is copied from
// driver_positions at assignment time.
type DriverAssignedData struct {
	DriverID   string        `json:"driverId"`
	Driver     DriverProfile `json:"driver"`
	EtaSeconds int           `json:"etaSeconds"`
}

// TripCompletedData is the TripCompleted payload.
type TripCompletedData struct {
	Summary         TripSummary `json:"summary"`
	DistanceMeters  int64       `json:"distanceMeters"`
	DurationSeconds int64       `json:"durationSeconds"`
}

// RideCancelledData is the RideCancelled payload. By identifies who
// cancelled the ride (e.g. "rider").
type RideCancelledData struct {
	Summary TripSummary `json:"summary"`
	By      string      `json:"by"`
}

// NoDriverFoundData is the NoDriverFound payload, appended when dispatch
// gives up after the no-candidate deadline.
type NoDriverFoundData struct {
	Summary TripSummary `json:"summary"`
}

// PaymentCapturedData is the PaymentCaptured payload, appended to
// payments.<tripId>.
type PaymentCapturedData struct {
	AmountCents int64  `json:"amountCents"`
	Currency    string `json:"currency"`
	ProviderRef string `json:"providerRef"`
}

// PaymentFailedData is the PaymentFailed payload, appended to
// payments.<tripId>.
type PaymentFailedData struct {
	Reason string `json:"reason"`
}
