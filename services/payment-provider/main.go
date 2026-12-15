// Command payment-provider is a stub for the outside-world payment API that
// payment charges. It lives outside the mesh; charges are
// idempotent per Idempotency-Key and kept in memory only.
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"log"
	mrand "math/rand/v2"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
)

// provider holds the charges recorded per idempotency key.
type provider struct {
	failRate float64
	// roll returns a value in [0,1); injected so tests control failures.
	roll func() float64

	mu      sync.Mutex
	charges map[string]string
}

func newProvider(failRate float64, roll func() float64) *provider {
	return &provider{failRate: failRate, roll: roll, charges: map[string]string{}}
}

// handler serves POST /charges. A failure injected by FAIL_RATE is decided
// before any state is recorded, so a retry with the same key charges once.
func (p *provider) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/charges", httpx.AllowMethod(http.MethodPost, p.charge))
	return mux
}

func (p *provider) charge(w http.ResponseWriter, r *http.Request) {
	if p.failRate > 0 && p.roll() < p.failRate {
		httpx.WriteError(w, http.StatusServiceUnavailable, "unavailable", "injected failure")
		return
	}

	key := r.Header.Get("Idempotency-Key")
	if key == "" {
		httpx.WriteError(w, http.StatusBadRequest, "missing_idempotency_key", "Idempotency-Key header is required")
		return
	}
	var req api.ChargeRequest
	if err := httpx.ReadJSON(r, &req); err != nil {
		httpx.WriteBodyError(w, err)
		return
	}
	if req.AmountCents <= 0 {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_amount", "amountCents must be positive")
		return
	}

	p.mu.Lock()
	ref, ok := p.charges[key]
	if !ok {
		ref = newRef()
		p.charges[key] = ref
	}
	p.mu.Unlock()

	httpx.WriteJSON(w, http.StatusOK, api.ChargeResponse{ProviderRef: ref})
}

func newRef() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(fmt.Sprintf("payment-provider: random ref: %v", err))
	}
	return "ch_" + hex.EncodeToString(b)
}

// parseFailRate parses FAIL_RATE: empty means 0, otherwise a number in [0,1].
func parseFailRate(v string) (float64, error) {
	if v == "" {
		return 0, nil
	}
	f, err := strconv.ParseFloat(v, 64)
	if err != nil {
		return 0, fmt.Errorf("parse FAIL_RATE: %w", err)
	}
	if !(f >= 0 && f <= 1) {
		return 0, fmt.Errorf("FAIL_RATE must be within 0..1, got %v", f)
	}
	return f, nil
}

func main() {
	failRate, err := parseFailRate(os.Getenv("FAIL_RATE"))
	if err != nil {
		log.Fatalf("payment-provider: %v", err)
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	p := newProvider(failRate, mrand.Float64)
	srv := httpx.NewServer(":"+port, p.handler(), func() bool { return true })
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("payment-provider: metrics serve: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		log.Printf("payment-provider: listening on :%s (fail rate %v)", port, failRate)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("payment-provider: serve: %v", err)
		}
	}()

	<-ctx.Done()
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("payment-provider: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("payment-provider: metrics shutdown: %v", err)
	}
}
