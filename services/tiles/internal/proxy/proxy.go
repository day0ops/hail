// Package proxy serves OpenFreeMap vector tiles, glyphs, sprites and the
// TileJSON from a disk cache, fetching from the upstream only on a miss. The
// browser only ever talks to this proxy, and the upstream planet version is
// pinned on first use so cached tiles stay consistent. The pin moves only when
// the upstream retires that version; tiles cached before then are kept.
package proxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/tiles/internal/cache"
)

const (
	tileJSONKey = "planet.json"
	versionKey  = "version"
	// retiredKey lists the versions pinned before, one per line.
	retiredKey = "retired"

	// maxBody bounds one upstream response held in memory.
	maxBody = 32 << 20

	mvtType = "application/vnd.mapbox-vector-tile"

	immutableCache = "public, max-age=31536000, immutable"
	shortCache     = "public, max-age=300"
)

const (
	defaultOnDemandConcurrency = 4
	defaultOnDemandTimeout     = 3 * time.Second
	defaultFailWindow          = 10 * time.Second
	// failThreshold is the consecutive on-demand upstream failures that
	// open the fail-fast window.
	failThreshold = 3
	// recheckAfter spaces the version checks caused by tiles the current
	// version does not have.
	recheckAfter = time.Minute
	// fallbackMaxZoom applies when the upstream TileJSON has no maxzoom.
	fallbackMaxZoom = 22
)

var (
	errNotFound    = errors.New("proxy: not found upstream")
	errCircuitOpen = errors.New("proxy: upstream recently failing")

	versionRE    = regexp.MustCompile(`^[A-Za-z0-9_.-]+$`)
	fontStackRE  = regexp.MustCompile(`^[A-Za-z0-9 _-]+$`)
	glyphRangeRE = regexp.MustCompile(`^\d+-\d+\.pbf$`)
)

// Config configures a Proxy.
type Config struct {
	// Upstream is the OpenFreeMap origin, e.g. https://tiles.openfreemap.org.
	Upstream string
	// PublicURL is the origin browsers use to reach this proxy.
	PublicURL string
	// Client is used for upstream requests.
	Client *http.Client

	// IsWarm reports whether a cache key belongs to the warm set. Warm
	// entries are always stored and never count against OnDemandBudget.
	IsWarm func(key string) bool
	// OnDemandBudget is the byte budget for entries stored because a client
	// asked for them. Past it, misses are proxied but not stored.
	OnDemandBudget int64
	// OnDemandConcurrency bounds concurrent upstream fetches triggered by
	// client requests (default 4).
	OnDemandConcurrency int
	// OnDemandTimeout bounds one such fetch, including the wait for a slot
	// (default 3s). Warm fetches use the Client's own timeout.
	OnDemandTimeout time.Duration
	// FailWindow is how long client-triggered fetches fail fast after
	// failThreshold consecutive upstream failures (default 10s).
	FailWindow time.Duration
	// Now is the clock; defaults to time.Now.
	Now func() time.Time
}

// Proxy is the caching tile proxy. It implements warm.Target.
type Proxy struct {
	cfg   Config
	cache *cache.Cache

	mu      sync.RWMutex
	version string
	retired []string

	repinMu   sync.Mutex
	nextCheck time.Time // guarded by repinMu

	maxZoom   atomic.Int32 // -1 until the TileJSON is known
	onDemand  budget
	slots     chan struct{}
	brk       breaker
	warmSrc   source
	demandSrc source
}

// fetcher gets an upstream path.
type fetcher func(ctx context.Context, escapedPath string) ([]byte, error)

// source is how a caller reaches the upstream: warm callers use the plain
// client and store everything, client requests are limited, fail fast and
// store within the budget.
type source struct {
	get fetcher
	// budgeted entries count against OnDemandBudget unless they are warm-set
	// keys.
	budgeted bool
}

// budget is the byte count of stored on-demand entries. It implements
// cache.Admission.
type budget struct {
	limit int64
	used  atomic.Int64
}

// breaker opens for a window after consecutive failures.
type breaker struct {
	mu        sync.Mutex
	fails     int
	openUntil time.Time
}

func (b *breaker) allow(now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return !now.Before(b.openUntil)
}

func (b *breaker) record(ok bool, now time.Time, window time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok {
		b.fails = 0
		return
	}
	b.fails++
	if b.fails >= failThreshold {
		b.openUntil = now.Add(window)
	}
}

// upstreamError is a non-success upstream HTTP status.
type upstreamError struct {
	status int
	path   string
}

