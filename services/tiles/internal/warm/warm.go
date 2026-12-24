// Package warm computes the tile proxy's warm set (the service area at
// street zooms, the world at low zooms, glyph ranges and sprites) and
// fetches it through a Target until the whole set is cached.
package warm

import (
	"context"
	"errors"
	"fmt"
	"log"
	"math"
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"github.com/day0ops/hail/pkg/geo"
)

const (
	concurrency     = 8
	backoffBase     = time.Second
	backoffMax      = time.Minute
	blockedLogEvery = 30 * time.Second
	// coldAfter is how many failed passes make the proxy serve without a
	// complete warm set.
	coldAfter = 3
)

// State is how much of the warm set is cached.
type State int32

const (
	// Warming is the first attempt to cache the set. The proxy is not ready.
	Warming State = iota
	// Cold means the upstream does not answer and the set is incomplete. The
	// proxy is ready, serves what it has, and keeps trying.
	Cold
	// Warm means the whole set is cached.
	Warm
)

func (s State) String() string {
	return [...]string{"warming", "cold", "warm"}[s]
}

// glyphRanges are the 256-codepoint glyph ranges warmed per font stack:
// Basic Latin through Cyrillic-adjacent extended blocks (0-1279).
var glyphRanges = []string{"0-255", "256-511", "512-767", "768-1023", "1024-1279"}

// spriteSuffixes are the files the style fetches for one sprite base path.
var spriteSuffixes = []string{".json", ".png", "@2x.json", "@2x.png"}

// BBox is a lng/lat bounding box.
type BBox struct {
	MinLng, MinLat, MaxLng, MaxLat float64
}

// ServiceBBox returns the bounding box of geo.ServiceArea.
func ServiceBBox() BBox {
	b := BBox{MinLng: math.Inf(1), MinLat: math.Inf(1), MaxLng: math.Inf(-1), MaxLat: math.Inf(-1)}
	for _, v := range geo.ServiceArea {
		b.MinLng, b.MaxLng = math.Min(b.MinLng, v[0]), math.Max(b.MaxLng, v[0])
		b.MinLat, b.MaxLat = math.Min(b.MinLat, v[1]), math.Max(b.MaxLat, v[1])
	}
	return b
}

// TileRange returns the inclusive slippy-map tile x/y ranges covering b at
// zoom z.
func TileRange(b BBox, z int) (x0, x1, y0, y1 int) {
	x0, y0 = lngLatToTile(b.MinLng, b.MaxLat, z)
	x1, y1 = lngLatToTile(b.MaxLng, b.MinLat, z)
	return x0, x1, y0, y1
}

func lngLatToTile(lng, lat float64, z int) (x, y int) {
	n := math.Exp2(float64(z))
	maxIdx := int(n) - 1
	x = int(math.Floor((lng + 180) / 360 * n))
	y = int(math.Floor((1 - math.Asinh(math.Tan(lat*math.Pi/180))/math.Pi) / 2 * n))
	return min(max(x, 0), maxIdx), min(max(y, 0), maxIdx)
}

// Item is one entry of the warm set: a tile (Asset empty) or an asset key.
type Item struct {
	Z, X, Y int
	Asset   string
}

func (it Item) String() string {
	if it.Asset != "" {
		return it.Asset
	}
	return fmt.Sprintf("tile %d/%d/%d", it.Z, it.X, it.Y)
}

// Tiles returns every tile of the warm set, lowest zoom first: all tiles of
// zooms 0..worldMaxZoom plus the tiles covering b for zooms up to
// areaMaxZoom, without duplicates.
func Tiles(b BBox, areaMaxZoom, worldMaxZoom int) []Item {
	seen := make(map[Item]struct{})
	var items []Item
	add := func(z, x, y int) {
		it := Item{Z: z, X: x, Y: y}
		if _, dup := seen[it]; !dup {
			seen[it] = struct{}{}
			items = append(items, it)
		}
	}
	for z := 0; z <= worldMaxZoom; z++ {
		n := 1 << z
		for x := 0; x < n; x++ {
			for y := 0; y < n; y++ {
				add(z, x, y)
			}
		}
	}
	for z := 0; z <= areaMaxZoom; z++ {
		x0, x1, y0, y1 := TileRange(b, z)
		for x := x0; x <= x1; x++ {
			for y := y0; y <= y1; y++ {
				add(z, x, y)
			}
		}
	}
	sort.SliceStable(items, func(i, j int) bool { return items[i].Z < items[j].Z })
	return items
}

// Assets returns the cache keys of the glyph ranges for every font stack
// and the sprite files for spritePath (an upstream path without extension).
func Assets(fonts []string, spritePath string) []Item {
	var items []Item
	for _, f := range fonts {
		for _, r := range glyphRanges {
			items = append(items, Item{Asset: fmt.Sprintf("fonts/%s/%s.pbf", f, r)})
		}
	}
	if spritePath != "" {
		for _, s := range spriteSuffixes {
			items = append(items, Item{Asset: spritePath + s})
		}
	}
	return items
}

