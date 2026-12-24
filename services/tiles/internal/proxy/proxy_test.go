package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/tiles/internal/cache"
	"github.com/day0ops/hail/services/tiles/internal/warm"
)

const publicURL = "https://app.example.test"

type fakeUpstream struct {
	srv     *httptest.Server
	down    atomic.Bool
	retire  atomic.Bool // only the current version has tiles
	version atomic.Value

	mu   sync.Mutex
	hits map[string]int
}

func newUpstream(t *testing.T) *fakeUpstream {
	t.Helper()
	f := &fakeUpstream{hits: make(map[string]int)}
	f.version.Store("v1")
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeUpstream) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.hits[r.URL.EscapedPath()]++
	f.mu.Unlock()
	if f.down.Load() {
		http.Error(w, "down", http.StatusServiceUnavailable)
		return
	}
	switch {
	case r.URL.Path == "/planet":
		tj := map[string]any{
			"tilejson": "3.0.0",
			"maxzoom":  14,
			"tiles":    []string{f.srv.URL + "/planet/" + f.version.Load().(string) + "/{z}/{x}/{y}.pbf"},
		}
		_ = json.NewEncoder(w).Encode(tj)
	case f.retire.Load() && strings.HasPrefix(r.URL.Path, "/planet/") &&
		!strings.HasPrefix(r.URL.Path, "/planet/"+f.version.Load().(string)+"/"),
		strings.HasSuffix(r.URL.Path, "/8/8/8.pbf"):
		http.NotFound(w, r)
	case strings.HasSuffix(r.URL.Path, "/9/9/9.pbf"):
		w.WriteHeader(http.StatusNoContent)
	case strings.HasPrefix(r.URL.Path, "/planet/"):
		_, _ = w.Write([]byte("tile:" + r.URL.Path))
	default:
		_, _ = w.Write([]byte("asset:" + r.URL.Path))
	}
}

func (f *fakeUpstream) count(escapedPath string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.hits[escapedPath]
}

func (f *fakeUpstream) total() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.hits {
		n += c
	}
	return n
}

func newProxy(t *testing.T, up *fakeUpstream, dir string) *Proxy {
	t.Helper()
	return newProxyWith(t, up, dir, nil)
}

func newProxyWith(t *testing.T, up *fakeUpstream, dir string, mutate func(*Config)) *Proxy {
	t.Helper()
	c, err := cache.New(dir)
	if err != nil {
		t.Fatalf("cache.New: %v", err)
	}
	cfg := Config{Upstream: up.srv.URL, PublicURL: publicURL, Client: up.srv.Client(), OnDemandBudget: 1 << 30}
	if mutate != nil {
		mutate(&cfg)
	}
	p, err := New(cfg, c)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return p
}

func get(h http.Handler, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
	return rec
}

