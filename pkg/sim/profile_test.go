package sim

import "testing"

func TestProfilesDeterministic(t *testing.T) {
	for i := range 200 {
		p := ProfileFor(i)
		if p != ProfileFor(i) {
			t.Fatalf("profile %d not deterministic", i)
		}
		if p.Rating < 4.6 || p.Rating > 5.0 || p.Name == "" || p.Car == "" || p.Color == "" || p.Plate == "" {
			t.Fatalf("profile %d = %+v", i, p)
		}
	}
}
