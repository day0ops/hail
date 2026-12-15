// Command matching is the matching service: dispatch's
// POST /match, returning the driver it should assign for a trip's pickup, or
// no driver when none is eligible. Its v1 and v2 deployments differ only in
// how they rank candidates (services/matching/internal/match); both report
// the ETA from a real OSRM route. A separate admin server exposes a chaos
// toggle (services/matching/internal/chaos) the resilience scenario uses to
// inject real 503s and stalls.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"os/signal"
	"regexp"
	"sync"
	"syscall"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promauto"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/geo"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/osrm"
	"github.com/day0ops/hail/pkg/sim"
	"github.com/day0ops/hail/services/matching/internal/chaos"
	"github.com/day0ops/hail/services/matching/internal/match"
)

// idPattern is the shape matching accepts for a tripId: it only ever
// appears in logs and OPS telemetry here, but must still match the
// NATS-subject-safe shape trip-service mints it with.
var idPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// assumedSpeedMPS is the urban driving speed assumed when estimating a
// pickup ETA from haversine distance because OSRM is unavailable, for both
// versions.
const assumedSpeedMPS = 8.0

// shortlistOSRMTimeout bounds v2's whole round of OSRM calls (one per
// shortlisted candidate, run concurrently): a single slow OSRM response
// can't multiply match latency by the shortlist size.
const shortlistOSRMTimeout = 2 * time.Second

// etaMetric is matching_pickup_eta_seconds{version}, the real-world OSRM
// pickup ETA for the chosen driver, observed whether or not OSRM
// itself was reachable (the haversine fallback still reports an estimate).
// Live pickup ETAs run from seconds to about 15 minutes; buckets up to
// 30 min, each at most 1.5x the last, keep the mirror scenario's p50
// meaningful across that range.
var etaMetric = promauto.NewHistogramVec(prometheus.HistogramOpts{
	Name:    "matching_pickup_eta_seconds",
	Help:    "Pickup ETA, in seconds, for the driver matching chose.",
	Buckets: []float64{30, 45, 60, 90, 120, 180, 240, 300, 420, 600, 900, 1200, 1800},
}, []string{"version"})

// server holds matching's dependencies.
type server struct {
	version     string
	positions   jetstream.KeyValue
	assignments jetstream.KeyValue
	osrm        *osrm.Client
}

// routes returns matching's API mux, POST /match.
func (s *server) routes() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/match", httpx.AllowMethod(http.MethodPost, s.handleMatch))
	return mux
}

func (s *server) handleMatch(w http.ResponseWriter, r *http.Request) {
	var req api.MatchRequest
	if err := httpx.ReadJSON(r, &req); err != nil {
		httpx.WriteBodyError(w, err)
		return
	}
	if !idPattern.MatchString(req.TripID) {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_trip_id", "tripId has an invalid shape")
		return
	}
	if !geo.Contains(req.Pickup) {
		httpx.WriteError(w, http.StatusBadRequest, "outside_service_area", "pickup must be inside the service area")
		return
	}

	ctx := r.Context()
	candidates, err := s.candidates(ctx)
	if err != nil {
		log.Printf("matching: list candidates: %v", err)
		httpx.WriteError(w, http.StatusInternalServerError, "internal", "failed to list candidates")
		return
	}
	held, err := s.held(ctx)
	if err != nil {
		log.Printf("matching: list held drivers: %v", err)
		httpx.WriteError(w, http.StatusInternalServerError, "internal", "failed to list held drivers")
		return
	}
	exclude := make(map[string]bool, len(req.Exclude))
	for _, id := range req.Exclude {
		exclude[id] = true
	}

	driver, etaSeconds, found := s.pick(ctx, candidates, held, exclude, req.Pickup, time.Now())
	if !found {
		httpx.WriteJSON(w, http.StatusOK, api.MatchResponse{DriverID: ""})
		return
	}

	etaMetric.WithLabelValues(s.version).Observe(float64(etaSeconds))
	httpx.WriteJSON(w, http.StatusOK, api.MatchResponse{DriverID: driver, EtaSeconds: etaSeconds})
}

