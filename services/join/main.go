// Command join admits audience members as guest riders: it creates real
// Keycloak guest users under a cap and a global join rate, refreshes their
// tokens, owns the join code, and deletes expired guests with their
// history.
package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"sync/atomic"
	"syscall"
	"time"

	"golang.org/x/time/rate"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/join/internal/api"
	"github.com/day0ops/hail/services/join/internal/code"
	"github.com/day0ops/hail/services/join/internal/guests"
	"github.com/day0ops/hail/services/join/internal/keycloak"
)

// maxThrottledIPs bounds the wrong-code buckets join keeps, one per client
// IP.
const maxThrottledIPs = 10000

type config struct {
	natsURL, publicURL, keycloakURL, tokenURL, historyURL string
	joinSecret, adminSecret                               string
	port, adminPort                                       string
	guestCap, joinBurst, invalidCodeBurst                 int
	joinRate, invalidCodeRate                             float64
	guestTTL, janitorInterval                             time.Duration
}

func loadConfig() (config, error) {
	c := config{
		natsURL:     os.Getenv("NATS_URL"),
		publicURL:   os.Getenv("PUBLIC_URL"),
		keycloakURL: os.Getenv("KEYCLOAK_URL"),
		tokenURL:    os.Getenv("KEYCLOAK_TOKEN_URL"),
		historyURL:  os.Getenv("HISTORY_ADMIN_URL"),
		joinSecret:  os.Getenv("HAIL_JOIN_CLIENT_SECRET"),
		adminSecret: os.Getenv("HAIL_ADMIN_CLIENT_SECRET"),
		port:        envOr("PORT", "8080"),
		adminPort:   envOr("ADMIN_PORT", "9090"),
	}
	for name, v := range map[string]string{
		"NATS_URL": c.natsURL, "PUBLIC_URL": c.publicURL, "KEYCLOAK_URL": c.keycloakURL,
		"KEYCLOAK_TOKEN_URL": c.tokenURL, "HISTORY_ADMIN_URL": c.historyURL,
		"HAIL_JOIN_CLIENT_SECRET": c.joinSecret, "HAIL_ADMIN_CLIENT_SECRET": c.adminSecret,
	} {
		if v == "" {
			return config{}, fmt.Errorf("%s is required", name)
		}
	}
	var err error
	if c.guestCap, err = strconv.Atoi(envOr("GUEST_CAP", "100")); err != nil || c.guestCap < 1 {
		return config{}, errors.New("GUEST_CAP must be a positive integer")
	}
	if c.joinBurst, err = strconv.Atoi(envOr("JOIN_BURST", "10")); err != nil || c.joinBurst < 1 {
		return config{}, errors.New("JOIN_BURST must be a positive integer")
	}
	if c.joinRate, err = strconv.ParseFloat(envOr("JOIN_RATE", "5"), 64); err != nil || c.joinRate <= 0 {
		return config{}, errors.New("JOIN_RATE must be a positive number")
	}
	if c.invalidCodeBurst, err = strconv.Atoi(envOr("INVALID_CODE_BURST", "50")); err != nil || c.invalidCodeBurst < 1 {
		return config{}, errors.New("INVALID_CODE_BURST must be a positive integer")
	}
	if c.invalidCodeRate, err = strconv.ParseFloat(envOr("INVALID_CODE_RATE", "5"), 64); err != nil || c.invalidCodeRate <= 0 {
		return config{}, errors.New("INVALID_CODE_RATE must be a positive number")
	}
	if c.guestTTL, err = time.ParseDuration(envOr("GUEST_TTL", "4h")); err != nil || c.guestTTL <= 0 {
		return config{}, errors.New("GUEST_TTL must be a positive duration")
	}
	if c.janitorInterval, err = time.ParseDuration(envOr("JANITOR_INTERVAL", "1m")); err != nil || c.janitorInterval <= 0 {
		return config{}, errors.New("JANITOR_INTERVAL must be a positive duration")
	}
	return c, nil
}

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func main() {
	cfg, err := loadConfig()
	if err != nil {
		log.Fatalf("join: %v", err)
	}
	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("join: %v", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	nc, js, err := natsx.Connect(cfg.natsURL, "join")
	if err != nil {
		log.Fatalf("join: connect to nats: %v", err)
	}
	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("join: ensure infra: %v", err)
	}
	bucket, err := js.KeyValue(ctx, natsx.JoinBucket)
	if err != nil {
		log.Fatalf("join: open bucket: %v", err)
	}
	codes := &code.Store{KV: bucket}
	if _, err := codes.Ensure(ctx); err != nil {
		log.Fatalf("join: %v", err)
	}

	svc := &guests.Service{
		Keycloak: &keycloak.Client{
			BaseURL:     cfg.keycloakURL,
			TokenURL:    cfg.tokenURL,
			JoinSecret:  cfg.joinSecret,
			AdminSecret: cfg.adminSecret,
		},
		History:        &guests.HTTPHistory{BaseURL: cfg.historyURL},
		Codes:          codes,
		Cap:            cfg.guestCap,
		TTL:            cfg.guestTTL,
		Limiter:        rate.NewLimiter(rate.Limit(cfg.joinRate), cfg.joinBurst),
		InvalidLimiter: guests.NewIPLimiter(rate.Limit(cfg.invalidCodeRate), cfg.invalidCodeBurst, maxThrottledIPs),
	}
	h := &api.API{Guests: svc, Codes: codes, PublicURL: cfg.publicURL, Cap: cfg.guestCap}

	var ready atomic.Bool
	httpSrv := httpx.NewServer(":"+cfg.port, h.PublicHandler(), func() bool { return ready.Load() && nc.IsConnected() })
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("join: metrics serve: %v", err)
		}
	}()
	adminSrv := &http.Server{
		Addr:              ":" + cfg.adminPort,
		Handler:           h.AdminHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	go func() {
		log.Printf("join: listening on :%s", cfg.port)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("join: serve: %v", err)
		}
	}()
	go func() {
		log.Printf("join: admin listening on :%s", cfg.adminPort)
		if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("join: admin serve: %v", err)
		}
	}()

	janitorDone := make(chan struct{})
	go func() {
		defer close(janitorDone)
		svc.RunJanitor(ctx, cfg.janitorInterval)
	}()
	ready.Store(true)

	<-ctx.Done()
	log.Print("join: shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("join: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("join: metrics shutdown: %v", err)
	}
	if err := adminSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("join: admin shutdown: %v", err)
	}
	<-janitorDone
	if err := natsx.Drain(nc); err != nil {
		log.Printf("join: drain: %v", err)
	}
}