func (e *upstreamError) Error() string {
	return fmt.Sprintf("proxy: upstream get %s: status %d", e.path, e.status)
}

// UpstreamStatus returns the HTTP status the upstream answered with.
func (e *upstreamError) UpstreamStatus() int { return e.status }

func (e *upstreamError) Is(target error) bool {
	return target == errNotFound && e.status == http.StatusNotFound
}

// TileKey is the cache key of a vector tile.
func TileKey(z, x, y int) string { return fmt.Sprintf("tiles/%d/%d/%d.pbf", z, x, y) }

// New returns a Proxy over c, restoring the pinned version from the cache.
func New(cfg Config, c *cache.Cache) (*Proxy, error) {
	cfg.Upstream = strings.TrimRight(cfg.Upstream, "/")
	cfg.PublicURL = strings.TrimRight(cfg.PublicURL, "/")
	if cfg.OnDemandConcurrency <= 0 {
		cfg.OnDemandConcurrency = defaultOnDemandConcurrency
	}
	if cfg.OnDemandTimeout <= 0 {
		cfg.OnDemandTimeout = defaultOnDemandTimeout
	}
	if cfg.FailWindow <= 0 {
		cfg.FailWindow = defaultFailWindow
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	p := &Proxy{cfg: cfg, cache: c, slots: make(chan struct{}, cfg.OnDemandConcurrency)}
	p.maxZoom.Store(-1)
	p.onDemand.limit = cfg.OnDemandBudget
	p.warmSrc = source{get: p.get}
	p.demandSrc = source{get: p.demandGet, budgeted: true}

	v, err := c.Get(versionKey)
	switch {
	case err == nil:
		p.version = strings.TrimSpace(string(v))
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("proxy: read pinned version: %w", err)
	}
	old, err := c.Get(retiredKey)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("proxy: read retired versions: %w", err)
	}
	p.retired = strings.Fields(string(old))
	if tj, err := c.Get(tileJSONKey); err == nil {
		p.setMaxZoom(tj)
	}
	if err := c.Walk(func(key string, size int64) {
		if key != tileJSONKey && key != versionKey && key != retiredKey && !p.isWarm(key) {
			p.onDemand.used.Add(size)
		}
	}); err != nil {
		return nil, err
	}
	return p, nil
}

func (p *Proxy) isWarm(key string) bool { return p.cfg.IsWarm != nil && p.cfg.IsWarm(key) }

// Reserve takes size bytes of the on-demand budget, or returns false when
// they do not fit.
func (b *budget) Reserve(size int) bool {
	for {
		cur := b.used.Load()
		if cur+int64(size) > b.limit {
			return false
		}
		if b.used.CompareAndSwap(cur, cur+int64(size)) {
			return true
		}
	}
}

// Release returns size bytes to the on-demand budget.
func (b *budget) Release(size int) { b.used.Add(-int64(size)) }

// demandGet is the upstream fetch for client requests: it fails fast while
// the upstream is failing, limits concurrency and applies a short timeout.
func (p *Proxy) demandGet(ctx context.Context, escapedPath string) ([]byte, error) {
	if !p.brk.allow(p.cfg.Now()) {
		return nil, errCircuitOpen
	}
	ctx, cancel := context.WithTimeout(ctx, p.cfg.OnDemandTimeout)
	defer cancel()
	select {
	case p.slots <- struct{}{}:
		defer func() { <-p.slots }()
	case <-ctx.Done():
		return nil, fmt.Errorf("proxy: waiting for an upstream slot: %w", ctx.Err())
	}
	data, err := p.get(ctx, escapedPath)
	p.brk.record(!isUpstreamFailure(err), p.cfg.Now(), p.cfg.FailWindow)
	return data, err
}

// isUpstreamFailure is true for transport errors and 5xx; a 404 or other 4xx
// means the upstream is reachable.
func isUpstreamFailure(err error) bool {
	if err == nil {
		return false
	}
	var ue *upstreamError
	return !errors.As(err, &ue) || ue.status >= 500
}

func (p *Proxy) setMaxZoom(tileJSON []byte) {
	var tj struct {
		MaxZoom *int `json:"maxzoom"`
	}
	mz := fallbackMaxZoom
	if json.Unmarshal(tileJSON, &tj) == nil && tj.MaxZoom != nil {
		mz = min(*tj.MaxZoom, fallbackMaxZoom)
	}
	p.maxZoom.Store(int32(mz))
}