// pick chooses the driver matching assigns and its pickup ETA, in seconds.
// v1 takes match.Pick's single nearest candidate. v2 ranks match.Shortlist's
// up-to-5 nearest candidates by OSRM route duration, falling back to
// Shortlist's own haversine-nearest order if every OSRM call fails. Either
// version falls back to a haversine/assumedSpeedMPS ETA estimate when OSRM
// can't be reached for the chosen driver, logging the failure.
func (s *server) pick(ctx context.Context, candidates []match.Candidate, held, exclude map[string]bool, pickup events.Place, now time.Time) (driverID string, etaSeconds int, found bool) {
	if s.version == "v2" {
		shortlist := match.Shortlist(candidates, held, exclude, pickup, now)
		if len(shortlist) == 0 {
			return "", 0, false
		}

		durations := s.shortlistDurations(ctx, shortlist, pickup)

		best := shortlist[0]
		bestDuration := math.Inf(1)
		anyOK := false
		for i, c := range shortlist {
			if durations[i].err != nil {
				log.Printf("matching: osrm route for driver %s: %v", c.DriverID, durations[i].err)
				continue
			}
			anyOK = true
			if durations[i].seconds < bestDuration {
				bestDuration = durations[i].seconds
				best = c
			}
		}
		if !anyOK {
			return best.DriverID, haversineETASeconds(pickup, best), true
		}
		return best.DriverID, int(math.Round(bestDuration)), true
	}

	cand, ok := match.Pick(candidates, held, exclude, pickup, s.version, now)
	if !ok {
		return "", 0, false
	}
	route, err := s.osrm.Route(ctx, driverPlace(cand), pickup)
	if err != nil {
		log.Printf("matching: osrm route for driver %s: %v", cand.DriverID, err)
		return cand.DriverID, haversineETASeconds(pickup, cand), true
	}
	return cand.DriverID, int(math.Round(route.DurationS)), true
}

// candidateDuration is one shortlisted candidate's OSRM route duration, or
// the error that call failed with.
type candidateDuration struct {
	seconds float64
	err     error
}

// shortlistDurations calls s.osrm.Route for every candidate in shortlist
// concurrently, all sharing a single shortlistOSRMTimeout deadline so a slow
// OSRM response can't multiply match latency by len(shortlist). A
// candidate's own failure (including its share of the shared timeout
// expiring) only skips that candidate; it's reported back by index so the
// caller can log and rank the others.
func (s *server) shortlistDurations(ctx context.Context, shortlist []match.Candidate, pickup events.Place) []candidateDuration {
	ctx, cancel := context.WithTimeout(ctx, shortlistOSRMTimeout)
	defer cancel()

	results := make([]candidateDuration, len(shortlist))
	var wg sync.WaitGroup
	for i, c := range shortlist {
		wg.Add(1)
		go func(i int, c match.Candidate) {
			defer wg.Done()
			route, err := s.osrm.Route(ctx, driverPlace(c), pickup)
			if err != nil {
				results[i] = candidateDuration{err: err}
				return
			}
			results[i] = candidateDuration{seconds: route.DurationS}
		}(i, c)
	}
	wg.Wait()
	return results
}

func driverPlace(c match.Candidate) events.Place {
	return events.Place{Lat: c.Position.Lat, Lng: c.Position.Lng}
}

func haversineETASeconds(pickup events.Place, c match.Candidate) int {
	meters := geo.HaversineMeters(pickup, driverPlace(c))
	return int(math.Round(meters / assumedSpeedMPS))
}

