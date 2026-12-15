package fare

import (
	"errors"
	"testing"
)

// TestComputeV1V2Differ checks that v1 and v2 differ by at least 10% for a
// 3 km trip, the visible split the canary and identity-routing scenarios
// demonstrate.
func TestComputeV1V2Differ(t *testing.T) {
	const distanceM = 3000

	v1, err := Compute("v1", distanceM)
	if err != nil {
		t.Fatalf("Compute(v1): %v", err)
	}
	v2, err := Compute("v2", distanceM)
	if err != nil {
		t.Fatalf("Compute(v2): %v", err)
	}

	diff := float64(v2-v1) / float64(v1)
	if diff < 0.10 {
		t.Errorf("v2 = %d, v1 = %d, diff = %.2f%%, want at least 10%%", v2, v1, diff*100)
	}
}

// TestComputeV1 checks the v1 formula: base 250 + 180/km, minimum 700.
func TestComputeV1(t *testing.T) {
	cases := []struct {
		name      string
		distanceM float64
		want      int64
	}{
		{"short trip hits the minimum", 100, 700},
		{"3km trip", 3000, 250 + 180*3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Compute("v1", c.distanceM)
			if err != nil {
				t.Fatalf("Compute: %v", err)
			}
			if got != c.want {
				t.Errorf("Compute(v1, %v) = %d, want %d", c.distanceM, got, c.want)
			}
		})
	}
}

// TestComputeV2 checks the v2 formula: base 300 + 215/km, minimum 800.
func TestComputeV2(t *testing.T) {
	cases := []struct {
		name      string
		distanceM float64
		want      int64
	}{
		{"short trip hits the minimum", 100, 800},
		{"3km trip", 3000, 300 + 215*3},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := Compute("v2", c.distanceM)
			if err != nil {
				t.Fatalf("Compute: %v", err)
			}
			if got != c.want {
				t.Errorf("Compute(v2, %v) = %d, want %d", c.distanceM, got, c.want)
			}
		})
	}
}

// TestComputeUnknownVersion checks that an unrecognized version is rejected
// instead of silently falling back to v1 or v2.
func TestComputeUnknownVersion(t *testing.T) {
	if _, err := Compute("v3", 1000); !errors.Is(err, ErrUnknownVersion) {
		t.Errorf("Compute(v3) error = %v, want ErrUnknownVersion", err)
	}
}