func TestTileJSONIsRewrittenToOrigin(t *testing.T) {
	up := newUpstream(t)
	h := newProxy(t, up, t.TempDir()).Handler()

	rec := get(h, "/tiles/planet.json")
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var tj struct {
		Tiles   []string `json:"tiles"`
		MaxZoom int      `json:"maxzoom"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &tj); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := publicURL + "/tiles/v/v1/{z}/{x}/{y}.pbf"
	if len(tj.Tiles) != 1 || tj.Tiles[0] != want {
		t.Errorf("tiles = %v, want [%s]", tj.Tiles, want)
	}
	if tj.MaxZoom != 14 {
		t.Errorf("other TileJSON fields were not preserved: maxzoom = %d", tj.MaxZoom)
	}
}

func TestVersionPinnedAcrossUpstreamChange(t *testing.T) {
	up := newUpstream(t)
	dir := t.TempDir()
	p := newProxy(t, up, dir)
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}

	up.version.Store("v2")
	for name, h := range map[string]http.Handler{
		"same process":  p.Handler(),
		"after restart": newProxy(t, up, dir).Handler(),
	} {
		rec := get(h, "/tiles/planet.json")
		if !strings.Contains(rec.Body.String(), "/tiles/v/v1/") {
			t.Errorf("%s: TileJSON = %s, want pinned v1", name, rec.Body)
		}
		if rec := get(h, "/tiles/v/v2/3/1/1.pbf"); rec.Code != http.StatusNotFound {
			t.Errorf("%s: unpinned version status = %d, want 404", name, rec.Code)
		}
		if rec := get(h, "/tiles/v/v1/3/1/1.pbf"); rec.Code != http.StatusOK {
			t.Errorf("%s: pinned version status = %d, want 200", name, rec.Code)
		}
	}
	if n := up.count("/planet/v1/3/1/1.pbf"); n != 1 {
		t.Errorf("upstream tile fetched %d times, want 1", n)
	}
}

// TestRetiredVersionIsReplaced retires the pinned version upstream: a new
// tile makes the proxy pin the current one, and a page that still holds the
// old URLs keeps working, also after a restart.
func TestRetiredVersionIsReplaced(t *testing.T) {
	up := newUpstream(t)
	dir := t.TempDir()
	p := newProxy(t, up, dir)
	h := p.Handler()
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	cached := get(h, "/tiles/v/v1/3/1/1.pbf").Body.String()

	up.version.Store("v2")
	up.retire.Store(true)
	var wg sync.WaitGroup
	for y := range 8 {
		wg.Go(func() {
			target := fmt.Sprintf("/tiles/v/v1/3/2/%d.pbf", y)
			want := fmt.Sprintf("tile:/planet/v2/3/2/%d.pbf", y)
			if rec := get(h, target); rec.Code != http.StatusOK || rec.Body.String() != want {
				t.Errorf("%s: status %d, body %q, want 200 and %q", target, rec.Code, rec.Body, want)
			}
		})
	}
	wg.Wait()
	if n := up.count("/planet"); n != 2 {
		t.Errorf("version document fetched %d times, want 2 (start and retirement)", n)
	}

	for name, h := range map[string]http.Handler{"same process": h, "after restart": newProxy(t, up, dir).Handler()} {
		if rec := get(h, "/tiles/planet.json"); !strings.Contains(rec.Body.String(), "/tiles/v/v2/") {
			t.Errorf("%s: TileJSON = %s, want v2", name, rec.Body)
		}
		for version, cacheControl := range map[string]string{"v1": shortCache, "v2": immutableCache} {
			rec := get(h, "/tiles/v/"+version+"/3/1/1.pbf")
			if rec.Code != http.StatusOK || rec.Body.String() != cached {
				t.Errorf("%s: cached tile by %s URL: status %d, body %q", name, version, rec.Code, rec.Body)
			}
			if got := rec.Header().Get("Cache-Control"); got != cacheControl {
				t.Errorf("%s: %s URL Cache-Control = %q, want %q", name, version, got, cacheControl)
			}
		}
		if rec := get(h, "/tiles/v/v0/3/1/1.pbf"); rec.Code != http.StatusNotFound {
			t.Errorf("%s: never pinned version status = %d, want 404", name, rec.Code)
		}
	}
}

// TestMissingTileChecksVersionOnce checks that a tile the current version
// does not have stays a 404 and does not refetch the version document each
// time.
func TestMissingTileChecksVersionOnce(t *testing.T) {
	up := newUpstream(t)
	clock := time.Unix(1000, 0)
	p := newProxyWith(t, up, t.TempDir(), func(c *Config) { c.Now = func() time.Time { return clock } })
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if rec := get(p.Handler(), "/tiles/v/v1/8/8/8.pbf"); rec.Code != http.StatusNotFound {
			t.Errorf("status = %d, want 404", rec.Code)
		}
	}
	if n := up.count("/planet"); n != 2 {
		t.Errorf("version document fetched %d times, want 2 (start and one check)", n)
	}
	clock = clock.Add(recheckAfter)
	get(p.Handler(), "/tiles/v/v1/8/8/8.pbf")
	if n := up.count("/planet"); n != 3 {
		t.Errorf("version document fetched %d times after the wait, want 3", n)
	}
}

func TestEmptyTileCachedNotRefetched(t *testing.T) {
	up := newUpstream(t)
	h := newProxy(t, up, t.TempDir()).Handler()

	for i := range 3 {
		get(h, "/tiles/planet.json")
		rec := get(h, "/tiles/v/v1/9/9/9.pbf")
		if rec.Code != http.StatusNoContent || rec.Body.Len() != 0 {
			t.Fatalf("request %d: status = %d, body %d bytes, want empty 204", i, rec.Code, rec.Body.Len())
		}
	}
	if n := up.count("/planet/v1/9/9/9.pbf"); n != 1 {
		t.Errorf("upstream empty tile fetched %d times, want 1", n)
	}
}

func TestServesFromCacheWhenUpstreamDown(t *testing.T) {
	up := newUpstream(t)
	h := newProxy(t, up, t.TempDir()).Handler()
	paths := []string{
		"/tiles/planet.json",
		"/tiles/v/v1/14/2620/6330.pbf",
		"/tiles/fonts/Noto%20Sans%20Regular/0-255.pbf",
		"/tiles/sprites/ofm_f/ofm.json",
	}
	want := make(map[string]string)
	for _, p := range paths {
		rec := get(h, p)
		if rec.Code != http.StatusOK {
			t.Fatalf("warm %s: status %d", p, rec.Code)
		}
		want[p] = rec.Body.String()
	}

	up.down.Store(true)
	before := up.total()
	for _, p := range paths {
		rec := get(h, p)
		if rec.Code != http.StatusOK || rec.Body.String() != want[p] {
			t.Errorf("%s with upstream down: status %d, body changed = %v", p, rec.Code, rec.Body.String() != want[p])
		}
	}
	if up.total() != before {
		t.Error("cache hits reached the upstream")
	}

	if ct := get(h, paths[1]).Header().Get("Content-Type"); ct != mvtType {
		t.Errorf("tile content type = %q, want %q", ct, mvtType)
	}
}

func TestColdMissWithUpstreamDownIs502(t *testing.T) {
	up := newUpstream(t)
	dir := t.TempDir()
	p := newProxy(t, up, dir)
	h := p.Handler()
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	up.down.Store(true)

	for _, target := range []string{
		"/tiles/v/v1/12/600/1500.pbf",
		"/tiles/fonts/Noto%20Sans%20Bold/0-255.pbf",
		"/tiles/sprites/ofm_f/ofm.png",
	} {
		if rec := get(h, target); rec.Code != http.StatusBadGateway {
			t.Errorf("%s: status = %d, want 502", target, rec.Code)
		}
	}

	if rec := get(newProxy(t, up, t.TempDir()).Handler(), "/tiles/planet.json"); rec.Code != http.StatusBadGateway {
		t.Errorf("cold TileJSON status = %d, want 502", rec.Code)
	}
}

// TestColdStart drives the warmer against a proxy whose upstream starts
// down with an empty cache: it becomes ready but cold, serves without
// claiming to be warm, and is warm once the upstream answers.
func TestColdStart(t *testing.T) {
	up := newUpstream(t)
	up.down.Store(true)
	p := newProxy(t, up, t.TempDir())

	items := append(warm.Tiles(warm.BBox{}, -1, 2), warm.Assets([]string{"Noto Sans Regular"}, "sprites/ofm_f/ofm")...)
	w := warm.New(p, items)
	h := httpx.NewServer(":0", p.Handler(), w.Ready).Handler
	readyz := func() int { return get(h, "/readyz").Code }

	var states []warm.State
	w.Sleep = func(context.Context, time.Duration) error {
		states = append(states, w.State())
		wantReady := http.StatusServiceUnavailable
		if w.State() == warm.Cold {
			wantReady = http.StatusOK
			if rec := get(h, "/tiles/planet.json"); rec.Code != http.StatusBadGateway {
				t.Errorf("TileJSON while cold: status %d, want 502", rec.Code)
			}
		}
		if got := readyz(); got != wantReady {
			t.Errorf("%s: /readyz = %d, want %d", w.State(), got, wantReady)
		}
		if len(states) == 5 {
			up.down.Store(false)
		}
		return nil
	}

	if err := w.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	want := []warm.State{warm.Warming, warm.Warming, warm.Cold, warm.Cold, warm.Cold}
	if !slices.Equal(states, want) {
		t.Errorf("states while the upstream was down = %v, want %v", states, want)
	}
	if w.State() != warm.Warm || readyz() != http.StatusOK {
		t.Errorf("after the upstream answers: state %s, /readyz %d, want warm and 200", w.State(), readyz())
	}
	for _, it := range items {
		key := it.Asset
		if key == "" {
			key = TileKey(it.Z, it.X, it.Y)
		}
		if _, ok := p.cache.Size(key); !ok {
			t.Errorf("%s not cached after warm", key)
		}
	}
}

func TestPathTraversalRejected(t *testing.T) {
	up := newUpstream(t)
	dir := t.TempDir()
	p := newProxy(t, up, dir)
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	h := p.Handler()
	before := up.total()

	for _, target := range []string{
		"/tiles/fonts/..%2F..%2Fetc/0-255.pbf",
		"/tiles/fonts/%2e%2e/0-255.pbf",
		"/tiles/fonts/a%2Fb/0-255.pbf",
		"/tiles/fonts/%2Fetc/0-255.pbf",
		"/tiles/fonts/Noto%20Sans%20Regular/..%2F..%2Fx.pbf",
		"/tiles/sprites/../../etc/passwd",
		"/tiles/sprites/%2e%2e/%2e%2e/etc/passwd",
		"/tiles/sprites/..%2f..%2fetc/passwd",
		"/tiles/sprites//etc/passwd",
		"/tiles/sprites/a/%2e%2e/b",
		"/tiles/v/..%2Fx/1/0/0.pbf",
	} {
		if rec := get(h, target); rec.Code < 300 {
			t.Errorf("%s: status = %d, want a rejection", target, rec.Code)
		}
	}
	if up.total() != before {
		t.Error("a rejected path reached the upstream")
	}
}

func TestTileParamsValidated(t *testing.T) {
	up := newUpstream(t)
	p := newProxy(t, up, t.TempDir())
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatalf("Bootstrap: %v", err)
	}
	h := p.Handler()
	for _, target := range []string{
		"/tiles/v/v1/2/4/0.pbf",
		"/tiles/v/v1/2/0/0.png",
		"/tiles/v/v1/x/0/0.pbf",
		"/tiles/v/v1/2/-1/0.pbf",
	} {
		if rec := get(h, target); rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status = %d, want 400", target, rec.Code)
		}
	}
}

func TestZoomAboveMaxzoomRejectedWithoutUpstream(t *testing.T) {
	up := newUpstream(t)
	p := newProxy(t, up, t.TempDir())
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := p.Handler()
	before := up.total()

	for _, target := range []string{"/tiles/v/v1/15/0/0.pbf", "/tiles/v/v1/22/5/5.pbf"} {
		if rec := get(h, target); rec.Code != http.StatusNotFound {
			t.Errorf("%s: status = %d, want 404", target, rec.Code)
		}
	}
	if up.total() != before {
		t.Error("an out-of-range zoom reached the upstream")
	}
	if rec := get(h, "/tiles/v/v1/14/1/1.pbf"); rec.Code != http.StatusOK {
		t.Errorf("z14 status = %d, want 200", rec.Code)
	}
}

func TestMaxZoomLoadedFromCacheAfterRestart(t *testing.T) {
	up := newUpstream(t)
	dir := t.TempDir()
	if err := newProxy(t, up, dir).Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	up.down.Store(true)
	h := newProxy(t, up, dir).Handler()
	if rec := get(h, "/tiles/v/v1/15/0/0.pbf"); rec.Code != http.StatusNotFound {
		t.Errorf("status = %d, want 404 with the upstream down", rec.Code)
	}
}

func TestOnDemandBudget(t *testing.T) {
	up := newUpstream(t)
	dir := t.TempDir()
	warmKey := TileKey(3, 0, 0)
	mutate := func(c *Config) {
		c.OnDemandBudget = 60
		c.IsWarm = func(k string) bool { return k == warmKey }
	}
	p := newProxyWith(t, up, dir, mutate)
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := p.Handler()

	// Each fake tile body is 25 bytes, so two fit in the 60 byte budget.
	for _, tile := range []string{"3/1/1", "3/1/2", "3/1/3", "3/0/0"} {
		rec := get(h, "/tiles/v/v1/"+tile+".pbf")
		if rec.Code != http.StatusOK || rec.Body.Len() != 25 {
			t.Fatalf("%s: status %d, %d bytes, want 200 and 25 bytes", tile, rec.Code, rec.Body.Len())
		}
	}
	for key, want := range map[string]bool{
		TileKey(3, 1, 1): true, TileKey(3, 1, 2): true, TileKey(3, 1, 3): false, warmKey: true,
	} {
		if _, ok := p.cache.Size(key); ok != want {
			t.Errorf("%s stored = %v, want %v", key, ok, want)
		}
	}
	if got := p.onDemand.used.Load(); got != 50 {
		t.Errorf("on-demand bytes = %d, want 50 (warm entry excluded)", got)
	}

	if got := newProxyWith(t, up, dir, mutate).onDemand.used.Load(); got != 50 {
		t.Errorf("after restart on-demand bytes = %d, want 50", got)
	}
}

// TestFailedWritesReturnTheirBudget fails more writes than the budget holds,
// then checks that a good write is still stored.
func TestFailedWritesReturnTheirBudget(t *testing.T) {
	up := newUpstream(t)
	dir := t.TempDir()
	p := newProxyWith(t, up, dir, func(c *Config) { c.OnDemandBudget = 60 })
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	h := p.Handler()

	readOnly := filepath.Join(dir, "tiles", "4", "1")
	if err := os.MkdirAll(readOnly, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(readOnly, 0o555); err != nil {
		t.Fatal(err)
	}
	// Each fake tile body is 25 bytes.
	for y := range 5 {
		get(h, fmt.Sprintf("/tiles/v/v1/4/1/%d.pbf", y))
		if _, ok := p.cache.Size(TileKey(4, 1, y)); ok {
			t.Fatalf("tile %d was stored although its write must fail", y)
		}
	}
	if got := p.onDemand.used.Load(); got != 0 {
		t.Errorf("on-demand bytes after failed writes = %d, want 0", got)
	}

	if rec := get(h, "/tiles/v/v1/3/1/1.pbf"); rec.Code != http.StatusOK {
		t.Fatalf("good write status = %d, want 200", rec.Code)
	}
	if _, ok := p.cache.Size(TileKey(3, 1, 1)); !ok {
		t.Error("a good write after the failed ones was not stored")
	}
}

func TestFailFastAfterConsecutiveFailures(t *testing.T) {
	up := newUpstream(t)
	clock := time.Unix(1000, 0)
	p := newProxyWith(t, up, t.TempDir(), func(c *Config) {
		c.Now = func() time.Time { return clock }
		c.FailWindow = 10 * time.Second
	})
	h := p.Handler()
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if rec := get(h, "/tiles/v/v1/3/1/1.pbf"); rec.Code != http.StatusOK {
		t.Fatalf("warm-up tile status = %d", rec.Code)
	}

	up.down.Store(true)
	before := up.total()
	for i := range failThreshold {
		if rec := get(h, "/tiles/v/v1/4/1/"+string(rune('0'+i))+".pbf"); rec.Code != http.StatusBadGateway {
			t.Fatalf("miss %d status = %d, want 502", i, rec.Code)
		}
	}
	if got := up.total() - before; got != failThreshold {
		t.Fatalf("upstream hits while failing = %d, want %d", got, failThreshold)
	}

	if rec := get(h, "/tiles/v/v1/4/2/2.pbf"); rec.Code != http.StatusBadGateway {
		t.Errorf("fail-fast status = %d, want 502", rec.Code)
	}
	if rec := get(h, "/tiles/v/v1/3/1/1.pbf"); rec.Code != http.StatusOK {
		t.Errorf("cached tile status = %d during the window, want 200", rec.Code)
	}
	if got := up.total() - before; got != failThreshold {
		t.Errorf("upstream was hit during the fail-fast window (%d hits)", got)
	}

	clock = clock.Add(11 * time.Second)
	up.down.Store(false)
	if rec := get(h, "/tiles/v/v1/4/2/2.pbf"); rec.Code != http.StatusOK {
		t.Errorf("after the window status = %d, want 200", rec.Code)
	}
}

type deadlineRecorder struct {
	base     http.RoundTripper
	mu       sync.Mutex
	deadline map[string]time.Duration
}

func (d *deadlineRecorder) RoundTrip(r *http.Request) (*http.Response, error) {
	d.mu.Lock()
	if dl, ok := r.Context().Deadline(); ok {
		d.deadline[r.URL.Path] = time.Until(dl)
	}
	d.mu.Unlock()
	return d.base.RoundTrip(r)
}

// TestOnDemandFetchHasShortDeadline checks that client-triggered fetches
// carry the short timeout and warm fetches do not.
func TestOnDemandFetchHasShortDeadline(t *testing.T) {
	up := newUpstream(t)
	rec := &deadlineRecorder{base: http.DefaultTransport, deadline: map[string]time.Duration{}}
	p := newProxyWith(t, up, t.TempDir(), func(c *Config) {
		c.Client = &http.Client{Transport: rec}
		c.OnDemandTimeout = 3 * time.Second
	})
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Tile(context.Background(), 3, 1, 1); err != nil {
		t.Fatal(err)
	}
	if _, ok := rec.deadline["/planet/v1/3/1/1.pbf"]; ok {
		t.Error("warm fetch has a deadline")
	}

	get(p.Handler(), "/tiles/v/v1/3/2/2.pbf")
	d, ok := rec.deadline["/planet/v1/3/2/2.pbf"]
	if !ok || d <= 0 || d > 3*time.Second {
		t.Errorf("on-demand deadline = %v (set %v), want within 3s", d, ok)
	}
}

func TestOnDemandWaitsForSlotAndGivesUp(t *testing.T) {
	up := newUpstream(t)
	p := newProxyWith(t, up, t.TempDir(), func(c *Config) { c.OnDemandConcurrency = 2 })
	for range cap(p.slots) {
		p.slots <- struct{}{}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	if _, err := p.demandGet(ctx, "/planet"); !errors.Is(err, context.Canceled) {
		t.Errorf("demandGet with no free slot = %v, want context.Canceled", err)
	}
	if up.total() != 0 {
		t.Error("a fetch ran without a slot")
	}
}

func TestNosniffHeader(t *testing.T) {
	up := newUpstream(t)
	h := newProxy(t, up, t.TempDir()).Handler()
	for _, target := range []string{"/tiles/planet.json", "/tiles/v/v1/3/1/1.pbf", "/tiles/fonts/%2e%2e/0-255.pbf"} {
		if got := get(h, target).Header().Get("X-Content-Type-Options"); got != "nosniff" {
			t.Errorf("%s: X-Content-Type-Options = %q", target, got)
		}
	}
}
