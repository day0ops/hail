package main

import (
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/natsx"
)

func TestMatchTimeout(t *testing.T) {
	for _, tc := range []struct {
		env     string
		want    time.Duration
		wantErr bool
	}{
		{env: "", want: 15 * time.Second},
		{env: "12s", want: 12 * time.Second},
		{env: "soon", wantErr: true},
		{env: "0s", wantErr: true},
		{env: natsx.StepTimeout.String(), wantErr: true},
	} {
		got, err := matchTimeout(func(string) string { return tc.env })
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("MATCH_TIMEOUT=%q: got (%v, %v), want (%v, err=%v)", tc.env, got, err, tc.want, tc.wantErr)
		}
	}
}
