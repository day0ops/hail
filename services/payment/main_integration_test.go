//go:build integration

package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/payment/internal/capture"
)

// chargeLog counts provider calls per Idempotency-Key.
type chargeLog struct {
	mu   sync.Mutex
	keys map[string]int
}

func (c *chargeLog) record(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.keys[key]++
}

func (c *chargeLog) distinct() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.keys)
}

func (c *chargeLog) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.keys {
		n += v
	}
	return n
}

// startPayer runs the real consumer against a fake provider that answers
// every charge with status (200 returns a fixed providerRef), recording
// the idempotency keys it saw. window is the retry window.
func startPayer(t *testing.T, status int, window time.Duration) (*natsx.Store, jetstream.JetStream, *chargeLog) {
	t.Helper()

	charges := &chargeLog{keys: map[string]int{}}
	provider := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		charges.record(r.Header.Get("Idempotency-Key"))
		w.WriteHeader(status)
		if status == http.StatusOK {
			_, _ = w.Write([]byte(`{"providerRef":"ch_fake"}`))
		}
	}))
	t.Cleanup(provider.Close)

	nc, js, err := natsx.Connect(testutil.StartNATS(t), "payment-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	if err := natsx.EnsureInfra(context.Background(), js, 1); err != nil {
		t.Fatalf("ensure infra: %v", err)
	}
	cons, err := js.CreateOrUpdateConsumer(context.Background(), natsx.RidesStream, natsx.TripsDurableConfig(paymentDurable))
	if err != nil {
		t.Fatalf("create consumer: %v", err)
	}

	store := &natsx.Store{JS: js}
	p := &payer{capture: &capture.Capturer{
		Charger: &capture.HTTPCharger{BaseURL: provider.URL, HTTP: provider.Client()},
		Store:   store,
		Clock:   time.Now,
		Window:  window,
	}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := p.run(ctx, cons); err != nil {
			t.Errorf("run: %v", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})
	return store, js, charges
}

func publishCompleted(t *testing.T, store *natsx.Store, tripID string, version uint64) {
	t.Helper()
	e, err := events.New(tripID, version, events.TripCompleted, events.TripCompletedData{
		Summary: events.TripSummary{FareCents: 1830, Currency: "USD"},
	}, time.Now())
	if err != nil {
		t.Fatalf("new envelope: %v", err)
	}
	if _, err := store.Append(context.Background(), natsx.TripSubject(tripID), 0, e); err != nil {
		t.Fatalf("append TripCompleted: %v", err)
	}
}

func waitForPayments(t *testing.T, store *natsx.Store, tripID string, timeout time.Duration) []events.Envelope {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		evs, _, err := store.Load(context.Background(), natsx.PaymentSubject(tripID))
		if err != nil {
			t.Fatalf("load payments: %v", err)
		}
		if len(evs) > 0 {
			return evs
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("no payment event for %s within %s", tripID, timeout)
	return nil
}

// waitForCharges polls until the provider has seen total charge calls.
func waitForCharges(t *testing.T, charges *chargeLog, total int, timeout time.Duration) {
	t.Helper()
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if charges.total() >= total {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("provider calls = %d, want %d within %s", charges.total(), total, timeout)
}

// assertPaymentCount checks the payment stream holds want events.
func assertPaymentCount(t *testing.T, store *natsx.Store, tripID string, want int) {
	t.Helper()
	evs, _, err := store.Load(context.Background(), natsx.PaymentSubject(tripID))
	if err != nil {
		t.Fatalf("load payments: %v", err)
	}
	if len(evs) != want {
		t.Fatalf("payment events = %d, want %d", len(evs), want)
	}
}

func TestPayment_RedeliveredTripCapturedOnce(t *testing.T) {
	store, js, charges := startPayer(t, http.StatusOK, capture.DefaultWindow)

	publishCompleted(t, store, "trip-1", 5)
	evs := waitForPayments(t, store, "trip-1", 10*time.Second)
	if len(evs) != 1 || evs[0].Type != events.PaymentCaptured {
		t.Fatalf("payments = %+v", evs)
	}
	d, err := events.Decode[events.PaymentCapturedData](evs[0])
	if err != nil || d != (events.PaymentCapturedData{AmountCents: 1830, Currency: "USD", ProviderRef: "ch_fake"}) {
		t.Fatalf("data = %+v, err %v", d, err)
	}

	// Deliver the same TripCompleted again, as a redelivery would.
	dup, err := events.New("trip-1", 5, events.TripCompleted, events.TripCompletedData{
		Summary: events.TripSummary{FareCents: 1830, Currency: "USD"},
	}, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(context.Background(), natsx.TripSubject("trip-1"), mustJSON(t, dup)); err != nil {
		t.Fatalf("republish: %v", err)
	}

	// The duplicate is processed once it reaches the provider a second time.
	waitForCharges(t, charges, 2, 10*time.Second)
	assertPaymentCount(t, store, "trip-1", 1)
	if n := charges.total(); n != 2 {
		t.Fatalf("provider calls = %d, want 2", n)
	}
	if n := charges.distinct(); n != 1 {
		t.Fatalf("distinct provider charges = %d, want 1", n)
	}
}

func TestPayment_ProviderDownFailsAfterWindow(t *testing.T) {
	store, _, charges := startPayer(t, http.StatusServiceUnavailable, 2*time.Second)

	publishCompleted(t, store, "trip-2", 5)
	evs := waitForPayments(t, store, "trip-2", 15*time.Second)
	if len(evs) != 1 || evs[0].Type != events.PaymentFailed {
		t.Fatalf("payments = %+v", evs)
	}
	d, err := events.Decode[events.PaymentFailedData](evs[0])
	if err != nil || d.Reason != capture.ReasonProviderUnavailable {
		t.Fatalf("data = %+v, err %v", d, err)
	}
	if charges.total() < 2 {
		t.Errorf("provider calls = %d, want retries", charges.total())
	}
	assertPaymentCount(t, store, "trip-2", 1)
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
