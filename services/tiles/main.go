// Command tiles is the map tile proxy: it serves OpenFreeMap vector tiles,
// glyphs, sprites and TileJSON to the rider web app from a disk cache, so
// the browser never talks to a third party and the map keeps working when
// the upstream is unreachable. It warms the service area and low zooms at
// startup and reports ready once that set is cached, or once the upstream has
// failed often enough that waiting is pointless. GET /state tells the two
// apart: "warm" or "cold".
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
	"strings"
	"syscall"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/tiles/internal/cache"
	"github.com/day0ops/hail/services/tiles/internal/proxy"
	"github.com/day0ops/hail/services/tiles/internal/warm"
)

func main() {
	if err := run(); err != nil {
		log.Fatalf("tiles: %v", err)
	}
}

func run() error {
	upstream, err := requiredEnv("UPSTREAM_URL")
	if err != nil {
		return err
	}
	publicURL, err := requiredEnv("PUBLIC_URL")
	if err != nil {
		return err
	}
	cacheDir, err := requiredEnv("CACHE_DIR")
	if err != nil {
		return err
	}
	areaMaxZoom, err := intEnv("WARM_AREA_MAX_ZOOM")
	if err != nil {
		return err
	}
	worldMaxZoom, err := intEnv("WARM_WORLD_MAX_ZOOM")
	if err != nil {
		return err
	}
	budget, err := sizeEnv("ON_DEMAND_BUDGET")
	if err != nil {
		return err
	}
	fonts := splitList(os.Getenv("WARM_FONTS"))
	sprite := os.Getenv("WARM_SPRITE")

	port := os.Getenv("PORT")
	if port == "" {
		port = "8080"
	}

	c, err := cache.New(cacheDir)
	if err != nil {
		return err
	}
	items := append(warm.Tiles(warm.ServiceBBox(), areaMaxZoom, worldMaxZoom), warm.Assets(fonts, sprite)...)
	warmKeys := make(map[string]struct{}, len(items))
	for _, it := range items {
		if it.Asset != "" {
			warmKeys[it.Asset] = struct{}{}
		} else {
			warmKeys[proxy.TileKey(it.Z, it.X, it.Y)] = struct{}{}
		}
	}
	p, err := proxy.New(proxy.Config{
		Upstream:       upstream,
		PublicURL:      publicURL,
		Client:         httpx.Client(),
		OnDemandBudget: budget,
		IsWarm: func(key string) bool {
			_, ok := warmKeys[key]
			return ok
		},
	}, c)
	if err != nil {
		return err
	}
	w := warm.New(p, items)

	mux := http.NewServeMux()
	mux.Handle("/", p.Handler())
	mux.HandleFunc("GET /state", func(rw http.ResponseWriter, _ *http.Request) {
		httpx.WriteJSON(rw, http.StatusOK, map[string]string{"state": w.State().String()})
	})
	srv := httpx.NewServer(":"+port, mux, w.Ready)
	metricsSrv := httpx.NewMetricsServer(httpx.MetricsAddr())
	go func() {
		if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("tiles: metrics serve: %v", err)
		}
	}()

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	go func() {
		log.Printf("tiles: warming %d entries from %s", len(items), upstream)
		if err := w.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
			log.Printf("tiles: warm: %v", err)
		}
	}()
	go func() {
		log.Printf("tiles: listening on :%s", port)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("tiles: serve: %v", err)
		}
	}()

	<-ctx.Done()
	log.Print("tiles: shutting down")

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil {
		log.Printf("tiles: shutdown: %v", err)
	}
	if err := metricsSrv.Shutdown(shutdownCtx); err != nil {
		log.Printf("tiles: metrics shutdown: %v", err)
	}
	return nil
}

func requiredEnv(name string) (string, error) {
	v := os.Getenv(name)
	if v == "" {
		return "", fmt.Errorf("%s is required", name)
	}
	return v, nil
}

func intEnv(name string) (int, error) {
	v, err := requiredEnv(name)
	if err != nil {
		return 0, err
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 || n > 22 {
		return 0, fmt.Errorf("%s must be an integer in 0..22, got %q", name, v)
	}
	return n, nil
}

// sizeEnv parses a byte size such as 1Gi, 512Mi, 64Ki or plain bytes.
func sizeEnv(name string) (int64, error) {
	v, err := requiredEnv(name)
	if err != nil {
		return 0, err
	}
	n, err := parseSize(v)
	if err != nil {
		return 0, fmt.Errorf("%s: %w", name, err)
	}
	return n, nil
}

func parseSize(v string) (int64, error) {
	mult := int64(1)
	for suffix, m := range map[string]int64{"Ki": 1 << 10, "Mi": 1 << 20, "Gi": 1 << 30} {
		if num, ok := strings.CutSuffix(v, suffix); ok {
			v, mult = num, m
			break
		}
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n < 0 {
		return 0, fmt.Errorf("invalid size %q", v)
	}
	return n * mult, nil
}

func splitList(s string) []string {
	var out []string
	for _, part := range strings.Split(s, ",") {
		if part = strings.TrimSpace(part); part != "" {
			out = append(out, part)
		}
	}
	return out
}
