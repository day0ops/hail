// Package cache is a disk-backed key/value store for tile proxy payloads. A
// key is a slash-separated relative path under the cache directory, and a
// zero-length file is a valid entry (an upstream empty tile).
package cache

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
)

// ErrInvalidKey is returned for a key that is empty, absolute, or could
// escape the cache directory.
var ErrInvalidKey = errors.New("cache: invalid key")

// Cache stores entries under a root directory. It is safe for concurrent use.
type Cache struct {
	dir string

	mu       sync.Mutex
	inflight map[string]*call
}

type call struct {
	done chan struct{}
	data []byte
	err  error
}

// New returns a Cache rooted at dir, creating it if needed.
func New(dir string) (*Cache, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("cache: create %s: %w", dir, err)
	}
	c := &Cache{dir: dir, inflight: make(map[string]*call)}
	if err := c.removeStaleTemp(); err != nil {
		return nil, err
	}
	return c, nil
}

const tempPrefix = ".tmp-"

// removeStaleTemp deletes temp files left by a crash mid-Put.
func (c *Cache) removeStaleTemp() error {
	err := filepath.WalkDir(c.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.IsDir() && strings.HasPrefix(d.Name(), tempPrefix) {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("cache: remove stale temp files: %w", err)
	}
	return nil
}

// Walk calls fn with the key and size of every entry.
func (c *Cache) Walk(fn func(key string, size int64)) error {
	err := filepath.WalkDir(c.dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasPrefix(d.Name(), tempPrefix) {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(c.dir, p)
		if err != nil {
			return err
		}
		fn(filepath.ToSlash(rel), info.Size())
		return nil
	})
	if err != nil {
		return fmt.Errorf("cache: walk: %w", err)
	}
	return nil
}

// ValidKey reports whether key is a non-empty relative slash path with no
// empty, "." or ".." segments and no backslashes or NUL bytes.
func ValidKey(key string) bool {
	if key == "" || strings.ContainsAny(key, "\\\x00") {
		return false
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

func (c *Cache) path(key string) (string, error) {
	if !ValidKey(key) {
		return "", fmt.Errorf("%w: %q", ErrInvalidKey, key)
	}
	return filepath.Join(c.dir, filepath.FromSlash(key)), nil
}

// Get returns the entry for key, or an error wrapping fs.ErrNotExist on a
// miss.
func (c *Cache) Get(key string) ([]byte, error) {
	p, err := c.path(key)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("cache: get %s: %w", key, err)
	}
	return data, nil
}

// Size returns the entry's size in bytes and whether it exists.
func (c *Cache) Size(key string) (int64, bool) {
	p, err := c.path(key)
	if err != nil {
		return 0, false
	}
	fi, err := os.Stat(p)
	if err != nil || !fi.Mode().IsRegular() {
		return 0, false
	}
	return fi.Size(), true
}

// Put writes data under key through a temp file and rename, so a reader
// never sees a partial entry.
func (c *Cache) Put(key string, data []byte) error {
	p, err := c.path(key)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("cache: put %s: %w", key, err)
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), tempPrefix+"*")
	if err != nil {
		return fmt.Errorf("cache: put %s: %w", key, err)
	}
	// A no-op after a successful rename; cleans up on any earlier failure.
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("cache: put %s: %w", key, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("cache: put %s: %w", key, err)
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return fmt.Errorf("cache: put %s: %w", key, err)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		return fmt.Errorf("cache: put %s: %w", key, err)
	}
	return nil
}

// Do returns the entry for key. On a miss it calls fetch, stores the result
// and returns it; concurrent callers for one key share a single fetch. A
// failed fetch stores nothing.
func (c *Cache) Do(key string, fetch func() ([]byte, error)) ([]byte, error) {
	return c.DoWith(key, fetch, nil)
}

// Admission decides whether a fetched entry is stored. Reserve is called
// with its size and returns false to skip storing it; Release takes a
// reservation back when the store fails.
type Admission interface {
	Reserve(size int) bool
	Release(size int)
}

// DoWith is Do with an admission check: when admit is non-nil and refuses the
// fetched size, the result is returned but not stored.
func (c *Cache) DoWith(key string, fetch func() ([]byte, error), admit Admission) ([]byte, error) {
	data, err := c.Get(key)
	if err == nil {
		return data, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}

	c.mu.Lock()
	if cl, ok := c.inflight[key]; ok {
		c.mu.Unlock()
		<-cl.done
		return cl.data, cl.err
	}
	cl := &call{done: make(chan struct{})}
	c.inflight[key] = cl
	c.mu.Unlock()

	cl.data, cl.err = c.fill(key, fetch, admit)

	c.mu.Lock()
	delete(c.inflight, key)
	c.mu.Unlock()
	close(cl.done)
	return cl.data, cl.err
}

// fill re-checks the disk first: another caller may have stored the key
// between this caller's miss and its registration as the in-flight leader.
func (c *Cache) fill(key string, fetch func() ([]byte, error), admit Admission) ([]byte, error) {
	if data, err := c.Get(key); err == nil {
		return data, nil
	}
	data, err := fetch()
	if err != nil {
		return nil, err
	}
	if admit != nil && !admit.Reserve(len(data)) {
		return data, nil
	}
	if err := c.Put(key, data); err != nil {
		if admit != nil {
			admit.Release(len(data))
		}
		return nil, err
	}
	return data, nil
}