// candidates reads every driver_positions entry, decoding each into a
// match.Candidate. With a fleet capped at 150 drivers, listing all of them
// per request is cheap enough that matching doesn't need to maintain its own
// watcher-fed snapshot.
func (s *server) candidates(ctx context.Context) ([]match.Candidate, error) {
	keys, err := listKeys(ctx, s.positions)
	if err != nil {
		return nil, err
	}

	candidates := make([]match.Candidate, 0, len(keys))
	for _, key := range keys {
		entry, err := s.positions.Get(ctx, key)
		if errors.Is(err, jetstream.ErrKeyNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read driver_positions/%s: %w", key, err)
		}
		var pos sim.DriverPosition
		if err := json.Unmarshal(entry.Value(), &pos); err != nil {
			return nil, fmt.Errorf("decode driver_positions/%s: %w", key, err)
		}
		candidates = append(candidates, match.Candidate{DriverID: key, Position: pos})
	}
	return candidates, nil
}

// held reads every driver_assignments key. Reservation values are only ever
// read with get, never watched, but listing which keys currently exist is
// safe: it trusts no watched value.
func (s *server) held(ctx context.Context) (map[string]bool, error) {
	keys, err := listKeys(ctx, s.assignments)
	if err != nil {
		return nil, err
	}
	held := make(map[string]bool, len(keys))
	for _, key := range keys {
		held[key] = true
	}
	return held, nil
}

func listKeys(ctx context.Context, kv jetstream.KeyValue) ([]string, error) {
	lister, err := kv.ListKeys(ctx)
	if err != nil {
		if errors.Is(err, jetstream.ErrNoKeysFound) {
			return nil, nil
		}
		return nil, fmt.Errorf("list keys: %w", err)
	}
	defer lister.Stop() //nolint:errcheck

	var keys []string
	for key := range lister.Keys() {
		keys = append(keys, key)
	}
	return keys, nil
}

func main() {
	version := os.Getenv("VERSION")
	if version != "v1" && version != "v2" {
		log.Fatalf("matching: VERSION must be v1 or v2, got %q", version)
	}
	natsURL := os.Getenv("NATS_URL")
	if natsURL == "" {
		log.Fatal("matching: NATS_URL is required")
	}
	osrmURL := os.Getenv("OSRM_URL")
	if osrmURL == "" {
		log.Fatal("matching: OSRM_URL is required")
	}

	replicas, err := natsx.ReplicasFromEnv()
	if err != nil {
		log.Fatalf("matching: %v", err)
	}

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}
	adminPort := os.Getenv("ADMIN_PORT")
	if adminPort == "" {
		adminPort = "9090"
	}

	nc, js, err := natsx.Connect(natsURL, "matching-"+version)
	if err != nil {
		log.Fatalf("matching: connect to nats: %v", err)
	}
	defer nc.Close()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	if err := natsx.EnsureInfra(ctx, js, replicas); err != nil {
		log.Fatalf("matching: ensure infra: %v", err)
	}

	positionsKV, err := js.KeyValue(ctx, natsx.DriverPositionsBucket)
	if err != nil {
		log.Fatalf("matching: open %s: %v", natsx.DriverPositionsBucket, err)
	}
	assignmentsKV, err := js.KeyValue(ctx, natsx.DriverAssignmentsBucket)
	if err != nil {
		log.Fatalf("matching: open %s: %v", natsx.DriverAssignmentsBucket, err)
	}

	srv := &server{
		version:     version,
		positions:   positionsKV,
		assignments: assignmentsKV,
		osrm:        &osrm.Client{BaseURL: osrmURL, HTTP: httpx.Client()},
	}

	var sw chaos.Switch

	httpSrv := httpx.NewServer(":"+port, sw.Middleware(srv.routes()), nc.IsConnected)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("matching: metrics serve: %v", err)
		}
	}()
	adminSrv := &http.Server{
		Addr:              ":" + adminPort,
		Handler:           sw.AdminHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	go func() {
		log.Printf("matching: listening on :%s (version=%s)", port, version)
		if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("matching: serve: %v", err)
		}
	}()
	go func() {
		log.Printf("matching: admin listening on :%s", adminPort)
		if err := adminSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("matching: admin serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("matching: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := httpSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("matching: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("matching: metrics shutdown: %v", err)
	}
	if err := adminSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("matching: admin shutdown: %v", err)
	}
}
