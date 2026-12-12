package match_test

import (
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/matching/internal/match"
)

var pickup = events.Place{Lat: 37.7749, Lng: -122.4194, Label: "Pickup"}

func idleCandidate(id string, lat, lng float64, now time.Time) match.Candidate {
	return match.Candidate{
		DriverID: id,
		Position: sim.DriverPosition{
			Lat: lat, Lng: lng,
			Status:    sim.StatusIdle,
			UpdatedAt: now,
		},
	}
}

func TestPick_V1_ReturnsNearest(t *testing.T) {
	now := time.Now()
	candidates := []match.Candidate{
		idleCandidate("far", 37.80, -122.45, now),
		idleCandidate("near", 37.7750, -122.4195, now),
		idleCandidate("mid", 37.79, -122.43, now),
	}

	got, ok := match.Pick(candidates, nil, nil, pickup, "v1", now)
	if !ok {
		t.Fatal("Pick: ok = false, want true")
	}
	if got.DriverID != "near" {
		t.Errorf("DriverID = %q, want %q", got.DriverID, "near")
	}
}

func TestPick_SkipsHeldAndExcluded(t *testing.T) {
	now := time.Now()
	candidates := []match.Candidate{
		idleCandidate("held", 37.7750, -122.4195, now),     // nearest, but held
		idleCandidate("excluded", 37.7751, -122.4195, now), // 2nd nearest, but excluded
		idleCandidate("free", 37.79, -122.43, now),
	}
	held := map[string]bool{"held": true}
	exclude := map[string]bool{"excluded": true}

	got, ok := match.Pick(candidates, held, exclude, pickup, "v1", now)
	if !ok {
		t.Fatal("Pick: ok = false, want true")
	}
	if got.DriverID != "free" {
		t.Errorf("DriverID = %q, want %q", got.DriverID, "free")
	}
}

func TestPick_SkipsNonIdleAndStale(t *testing.T) {
	now := time.Now()
	ontrip := idleCandidate("ontrip", 37.7750, -122.4195, now)
	ontrip.Position.Status = sim.StatusOntrip
	stale := idleCandidate("stale", 37.7751, -122.4195, now.Add(-match.StaleAfter-time.Second))
	fresh := idleCandidate("fresh", 37.79, -122.43, now)

	got, ok := match.Pick([]match.Candidate{ontrip, stale, fresh}, nil, nil, pickup, "v1", now)
	if !ok {
		t.Fatal("Pick: ok = false, want true")
	}
	if got.DriverID != "fresh" {
		t.Errorf("DriverID = %q, want %q", got.DriverID, "fresh")
	}
}

func TestPick_EmptySet_ReturnsNone(t *testing.T) {
	now := time.Now()
	_, ok := match.Pick(nil, nil, nil, pickup, "v1", now)
	if ok {
		t.Fatal("Pick: ok = true, want false for an empty candidate set")
	}
}

func TestPick_EmptyAfterFiltering_ReturnsNone(t *testing.T) {
	now := time.Now()
	candidates := []match.Candidate{idleCandidate("only", 37.7750, -122.4195, now)}
	held := map[string]bool{"only": true}

	_, ok := match.Pick(candidates, held, nil, pickup, "v1", now)
	if ok {
		t.Fatal("Pick: ok = true, want false when every candidate is held")
	}
}

func TestShortlist_ReturnsUpToFiveNearest(t *testing.T) {
	now := time.Now()
	var candidates []match.Candidate
	for i := 0; i < 8; i++ {
		lat := 37.7749 + float64(i)*0.01
		candidates = append(candidates, idleCandidate(string(rune('a'+i)), lat, -122.4194, now))
	}

	got := match.Shortlist(candidates, nil, nil, pickup, now)
	if len(got) != 5 {
		t.Fatalf("len(Shortlist) = %d, want 5", len(got))
	}
	// Nearest first: candidate "a" (i=0) is exactly at pickup's latitude.
	if got[0].DriverID != "a" {
		t.Errorf("got[0].DriverID = %q, want %q", got[0].DriverID, "a")
	}
}

func TestPick_V2_ReturnsNearestOfShortlist(t *testing.T) {
	now := time.Now()
	candidates := []match.Candidate{
		idleCandidate("near", 37.7750, -122.4195, now),
		idleCandidate("far", 37.85, -122.45, now),
	}

	got, ok := match.Pick(candidates, nil, nil, pickup, "v2", now)
	if !ok {
		t.Fatal("Pick: ok = false, want true")
	}
	if got.DriverID != "near" {
		t.Errorf("DriverID = %q, want %q", got.DriverID, "near")
	}
}