// knownMaxZoom returns the TileJSON maxzoom, loading the TileJSON if needed.
func (p *Proxy) knownMaxZoom(ctx context.Context) (int, error) {
	if mz := p.maxZoom.Load(); mz >= 0 {
		return int(mz), nil
	}
	if _, err := p.ensureTileJSON(ctx, p.demandSrc); err != nil {
		return 0, err
	}
	return int(p.maxZoom.Load()), nil
}

func (p *Proxy) pinned() string {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.version
}

// isRetired reports whether v was pinned before the current version.
func (p *Proxy) isRetired(v string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return slices.Contains(p.retired, v)
}

// repin is called when the upstream has no tile for version old. If the
// upstream has moved on, it pins the new version. It returns the version to
// use, which is old when nothing changed.
func (p *Proxy) repin(ctx context.Context, src source, old string) (string, error) {
	p.repinMu.Lock()
	defer p.repinMu.Unlock()
	if v := p.pinned(); v != old {
		return v, nil
	}
	if p.cfg.Now().Before(p.nextCheck) {
		return old, nil
	}
	body, err := src.get(ctx, "/planet")
	if err != nil {
		return "", fmt.Errorf("proxy: check upstream version: %w", err)
	}
	v, err := upstreamVersion(body, p.cfg.Upstream)
	if err != nil {
		return "", err
	}
	if v == old {
		p.nextCheck = p.cfg.Now().Add(recheckAfter)
		return old, nil
	}

	p.mu.RLock()
	retired := append(slices.DeleteFunc(slices.Clone(p.retired), func(r string) bool { return r == v }), old)
	p.mu.RUnlock()
	// The version goes last: until it is written, a restart repeats the switch.
	for _, e := range []struct{ key, data string }{
		{retiredKey, strings.Join(retired, "\n")},
		{tileJSONKey, string(body)},
		{versionKey, v},
	} {
		if err := p.cache.Put(e.key, []byte(e.data)); err != nil {
			return "", err
		}
	}
	p.mu.Lock()
	p.version, p.retired = v, retired
	p.mu.Unlock()
	p.setMaxZoom(body)
	log.Printf("tiles: upstream retired version %s, pinned %s", old, v)
	return v, nil
}

// Handler returns the HTTP handler for the /tiles/ routes.
func (p *Proxy) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /tiles/planet.json", p.serveTileJSON)
	mux.HandleFunc("GET /tiles/v/{version}/{z}/{x}/{file}", p.serveTile)
	mux.HandleFunc("GET /tiles/fonts/{stack}/{file}", p.serveFont)
	mux.HandleFunc("GET /tiles/sprites/{path...}", p.serveSprite)
	return nosniff(mux)
}

func nosniff(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		h.ServeHTTP(w, r)
	})
}

// Bootstrap caches the upstream TileJSON and pins its version unless both
// are already stored.
func (p *Proxy) Bootstrap(ctx context.Context) error {
	if p.pinned() != "" {
		if _, ok := p.cache.Size(tileJSONKey); ok {
			return nil
		}
	}
	_, err := p.ensureTileJSON(ctx, p.warmSrc)
	return err
}

func (p *Proxy) ensureTileJSON(ctx context.Context, src source) ([]byte, error) {
	data, err := p.cache.Do(tileJSONKey, func() ([]byte, error) {
		body, err := src.get(ctx, "/planet")
		if err != nil {
			return nil, err
		}
		v, err := upstreamVersion(body, p.cfg.Upstream)
		if err != nil {
			return nil, err
		}
		if p.pinned() == "" {
			if err := p.cache.Put(versionKey, []byte(v)); err != nil {
				return nil, err
			}
			p.mu.Lock()
			p.version = v
			p.mu.Unlock()
			log.Printf("tiles: pinned upstream version %s", v)
		}
		return body, nil
	})
	if err != nil {
		return nil, fmt.Errorf("proxy: tilejson: %w", err)
	}
	if p.maxZoom.Load() < 0 {
		p.setMaxZoom(data)
	}
	return data, nil
}