// Target fetches and caches one warm-set entry. Fetching an entry already
// cached must be cheap and must not touch the upstream. Each method returns
// the entry's size in bytes.
type Target interface {
	// Bootstrap pins the upstream version and caches the TileJSON.
	Bootstrap(ctx context.Context) error
	Tile(ctx context.Context, z, x, y int) (int64, error)
	Asset(ctx context.Context, key string) (int64, error)
}

// Warmer drives a Target through a warm set.
type Warmer struct {
	target Target
	items  []Item

	// Sleep and Now are replaceable so tests need no real time.
	Sleep func(ctx context.Context, d time.Duration) error
	Now   func() time.Time

	state atomic.Int32
	done  atomic.Int64
	bytes atomic.Int64
}

// New returns a Warmer for items against target.
func New(target Target, items []Item) *Warmer {
	return &Warmer{target: target, items: items, Sleep: sleep, Now: time.Now}
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// State returns how much of the warm set is cached.
func (w *Warmer) State() State { return State(w.state.Load()) }

// Ready reports whether the proxy should get traffic: the set is cached, or
// the upstream does not answer and waiting longer would not help.
func (w *Warmer) Ready() bool { return w.State() != Warming }

// Run warms until the set is complete (then State is Warm) or ctx ends. It
// retries failures with capped exponential backoff, and is Cold from the
// third one on.
func (w *Warmer) Run(ctx context.Context) error {
	start := w.Now()
	var lastBlocked time.Time
	backoff := backoffBase
	pending := w.items
	bootstrapped := false

	for failures := 1; ; failures++ {
		var err error
		if !bootstrapped {
			if err = w.target.Bootstrap(ctx); err == nil {
				bootstrapped = true
			}
		}
		if bootstrapped {
			pending, err = w.runBatch(ctx, pending)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err == nil {
			break
		}

		log.Printf("tiles: warm retry in %s: %v", backoff, err)
		if now := w.Now(); lastBlocked.IsZero() || now.Sub(lastBlocked) >= blockedLogEvery {
			lastBlocked = now
			log.Print(blockedMessage(err))
		}
		if failures == coldAfter {
			w.state.Store(int32(Cold))
			log.Print("tiles: ready but cold: serving what is cached until the upstream answers")
		}
		if err := w.Sleep(ctx, backoff); err != nil {
			return err
		}
		backoff = min(backoff*2, backoffMax)
	}

	w.state.Store(int32(Warm))
	log.Printf("tiles: warm complete: %d entries, %d bytes, %s", w.done.Load(), w.bytes.Load(), w.Now().Sub(start).Round(time.Millisecond))
	return nil
}

// statusError is implemented by Target errors caused by an upstream HTTP
// status, as opposed to a connection failure.
type statusError interface {
	UpstreamStatus() int
}

func blockedMessage(err error) string {
	var se statusError
	if errors.As(err, &se) {
		return fmt.Sprintf("tiles: warm blocked: upstream returned %d and cache incomplete: %v", se.UpstreamStatus(), err)
	}
	return fmt.Sprintf("tiles: warm blocked: upstream unreachable and cache incomplete: %v", err)
}

// runBatch fetches items with bounded concurrency and returns those that
// did not complete, plus the first error. The batch aborts on the first
// failure so a dead upstream does not make every remaining item wait out
// its own timeout.
func (w *Warmer) runBatch(ctx context.Context, items []Item) ([]Item, error) {
	batchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	var (
		mu       sync.Mutex
		failed   []Item
		firstErr error
		wg       sync.WaitGroup
	)
	sem := make(chan struct{}, concurrency)
loop:
	for i, it := range items {
		select {
		case sem <- struct{}{}:
		case <-batchCtx.Done():
			mu.Lock()
			failed = append(failed, items[i:]...)
			mu.Unlock()
			break loop
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			n, err := w.fetch(batchCtx, it)
			if err != nil {
				mu.Lock()
				failed = append(failed, it)
				if firstErr == nil {
					firstErr = fmt.Errorf("fetch %s: %w", it, err)
					log.Printf("tiles: warm: %v", firstErr)
					cancel()
				}
				mu.Unlock()
				return
			}
			w.bytes.Add(n)
			if done := w.done.Add(1); done%500 == 0 {
				log.Printf("tiles: warm progress: %d/%d", done, len(w.items))
			}
		}()
	}
	wg.Wait()
	if firstErr == nil && ctx.Err() != nil {
		firstErr = ctx.Err()
	}
	return failed, firstErr
}

func (w *Warmer) fetch(ctx context.Context, it Item) (int64, error) {
	if it.Asset != "" {
		return w.target.Asset(ctx, it.Asset)
	}
	return w.target.Tile(ctx, it.Z, it.X, it.Y)
}
