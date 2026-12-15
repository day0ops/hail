package api_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	contract "github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/trip-service/internal/api"
	"github.com/day0ops/hail/services/trip-service/internal/pricing"
	"github.com/day0ops/hail/services/trip-service/internal/quote"
)

// publishRecorder stands in for JetStream: the quote handler only publishes
// ops.quote telemetry, so every other method stays unimplemented.
type publishRecorder struct {
	jetstream.JetStream
	published chan string
}

func (p *publishRecorder) PublishMsg(_ context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	p.published <- msg.Subject
	return &jetstream.PubAck{}, nil
}

// TestQuoteExpiresIn checks that a quote carries its lifetime relative to the
// response alongside the absolute deadline, so a client with a skewed clock
// can still time its refresh.
func TestQuoteExpiresIn(t *testing.T) {
	pricingSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		httpx.WriteJSON(w, http.StatusOK, contract.PriceResponse{FareCents: 1234, Currency: "USD", Version: "v1"})
	}))
	t.Cleanup(pricingSrv.Close)

	signer, err := quote.NewSigner([]byte(strings.Repeat("k", 32)))
	if err != nil {
		t.Fatalf("signer: %v", err)
	}
	now := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	js := &publishRecorder{published: make(chan string, 1)}
	srv := &api.Server{
		Signer:  signer,
		Pricing: &pricing.Client{BaseURL: pricingSrv.URL, HTTPClient: httpx.Client()},
		Now:     func() time.Time { return now },
		JS:      js,
	}

	body := fmt.Sprintf(`{"pickup":{"lat":%f,"lng":%f},"dropoff":{"lat":%f,"lng":%f}}`, 37.7749, -122.4194, 37.7849, -122.4094)
	rec := doRequest(srv.Handler(), http.MethodPost, "/quotes", body, true)
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var q contract.QuoteResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &q); err != nil {
		t.Fatalf("decode: %v", err)
	}

	if q.ExpiresInSeconds != 120 {
		t.Errorf("expiresInSeconds = %d, want 120", q.ExpiresInSeconds)
	}
	if got := q.ExpiresAt.Sub(now); got != time.Duration(q.ExpiresInSeconds)*time.Second {
		t.Errorf("expiresAt - now = %s, want expiresInSeconds (%ds)", got, q.ExpiresInSeconds)
	}

	select {
	case subject := <-js.published:
		if subject != "ops.quote" {
			t.Errorf("published to %q, want ops.quote", subject)
		}
	case <-time.After(5 * time.Second):
		t.Error("ops.quote telemetry was not published")
	}
}
