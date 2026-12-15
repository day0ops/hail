// Package fare computes the fare for a trip, in whole cents, under the v1
// and v2 pricing formulas the pricing service's two deployed versions use.
// The two formulas are deliberately different so the mesh canary and
// identity-routing scenarios have a visible fare split to demonstrate.
package fare

import (
	"errors"
	"fmt"
	"math"
)

// v1 pricing: base fare plus a per-kilometer rate, with a minimum fare.
const (
	v1BaseCents    = 250
	v1CentsPerKM   = 180
	v1MinimumCents = 700
)

// v2 pricing: a "surge-aware" demo formula, priced higher than v1 at every
// distance so the two versions visibly differ in the canary/identity-routing
// scenarios.
const (
	v2BaseCents    = 300
	v2CentsPerKM   = 215
	v2MinimumCents = 800
)

// ErrUnknownVersion is returned by Compute for any version other than "v1"
// or "v2".
var ErrUnknownVersion = errors.New("fare: unknown pricing version")

// Compute returns the fare, in whole cents, for a trip of distanceM meters
// under version's pricing formula. It returns ErrUnknownVersion for any
// version other than "v1" or "v2", so a caller can't silently fall back to
// the wrong formula.
func Compute(version string, distanceM float64) (int64, error) {
	km := distanceM / 1000

	var base, perKM, minimum float64
	switch version {
	case "v1":
		base, perKM, minimum = v1BaseCents, v1CentsPerKM, v1MinimumCents
	case "v2":
		base, perKM, minimum = v2BaseCents, v2CentsPerKM, v2MinimumCents
	default:
		return 0, fmt.Errorf("%w: %q", ErrUnknownVersion, version)
	}

	cents := math.Round(base + perKM*km)
	if cents < minimum {
		cents = minimum
	}
	return int64(cents), nil
}
