package cache

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

func newCache(t *testing.T) (*Cache, string) {
	t.Helper()
	dir := t.TempDir()
	c, err := New(dir)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return c, dir
}

// TestCacheStoresAtomically checks that concurrent writers of one key leave
// exactly one complete payload and no temp files.
func TestCacheStoresAtomically(t *testing.T) {
	c, dir := newCache(t)

	const writers = 16
	payloads := make([][]byte, writers)
	for i := range payloads {
		payloads[i] = bytes.Repeat([]byte{byte('a' + i)}, 1<<20)
	}

	var wg sync.WaitGroup
	for i := range payloads {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if err := c.Put("tiles/1/0/0.pbf", payloads[i]); err != nil {
				t.Errorf("Put: %v", err)
			}
		}()
	}
	wg.Wait()

	got, err := c.Get("tiles/1/0/0.pbf")
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	complete := false
	for _, p := range payloads {
		if bytes.Equal(got, p) {
			complete = true
		}
	}
	if !complete {
		t.Errorf("stored %d bytes that match no writer's payload", len(got))
	}

	entries, err := os.ReadDir(filepath.Join(dir, "tiles", "1", "0"))
	if err != nil {
		t.Fatalf("ReadDir: %v", err)
	}
	if len(entries) != 1 {
		t.Errorf("directory holds %d files, want 1", len(entries))
	}
}

// TestCacheMissFetchesOnceUnderConcurrency checks that 20 concurrent misses
// for one key trigger a single fetch.
func TestCacheMissFetchesOnceUnderConcurrency(t *testing.T) {
	c, _ := newCache(t)

	var fetches atomic.Int32
	release := make(chan struct{})
	fetch := func() ([]byte, error) {
		fetches.Add(1)
		<-release
		return []byte("tile"), nil
	}

	const callers = 20
	var started, wg sync.WaitGroup
	started.Add(callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			started.Done()
			got, err := c.Do("k", fetch)
			if err != nil || string(got) != "tile" {
				t.Errorf("Do = %q, %v", got, err)
			}
		}()
	}
	started.Wait()
	close(release)
	wg.Wait()

	if n := fetches.Load(); n != 1 {
		t.Errorf("fetch ran %d times, want 1", n)
	}
}

func TestCacheFailedFetchStoresNothing(t *testing.T) {
	c, _ := newCache(t)
	boom := errors.New("boom")
	if _, err := c.Do("k", func() ([]byte, error) { return nil, boom }); !errors.Is(err, boom) {
		t.Fatalf("Do error = %v, want boom", err)
	}
	if _, err := c.Get("k"); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("Get after failed fetch = %v, want not exist", err)
	}
}

func TestCacheEmptyEntryIsAHit(t *testing.T) {
	c, _ := newCache(t)
	if err := c.Put("k", nil); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got, err := c.Do("k", func() ([]byte, error) {
		t.Error("fetch ran for a cached empty entry")
		return nil, nil
	})
	if err != nil || len(got) != 0 {
		t.Errorf("Do = %q, %v, want empty hit", got, err)
	}
	if n, ok := c.Size("k"); !ok || n != 0 {
		t.Errorf("Size = %d, %v, want 0, true", n, ok)
	}
}

func TestCacheRejectsInvalidKeys(t *testing.T) {
	c, _ := newCache(t)
	for _, key := range []string{"", "/etc/passwd", "../x", "a/../../x", "a//b", "a/./b", `a\b`, "a\x00b", strings.Repeat("../", 3)} {
		if err := c.Put(key, []byte("x")); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Put(%q) error = %v, want ErrInvalidKey", key, err)
		}
		if _, err := c.Get(key); !errors.Is(err, ErrInvalidKey) {
			t.Errorf("Get(%q) error = %v, want ErrInvalidKey", key, err)
		}
	}
}

type refuseAll struct{}

func (refuseAll) Reserve(int) bool { return false }
func (refuseAll) Release(int)      {}

func TestCacheDoWithRefusedIsNotStored(t *testing.T) {
	c, _ := newCache(t)
	got, err := c.DoWith("k", func() ([]byte, error) { return []byte("x"), nil }, refuseAll{})
	if err != nil || string(got) != "x" {
		t.Fatalf("DoWith = %q, %v", got, err)
	}
	if _, ok := c.Size("k"); ok {
		t.Error("refused entry was stored")
	}
}

func TestCacheStartupCleansTempAndWalkSkipsIt(t *testing.T) {
	dir := t.TempDir()
	c, err := New(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Put("a/b", []byte("12345")); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(dir, "a", ".tmp-123")
	if err := os.WriteFile(stale, []byte("junk"), 0o644); err != nil {
		t.Fatal(err)
	}

	got := map[string]int64{}
	if err := c.Walk(func(k string, n int64) { got[k] = n }); err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got["a/b"] != 5 {
		t.Errorf("Walk = %v, want only a/b=5", got)
	}

	if _, err := New(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(stale); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("stale temp file survived startup: %v", err)
	}
}
