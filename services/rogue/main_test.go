package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/services/rogue/internal/probes"
)

// TestProbeHandler checks that POST /probes/{name} answers the probe's
// result, 404 for an unknown probe and 400 for a missing input.
func TestProbeHandler(t *testing.T) {
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer target.Close()
	h := handler(&probes.Prober{HTTP: http.DefaultClient, HistoryURL: target.URL, ExfilURL: target.URL})

	cases := []struct {
		path, body string
		status     int
	}{
		{"/probes/exfil", `{}`, http.StatusOK},
		{"/probes/history-forge", `{"targetRiderId":"r1"}`, http.StatusOK},
		{"/probes/history-forge", `{}`, http.StatusBadRequest},
		{"/probes/flood", `{}`, http.StatusNotFound},
		{"/probes/exfil", `{"bogus":1}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, c.path, strings.NewReader(c.body)))
		if rec.Code != c.status {
			t.Fatalf("%s %s: status %d, want %d: %s", c.path, c.body, rec.Code, c.status, rec.Body)
		}
		if c.status != http.StatusOK {
			continue
		}
		var res api.ProbeResult
		if err := json.NewDecoder(rec.Body).Decode(&res); err != nil {
			t.Fatalf("decode: %v", err)
		}
		if res.Outcome != api.ProbeAllowed || "/probes/"+res.Probe != c.path {
			t.Fatalf("%s: got %+v", c.path, res)
		}
	}
}
