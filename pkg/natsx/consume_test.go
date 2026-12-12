package natsx_test

import (
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/natsx"
)

// TestBackoff checks the capped exponential redelivery delay, including the
// clamp for a missing delivery count and a shift that would overflow.
func TestBackoff(t *testing.T) {
	cases := map[int]time.Duration{
		0:   time.Second,
		1:   time.Second,
		2:   2 * time.Second,
		3:   4 * time.Second,
		4:   5 * time.Second,
		100: 5 * time.Second,
	}
	for attempt, want := range cases {
		if got := natsx.Backoff(attempt); got != want {
			t.Errorf("Backoff(%d) = %v, want %v", attempt, got, want)
		}
	}
}

// TestTripsDurableConfig checks the durable consumer settings dispatch and
// payment rely on: every trips.* event from the start, explicit acks,
// unlimited redelivery, and room for a full worker pool.
func TestTripsDurableConfig(t *testing.T) {
	cfg := natsx.TripsDurableConfig("dispatch")
	if cfg.Durable != "dispatch" || len(cfg.FilterSubjects) != 1 || cfg.FilterSubjects[0] != "trips.*" {
		t.Errorf("name/filter = %q/%v, want dispatch/[trips.*]", cfg.Durable, cfg.FilterSubjects)
	}
	if cfg.MaxDeliver != -1 {
		t.Errorf("MaxDeliver = %d, want -1", cfg.MaxDeliver)
	}
	if cfg.AckWait != natsx.DurableAckWait || natsx.StepTimeout >= cfg.AckWait {
		t.Errorf("AckWait = %v, StepTimeout = %v, want StepTimeout below AckWait", cfg.AckWait, natsx.StepTimeout)
	}
	if cfg.MaxAckPending < 32 {
		t.Errorf("MaxAckPending = %d, want at least a 32-worker pool", cfg.MaxAckPending)
	}
}