// upstreamVersion extracts the planet version from the first tile URL
// template of a TileJSON.
func upstreamVersion(tileJSON []byte, upstream string) (string, error) {
	var tj struct {
		Tiles []string `json:"tiles"`
	}
	if err := json.Unmarshal(tileJSON, &tj); err != nil {
		return "", fmt.Errorf("decode tilejson: %w", err)
	}
	if len(tj.Tiles) == 0 {
		return "", errors.New("tilejson has no tiles")
	}
	rest, ok := strings.CutPrefix(tj.Tiles[0], upstream+"/planet/")
	if !ok {
		return "", fmt.Errorf("unexpected tile url %q", tj.Tiles[0])
	}
	v, _, ok := strings.Cut(rest, "/")
	if !ok || !versionRE.MatchString(v) {
		return "", fmt.Errorf("no version in tile url %q", tj.Tiles[0])
	}
	return v, nil
}

// Tile caches one vector tile for the warm set and returns its size.
func (p *Proxy) Tile(ctx context.Context, z, x, y int) (int64, error) {
	if _, err := p.tile(ctx, z, x, y, p.warmSrc); err != nil {
		return 0, err
	}
	n, _ := p.cache.Size(TileKey(z, x, y))
	return n, nil
}

func (p *Proxy) tile(ctx context.Context, z, x, y int, src source) ([]byte, error) {
	if p.pinned() == "" {
		if _, err := p.ensureTileJSON(ctx, src); err != nil {
			return nil, err
		}
	}
	v := p.pinned()
	key := TileKey(z, x, y)
	get := func(v string) ([]byte, error) {
		return src.get(ctx, fmt.Sprintf("/planet/%s/%d/%d/%d.pbf", v, z, x, y))
	}
	return p.do(key, src, func() ([]byte, error) {
		data, err := get(v)
		if !errors.Is(err, errNotFound) {
			return data, err
		}
		current, repinErr := p.repin(ctx, src, v)
		if repinErr != nil {
			return nil, repinErr
		}
		if current == v {
			return nil, err
		}
		return get(current)
	})
}

// do returns the entry for key, storing it gzipped on a miss.
func (p *Proxy) do(key string, src source, fetch func() ([]byte, error)) ([]byte, error) {
	fetchPacked := func() ([]byte, error) {
		data, err := fetch()
		if err != nil {
			return nil, err
		}
		return pack(key, data), nil
	}
	if src.budgeted && !p.isWarm(key) {
		return p.cache.DoWith(key, fetchPacked, &p.onDemand)
	}
	return p.cache.Do(key, fetchPacked)
}

// Asset caches a glyph range or sprite file for the warm set by its cache
// key (also its upstream path) and returns its size.
func (p *Proxy) Asset(ctx context.Context, key string) (int64, error) {
	if _, err := p.asset(ctx, key, p.warmSrc); err != nil {
		return 0, err
	}
	n, _ := p.cache.Size(key)
	return n, nil
}

func (p *Proxy) asset(ctx context.Context, key string, src source) ([]byte, error) {
	if !cache.ValidKey(key) {
		return nil, fmt.Errorf("%w: %q", cache.ErrInvalidKey, key)
	}
	return p.do(key, src, func() ([]byte, error) {
		// url.URL escapes the font stack's spaces.
		u := url.URL{Path: "/" + key}
		return src.get(ctx, u.EscapedPath())
	})
}

// get fetches an upstream path. A 204 or an empty 200 is an empty entry;
// any other non-200 is an *upstreamError (a 404 matches errNotFound).
func (p *Proxy) get(ctx context.Context, escapedPath string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.cfg.Upstream+escapedPath, nil)
	if err != nil {
		return nil, fmt.Errorf("proxy: build request: %w", err)
	}
	resp, err := p.cfg.Client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("proxy: upstream get %s: %w", escapedPath, err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNoContent:
		return []byte{}, nil
	default:
		return nil, &upstreamError{status: resp.StatusCode, path: escapedPath}
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("proxy: upstream read %s: %w", escapedPath, err)
	}
	if len(body) > maxBody {
		return nil, fmt.Errorf("proxy: upstream %s exceeds %d bytes", escapedPath, maxBody)
	}
	return body, nil
}

