package warm

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// TestTileRangeForServiceAreaZ14 pins the z14 ranges for the SF service
// area bbox (-122.5147..-122.3630, 37.7080..37.8110), computed from the
// standard slippy-map formula.
func TestTileRangeForServiceAreaZ14(t *testing.T) {
	x0, x1, y0, y1 := TileRange(ServiceBBox(), 14)
	if x0 != 2616 || x1 != 2623 || y0 != 6330 || y1 != 6336 {
		t.Errorf("TileRange z14 = x %d..%d y %d..%d, want x 2616..2623 y 6330..6336", x0, x1, y0, y1)
	}
}

// TestWarmSetCounts checks the world set size and that the area adds tiles
// at every zoom up to areaMaxZoom.
func TestWarmSetCounts(t *testing.T) {
	world := Tiles(BBox{}, -1, 5)
	if len(world) != 1365 {
		t.Errorf("world z0-5 = %d tiles, want 1365", len(world))
	}

	all := Tiles(ServiceBBox(), 14, 5)
	perZoom := make(map[int]int)
	seen := make(map[Item]bool)
	for _, it := range all {
		if seen[it] {
			t.Fatalf("duplicate tile %+v", it)
		}
		seen[it] = true
		perZoom[it.Z]++
	}
	for z := 0; z <= 14; z++ {
		if perZoom[z] == 0 {
			t.Errorf("no tiles at z%d", z)
		}
	}
	if got, want := perZoom[14], 8*7; got != want {
		t.Errorf("z14 tiles = %d, want %d", got, want)
	}
	for i := 1; i < len(all); i++ {
		if all[i].Z < all[i-1].Z {
			t.Fatal("tiles are not ordered lowest zoom first")
		}
	}
}

func TestAssets(t *testing.T) {
	got := Assets([]string{"Noto Sans Regular", "Noto Sans Bold"}, "sprites/x/ofm")
	if len(got) != 2*5+4 {
		t.Fatalf("assets = %d, want 14", len(got))
	}
	if got[0].Asset != "fonts/Noto Sans Regular/0-255.pbf" || got[len(got)-1].Asset != "sprites/x/ofm@2x.png" {
		t.Errorf("unexpected first/last assets: %q, %q", got[0].Asset, got[len(got)-1].Asset)
	}
}

type fakeTarget struct {
	mu        sync.Mutex
	failFirst int
	calls     int
	boots     int
}

func (f *fakeTarget) Bootstrap(context.Context) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.boots++
	return nil
}

func (f *fakeTarget) hit() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	if f.calls <= f.failFirst {
		return errors.New("upstream down")
	}
	return nil
}

func (f *fakeTarget) Tile(context.Context, int, int, int) (int64, error) { return 10, f.hit() }
func (f *fakeTarget) Asset(context.Context, string) (int64, error)       { return 10, f.hit() }

// TestRunRetriesWithBackoffUntilReady checks that failures back off
// exponentially without real sleeping and that readiness waits for the
// whole set.
func TestRunRetriesWithBackoffUntilReady(t *testing.T) {
	ft := &fakeTarget{failFirst: 2}
	items := Tiles(BBox{}, -1, 1)
	w := New(ft, items)

	var sleeps []time.Duration
	w.Sleep = func(_ context.Context, d time.Duration) error {
		sleeps = append(sleeps, d)
		if w.Ready() {
			t.Error("ready before the set completed")
		}
		return nil
	}
	clock := time.Unix(0, 0)
	w.Now = func() time.Time { return clock }

	if err := w.Run(context.Background()); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if w.State() != Warm {
		t.Errorf("state after Run = %s, want warm", w.State())
	}
	if len(sleeps) == 0 || sleeps[0] != time.Second {
		t.Errorf("sleeps = %v, want a first backoff of 1s", sleeps)
	}
	for i := 1; i < len(sleeps); i++ {
		if sleeps[i] != 2*sleeps[i-1] && sleeps[i] != backoffMax {
			t.Errorf("sleeps = %v, want doubling", sleeps)
		}
	}
	if got, want := w.done.Load(), int64(len(items)); got != want {
		t.Errorf("done = %d, want %d", got, want)
	}
}

func TestRunStopsOnCancel(t *testing.T) {
	ft := &fakeTarget{failFirst: 1 << 30}
	w := New(ft, Tiles(BBox{}, -1, 0))
	ctx, cancel := context.WithCancel(context.Background())
	w.Sleep = func(context.Context, time.Duration) error { cancel(); return ctx.Err() }

	if err := w.Run(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("Run = %v, want context.Canceled", err)
	}
	if w.Ready() {
		t.Error("ready after cancel")
	}
}

type statusErr struct{}

func (statusErr) Error() string       { return "status 404" }
func (statusErr) UpstreamStatus() int { return 404 }

func TestBlockedMessageSaysWhatFailed(t *testing.T) {
	if got := blockedMessage(errors.New("dial tcp: refused")); !strings.Contains(got, "upstream unreachable and cache incomplete") {
		t.Errorf("transport error message = %q", got)
	}
	got := blockedMessage(fmt.Errorf("fetch sprites/x.json: %w", statusErr{}))
	if !strings.Contains(got, "upstream returned 404") || strings.Contains(got, "unreachable") {
		t.Errorf("status error message = %q", got)
	}
}

type failingTarget struct{ calls atomic.Int64 }

func (f *failingTarget) Bootstrap(context.Context) error { return nil }
func (f *failingTarget) Tile(context.Context, int, int, int) (int64, error) {
	f.calls.Add(1)
	return 0, errors.New("upstream down")
}
func (f *failingTarget) Asset(context.Context, string) (int64, error) {
	f.calls.Add(1)
	return 0, errors.New("upstream down")
}

// TestBatchAbortsOnFirstFailure checks that a dead upstream does not make
// every remaining item run.
func TestBatchAbortsOnFirstFailure(t *testing.T) {
	ft := &failingTarget{}
	items := Tiles(BBox{}, -1, 5)
	w := New(ft, items)

	failed, err := w.runBatch(context.Background(), items)
	if err == nil || !strings.Contains(err.Error(), "fetch tile ") {
		t.Errorf("error = %v, want one naming the failing item", err)
	}
	if got := ft.calls.Load(); got > concurrency*2 {
		t.Errorf("%d items ran after the first failure, want about %d", got, concurrency)
	}
	if len(failed) != len(items) {
		t.Errorf("failed = %d, want all %d items left to retry", len(failed), len(items))
	}
}
