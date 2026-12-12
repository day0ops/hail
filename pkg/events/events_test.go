package events_test

import (
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
)

// uuidV4Pattern matches a canonical, lowercase, RFC 4122 version-4 UUID.
var uuidV4Pattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// roundTrip builds an envelope for typ/data, marshals and unmarshals it as
// JSON, and decodes the payload back into T, failing the test on any error.
func roundTrip[T any](t *testing.T, typ string, data T) T {
	t.Helper()
	env, err := events.New("t1", 1, typ, data, time.Now())
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	var decoded events.Envelope
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal envelope: %v", err)
	}

	got, err := events.Decode[T](decoded)
	if err != nil {
		t.Fatalf("Decode: %v", err)
	}
	return got
}

func TestEnvelopeJSONTags(t *testing.T) {
	env, err := events.New("trip-1", 2, events.RideRequested, events.RideRequestedData{}, time.Now())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	raw, err := json.Marshal(env)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	for _, key := range []string{"id", "type", "aggregateId", "version", "occurredAt", "data"} {
		if _, ok := m[key]; !ok {
			t.Errorf("envelope JSON missing key %q: %s", key, raw)
		}
	}
}

func TestNewOccurredAtIsUTC(t *testing.T) {
	loc := time.FixedZone("test", 2*60*60)
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, loc)
	env, err := events.New("t1", 1, events.RideRequested, events.RideRequestedData{}, now)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if env.OccurredAt.Location() != time.UTC {
		t.Errorf("OccurredAt location = %v, want UTC", env.OccurredAt.Location())
	}
	if !env.OccurredAt.Equal(now) {
		t.Errorf("OccurredAt = %v, want %v", env.OccurredAt, now)
	}
}

func TestNewGeneratesUniqueIDs(t *testing.T) {
	a, err := events.New("t1", 1, events.RideRequested, events.RideRequestedData{}, time.Now())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	b, err := events.New("t1", 2, events.RideRequested, events.RideRequestedData{}, time.Now())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if a.ID == "" || a.ID == b.ID {
		t.Errorf("expected distinct non-empty ids, got %q and %q", a.ID, b.ID)
	}
	if !uuidV4Pattern.MatchString(a.ID) {
		t.Errorf("ID %q does not match UUIDv4 pattern %s", a.ID, uuidV4Pattern)
	}
}

func TestMsgID(t *testing.T) {
	env, err := events.New("t1", 3, events.DriverAssigned, events.DriverAssignedData{}, time.Now())
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	if got, want := events.MsgID(env), "t1-DriverAssigned-3"; got != want {
		t.Errorf("MsgID = %q, want %q", got, want)
	}
}

func TestPayloadRoundTrips(t *testing.T) {
	place := events.Place{Lat: 37.7955, Lng: -122.3937, Label: "Ferry Building"}
	driver := events.DriverProfile{Name: "Alex", Rating: 4.9, Car: "Prius", Color: "blue", Plate: "7ABC123"}
	ts := time.Now().UTC().Truncate(time.Second)
	summary := events.TripSummary{
		RiderID: "r1", RiderTier: "gold", Pickup: place, Dropoff: place,
		FareCents: 1234, Currency: "USD", PricingVersion: "v1",
		DriverID: "d1", Driver: &driver,
		RequestedAt: &ts, AssignedAt: &ts, StartedAt: &ts, EndedAt: &ts,
		DistanceMeters: 5000,
	}

	rideRequested := events.RideRequestedData{
		RiderID: "r1", RiderTier: "gold", Pickup: place, Dropoff: place,
		FareCents: 1234, Currency: "USD", PricingVersion: "v1",
	}
	if got := roundTrip(t, events.RideRequested, rideRequested); got != rideRequested {
		t.Errorf("RideRequestedData round trip = %+v, want %+v", got, rideRequested)
	}

	driverAssigned := events.DriverAssignedData{DriverID: "d1", Driver: driver, EtaSeconds: 120}
	if got := roundTrip(t, events.DriverAssigned, driverAssigned); got != driverAssigned {
		t.Errorf("DriverAssignedData round trip = %+v, want %+v", got, driverAssigned)
	}

	_ = roundTrip(t, events.DriverArrived, struct{}{})
	_ = roundTrip(t, events.TripStarted, struct{}{})

	tripCompleted := events.TripCompletedData{Summary: summary, DistanceMeters: 5000, DurationSeconds: 600}
	got := roundTrip(t, events.TripCompleted, tripCompleted)
	if got.DistanceMeters != tripCompleted.DistanceMeters || got.DurationSeconds != tripCompleted.DurationSeconds {
		t.Errorf("TripCompletedData round trip = %+v, want %+v", got, tripCompleted)
	}
	if got.Summary.RiderID != summary.RiderID || got.Summary.Driver == nil || got.Summary.Driver.Name != driver.Name {
		t.Errorf("TripCompletedData summary round trip = %+v, want %+v", got.Summary, summary)
	}

	rideCancelled := events.RideCancelledData{Summary: summary, By: "rider"}
	gotCancelled := roundTrip(t, events.RideCancelled, rideCancelled)
	if gotCancelled.By != rideCancelled.By || gotCancelled.Summary.RiderID != summary.RiderID {
		t.Errorf("RideCancelledData round trip = %+v, want %+v", gotCancelled, rideCancelled)
	}

	noDriverFound := events.NoDriverFoundData{Summary: summary}
	gotNoDriver := roundTrip(t, events.NoDriverFound, noDriverFound)
	if gotNoDriver.Summary.RiderID != summary.RiderID {
		t.Errorf("NoDriverFoundData round trip = %+v, want %+v", gotNoDriver, noDriverFound)
	}

	paymentCaptured := events.PaymentCapturedData{AmountCents: 1234, Currency: "USD", ProviderRef: "ref-1"}
	if got := roundTrip(t, events.PaymentCaptured, paymentCaptured); got != paymentCaptured {
		t.Errorf("PaymentCapturedData round trip = %+v, want %+v", got, paymentCaptured)
	}

	paymentFailed := events.PaymentFailedData{Reason: "card_declined"}
	if got := roundTrip(t, events.PaymentFailed, paymentFailed); got != paymentFailed {
		t.Errorf("PaymentFailedData round trip = %+v, want %+v", got, paymentFailed)
	}
}