func (p *Proxy) serveTileJSON(w http.ResponseWriter, r *http.Request) {
	data, err := p.ensureTileJSON(detach(r), p.demandSrc)
	if err != nil {
		writeFetchError(w, err)
		return
	}
	out, err := rewriteTileJSON(data, p.cfg.PublicURL, p.pinned())
	if err != nil {
		log.Printf("tiles: rewrite tilejson: %v", err)
		httpx.WriteError(w, http.StatusBadGateway, "bad_upstream", "upstream tilejson is malformed")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", shortCache)
	_, _ = w.Write(out)
}

// rewriteTileJSON points the TileJSON's tile template at the proxy.
func rewriteTileJSON(data []byte, publicURL, version string) ([]byte, error) {
	var tj map[string]json.RawMessage
	if err := json.Unmarshal(data, &tj); err != nil {
		return nil, fmt.Errorf("decode tilejson: %w", err)
	}
	tiles, err := json.Marshal([]string{publicURL + "/tiles/v/" + version + "/{z}/{x}/{y}.pbf"})
	if err != nil {
		return nil, fmt.Errorf("encode tiles: %w", err)
	}
	tj["tiles"] = tiles
	return json.Marshal(tj)
}

func (p *Proxy) serveTile(w http.ResponseWriter, r *http.Request) {
	z, x, y, ok := parseTileParams(r)
	if !ok {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_tile", "tile path must be {z}/{x}/{y}.pbf")
		return
	}
	// A page opened before a version was retired keeps asking for it, and gets
	// the current tiles.
	v := r.PathValue("version")
	if v != p.pinned() && !p.isRetired(v) {
		httpx.WriteError(w, http.StatusNotFound, "unknown_version", "tile version is not the pinned version")
		return
	}
	mz, err := p.knownMaxZoom(detach(r))
	if err != nil {
		writeFetchError(w, err)
		return
	}
	if z > mz {
		httpx.WriteError(w, http.StatusNotFound, "zoom_out_of_range", "tile zoom is above the tileset maxzoom")
		return
	}
	data, err := p.tile(detach(r), z, x, y, p.demandSrc)
	if err != nil {
		writeFetchError(w, err)
		return
	}
	cacheControl := immutableCache
	if v != p.pinned() {
		cacheControl = shortCache
	}
	w.Header().Set("Cache-Control", cacheControl)
	if len(data) == 0 {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	writeEntry(w, r, TileKey(z, x, y), mvtType, data)
}

func parseTileParams(r *http.Request) (z, x, y int, ok bool) {
	ys, found := strings.CutSuffix(r.PathValue("file"), ".pbf")
	if !found {
		return 0, 0, 0, false
	}
	z, errZ := strconv.Atoi(r.PathValue("z"))
	x, errX := strconv.Atoi(r.PathValue("x"))
	y, errY := strconv.Atoi(ys)
	if errZ != nil || errX != nil || errY != nil || z < 0 || z > 22 || x < 0 || y < 0 {
		return 0, 0, 0, false
	}
	n := 1 << z
	return z, x, y, x < n && y < n
}

func (p *Proxy) serveFont(w http.ResponseWriter, r *http.Request) {
	stack, file := r.PathValue("stack"), r.PathValue("file")
	if !fontStackRE.MatchString(stack) || !glyphRangeRE.MatchString(file) {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_font", "font path must be {fontstack}/{start}-{end}.pbf")
		return
	}
	p.serveAsset(w, r, "fonts/"+stack+"/"+file)
}

func (p *Proxy) serveSprite(w http.ResponseWriter, r *http.Request) {
	rel := r.PathValue("path")
	if !cache.ValidKey(rel) {
		httpx.WriteError(w, http.StatusBadRequest, "invalid_sprite", "invalid sprite path")
		return
	}
	p.serveAsset(w, r, "sprites/"+rel)
}

func (p *Proxy) serveAsset(w http.ResponseWriter, r *http.Request, key string) {
	data, err := p.asset(detach(r), key, p.demandSrc)
	if err != nil {
		writeFetchError(w, err)
		return
	}
	ct := mime.TypeByExtension(path.Ext(key))
	if ct == "" {
		ct = "application/x-protobuf"
	}
	w.Header().Set("Cache-Control", "public, max-age=86400")
	writeEntry(w, r, key, ct, data)
}

// detach keeps a shared in-flight fetch alive when its first requester
// disconnects; the upstream client's timeout still bounds it.
func detach(r *http.Request) context.Context {
	return context.WithoutCancel(r.Context())
}

func writeFetchError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, errNotFound):
		httpx.WriteError(w, http.StatusNotFound, "not_found", "not found upstream")
	case errors.Is(err, errCircuitOpen):
		httpx.WriteError(w, http.StatusBadGateway, "upstream_unavailable", "upstream unavailable and not cached")
	case errors.Is(err, cache.ErrInvalidKey):
		httpx.WriteError(w, http.StatusBadRequest, "invalid_path", "invalid path")
	default:
		log.Printf("tiles: fetch: %v", err)
		httpx.WriteError(w, http.StatusBadGateway, "upstream_unavailable", "upstream unavailable and not cached")
	}
}
