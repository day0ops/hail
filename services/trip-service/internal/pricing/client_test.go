package pricing_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/trip-service/internal/pricing"
)

var (
	sfPickup  = events.Place{Lat: 37.7749, Lng: -122.4194, Label: "Pickup"}
	sfDropoff = events.Place{Lat: 37.7849, Lng: -122.4094, Label: "Dropoff"}
)

var standardRider = httpx.Rider{ID: "rider-1", Tier: "standard"}

func newClient(t *testing.T, h http.Handler) *pricing.Client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &pricing.Client{BaseURL: srv.URL, HTTPClient: http.DefaultClient}
}

// TestQuoteForwardsRider checks that Quote forwards the rider's identity
// headers on its request to pricing.
func TestQuoteForwardsRider(t *testing.T) {
	var gotRider httpx.Rider
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRider, _ = httpx.RiderFrom(r)
		httpx.WriteJSON(w, http.StatusOK, map[string]any{"fareCents": 1234, "currency": "USD", "version": "v1"})
	}))

	want := httpx.Rider{ID: "rider-1", Tier: "beta"}
	if _, _, _, err := c.Quote(context.Background(), want, sfPickup, sfDropoff); err != nil {
		t.Fatalf("Quote: %v", err)
	}
	if gotRider != want {
		t.Errorf("forwarded rider = %+v, want %+v", gotRider, want)
	}
}

// TestQuoteOutsideServiceArea checks that pricing's 400 outside_service_area
// maps to ErrOutsideServiceArea.
func TestQuoteOutsideServiceArea(t *testing.T) {
	c := newClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		httpx.WriteError(w, http.StatusBadRequest, "outside_service_area", "nope")
	}))

	if _, _, _, err := c.Quote(context.Background(), standardRider, sfPickup, sfDropoff); !errors.Is(err, pricing.ErrOutsideServiceArea) {
		t.Errorf("Quote error = %v, want ErrOutsideServiceArea", err)
	}
}

// TestQuoteUnavailableCases checks that every other pricing failure maps to
// ErrUnavailable: a 5xx status, an incomplete 2xx body (empty version or
// non-positive fare), and a transport failure.
func TestQuoteUnavailableCases(t *testing.T) {
	cases := map[string]http.HandlerFunc{
		"500": func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		},
		"other 400": func(w http.ResponseWriter, r *http.Request) {
			httpx.WriteError(w, http.StatusBadRequest, "bad_request", "nope")
		},
		"empty version": func(w http.ResponseWriter, r *http.Request) {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"fareCents": 1234, "currency": "USD", "version": ""})
		},
		"non-positive fare": func(w http.ResponseWriter, r *http.Request) {
			httpx.WriteJSON(w, http.StatusOK, map[string]any{"fareCents": 0, "currency": "USD", "version": "v1"})
		},
	}
	for name, h := range cases {
		t.Run(name, func(t *testing.T) {
			c := newClient(t, h)
			if _, _, _, err := c.Quote(context.Background(), standardRider, sfPickup, sfDropoff); !errors.Is(err, pricing.ErrUnavailable) {
				t.Errorf("Quote error = %v, want ErrUnavailable", err)
			}
		})
	}

	t.Run("transport failure", func(t *testing.T) {
		c := &pricing.Client{BaseURL: "http://127.0.0.1:1", HTTPClient: http.DefaultClient}
		if _, _, _, err := c.Quote(context.Background(), standardRider, sfPickup, sfDropoff); !errors.Is(err, pricing.ErrUnavailable) {
			t.Errorf("Quote error = %v, want ErrUnavailable", err)
		}
	})
}
