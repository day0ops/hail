package sim

import "testing"

func TestLegSpeedClamps(t *testing.T) {
	for _, c := range []struct {
		dist, want float64
	}{
		{1000, MaxSpeed}, // 50 m/s over 20 s, clamped down
		{40, MinSpeed},   // 2 m/s over 20 s, clamped up
		{400, 20},
	} {
		if got := LegSpeed(c.dist, PickupTarget); got != c.want {
			t.Errorf("LegSpeed(%v, %s) = %v, want %v", c.dist, PickupTarget, got, c.want)
		}
	}
}
