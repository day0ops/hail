// Command ops-api is the presenter console's backend: it steps the demo
// scenarios embedded from deploy/scenarios forward and reverts them,
// applying their manifests and actions in the cluster, and serves the
// evidence and live event feed the console shows.
package main

import (
	"context"
	"errors"
	"log"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"syscall"
	"time"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/services/ops-api/internal/actions"
	"github.com/day0ops/hail/services/ops-api/internal/api"
	"github.com/day0ops/hail/services/ops-api/internal/engine"
	"github.com/day0ops/hail/services/ops-api/internal/evidence"
	"github.com/day0ops/hail/services/ops-api/internal/feed"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
	"github.com/day0ops/hail/services/ops-api/internal/marker"
	"github.com/day0ops/hail/services/ops-api/internal/prom"
)

func requireEnv(name string) string {
	v := os.Getenv(name)
	if v == "" {
		log.Fatalf("ops-api: %s is required", name)
	}
	return v
}

// chaosScenarios names the scenarios with a chaos-on step, whose broken pod
// the chaos reconcile loop keeps broken.
func chaosScenarios(list []scenarios.Scenario) []string {
	var names []string
	for _, s := range list {
		if slices.ContainsFunc(s.Steps, func(st scenarios.Step) bool { return st.Action == "chaos-on" }) {
			names = append(names, s.Name)
		}
	}
	return names
}

func main() {
	natsURL := requireEnv("NATS_URL")
	promURL := requireEnv("PROMETHEUS_URL")
	rogueURL := requireEnv("ROGUE_URL")
	vars := scenarios.Vars{
		AppNamespace:        requireEnv("APP_NAMESPACE"),
		InfraNamespace:      requireEnv("INFRA_NAMESPACE"),
		EgressNamespace:     requireEnv("EGRESS_NAMESPACE"),
		ExternalNamespace:   requireEnv("EXTERNAL_NAMESPACE"),
		PrometheusPrincipal: requireEnv("PROMETHEUS_PRINCIPAL"),
	}
	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("ops-api: %v", err)
	}

	list, err := scenarios.Load(scenarios.FS)
	if err != nil {
		log.Fatalf("ops-api: %v", err)
	}
	k, err := kube.NewInCluster()
	if err != nil {
		log.Fatalf("ops-api: %v", err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	nc, js, err := natsx.Connect(natsURL, "ops-api")
	if err != nil {
		log.Fatalf("ops-api: connect to nats: %v", err)
	}
	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("ops-api: ensure infra: %v", err)
	}
	positions, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		log.Fatalf("ops-api: open %s: %v", natsx.DriverPositionsBucket, err)
	}

	chaos := &actions.Chaos{
		Client:    k,
		Markers:   marker.Store{Client: k, Namespace: vars.AppNamespace},
		Toggle:    actions.HTTPToggle{HTTP: httpx.Client(), Port: "9090"},
		Namespace: vars.AppNamespace,
	}
	hub := feed.New(feed.DefaultHeartbeat)
	agg := evidence.New(hub)
	publisher := evidence.Publisher{JS: js}
	rogueHTTP := httpx.Client()
	rogueHTTP.Timeout = actions.RogueTimeout
	eng, err := engine.New(k, list, vars, map[string]engine.Action{
		"kill-query-service": actions.KillQueryService{Client: k, Namespace: vars.AppNamespace},
		"chaos-on":           actions.ChaosOn{Chaos: chaos},
		"chaos-off":          actions.ChaosOff{Chaos: chaos},
		"rogue-probe": actions.RogueProbe{
			HTTP:     rogueHTTP,
			RogueURL: rogueURL,
			Trips:    agg.Trips,
			Results:  publisher,
			TripWait: 30 * time.Second,
		},
	}, publisher)
	if err != nil {
		log.Fatalf("ops-api: %v", err)
	}
	go chaos.Run(ctx, chaosScenarios(list))

	runDone := make(chan error, 1)
	go func() {
		runDone <- agg.Run(ctx, evidence.Sources{
			JS:        js,
			Positions: positions,
			Prom:      &prom.Client{BaseURL: promURL, HTTP: &http.Client{}},
			Kube:      k,
			Namespace: vars.AppNamespace,
		})
	}()

	h := &api.API{Engine: eng, Evidence: agg, Feed: hub}
	srv := httpx.NewServer(":"+port, h.Handler(), nc.IsConnected)
	// Shutdown waits for in-flight steps and resets but not for open feed
	// streams.
	srv.RegisterOnShutdown(hub.Close)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("ops-api: metrics serve: %v", err)
		}
	}()
	go func() {
		log.Printf("ops-api: listening on :%s with %d scenarios", port, len(list))
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("ops-api: serve: %v", err)
		}
	}()

	// Evidence stopping before ctx is canceled leaves it stale, so exit
	// non-zero and let Kubernetes restart the pod.
	select {
	case <-ctx.Done():
		log.Print("ops-api: shutting down")
	case err := <-runDone:
		log.Fatalf("ops-api: evidence exited unexpectedly: %v", err)
	}
	// A reset takes up to 85 s with its recovery; the chart's 90 s grace
	// period covers this wait.
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 85*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("ops-api: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("ops-api: metrics shutdown: %v", err)
	}
	if err := <-runDone; err != nil {
		log.Printf("ops-api: evidence: %v", err)
	}
	if err := natsx.Drain(nc); err != nil {
		log.Printf("ops-api: drain: %v", err)
	}
}
