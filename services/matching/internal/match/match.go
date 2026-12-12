// Package match is matching's pure dispatch logic: given a
// snapshot of driver candidates and the pickup, choose the driver the v1 or
// v2 handler should assign. It has no I/O so it is exhaustively unit
// testable; the handler supplies the candidate snapshot (driver_positions)
// and the held/exclude sets (driver_assignments and the request body).
package match

import (
	"sort"
	"time"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/sim"
)

// StaleAfter is how old a driver_positions entry can be before it's skipped
// as stale: a driver-simulator that stopped writing (crash, pause) must not
// keep looking like a live candidate forever.
const StaleAfter = 30 * time.Second

// shortlistSize is how many nearest candidates v2's Shortlist returns, for
// the handler to rank by OSRM duration.
const shortlistSize = 5

// Candidate is one driver eligible for matching: its id and its last known
// position (driver_positions).
type Candidate struct {
	DriverID string
	Position sim.DriverPosition
}

// eligible filters candidates down to idle, fresh (not stale as of now),
// unheld and unexcluded drivers, the common precondition for both v1 and v2.
func eligible(candidates []Candidate, held, exclude map[string]bool, now time.Time) []Candidate {
	out := make([]Candidate, 0, len(candidates))
	for _, c := range candidates {
		if c.Position.Status != sim.StatusIdle {
			continue
		}
		if now.Sub(c.Position.UpdatedAt) > StaleAfter {
			continue
		}
		if held[c.DriverID] || exclude[c.DriverID] {
			continue
		}
		out = append(out, c)
	}
	return out
}

func distanceTo(pickup events.Place, c Candidate) float64 {
	return geo.HaversineMeters(pickup, events.Place{Lat: c.Position.Lat, Lng: c.Position.Lng})
}

// byDistance sorts candidates by ascending haversine distance to pickup.
func byDistance(candidates []Candidate, pickup events.Place) {
	sort.Slice(candidates, func(i, j int) bool {
		return distanceTo(pickup, candidates[i]) < distanceTo(pickup, candidates[j])
	})
}

// Shortlist returns the up-to-shortlistSize nearest eligible candidates to
// pickup, nearest first. The v2 handler ranks this shortlist by OSRM
// duration; Pick uses it as v2's haversine-only fallback.
func Shortlist(candidates []Candidate, held, exclude map[string]bool, pickup events.Place, now time.Time) []Candidate {
	elig := eligible(candidates, held, exclude, now)
	byDistance(elig, pickup)
	if len(elig) > shortlistSize {
		elig = elig[:shortlistSize]
	}
	return elig
}

// Pick chooses the candidate matching should assign for version ("v1" or
// "v2"), or reports false if no eligible candidate exists. v1 takes the
// single nearest candidate by haversine distance. v2 takes the nearest of
// Shortlist's up-to-5 candidates: a pure haversine fallback, since v2's real
// ranking (OSRM duration) needs the OSRM client the handler holds, not
// available to this pure function.
func Pick(candidates []Candidate, held, exclude map[string]bool, pickup events.Place, version string, now time.Time) (Candidate, bool) {
	switch version {
	case "v2":
		shortlist := Shortlist(candidates, held, exclude, pickup, now)
		if len(shortlist) == 0 {
			return Candidate{}, false
		}
		return shortlist[0], true
	default:
		elig := eligible(candidates, held, exclude, now)
		if len(elig) == 0 {
			return Candidate{}, false
		}
		byDistance(elig, pickup)
		return elig[0], true
	}
}
