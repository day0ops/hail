package main

import "testing"

func TestParseSize(t *testing.T) {
	cases := map[string]int64{"0": 0, "512": 512, "64Ki": 64 << 10, "512Mi": 512 << 20, "1Gi": 1 << 30}
	for in, want := range cases {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v, want %d", in, got, err, want)
		}
	}
	for _, in := range []string{"", "Gi", "-1", "1Ti", "x"} {
		if _, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) succeeded, want error", in)
		}
	}
}
