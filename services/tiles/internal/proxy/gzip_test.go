package proxy

import (
	"bytes"
	"compress/gzip"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/day0ops/hail/services/tiles/internal/cache"
)

const gzTile = "/tiles/v/v1/3/1/1.pbf"

var tileBody = []byte(strings.Repeat("vector tile ", 500))

func gzipped(t *testing.T, data []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if _, err := zw.Write(data); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func gunzip(t *testing.T, data []byte) []byte {
	t.Helper()
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("not gzip: %v", err)
	}
	out, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func getEncoded(h http.Handler, method, target, acceptEncoding string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, target, nil)
	if acceptEncoding != "" {
		r.Header.Set("Accept-Encoding", acceptEncoding)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	return rec
}

// tileProxy returns a proxy whose upstream answers every tile with serve,
// and its cache.
func tileProxy(t *testing.T, serve http.HandlerFunc) (http.Handler, *cache.Cache) {
	t.Helper()
	up := newUpstream(t)
	planet := up.srv.Config.Handler
	up.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, ".pbf") {
			serve(w, r)
			return
		}
		planet.ServeHTTP(w, r)
	})
	p := newProxy(t, up, t.TempDir())
	if err := p.Bootstrap(context.Background()); err != nil {
		t.Fatal(err)
	}
	return p.Handler(), p.cache
}

func servePlain(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tileBody) }

// TestTileServedCompressed checks that the stored bytes go out as they are
// to a client that accepts gzip, and plain to one that does not, whichever
// way the upstream sent them.
func TestTileServedCompressed(t *testing.T) {
	gz := gzipped(t, tileBody)
	for name, serve := range map[string]http.HandlerFunc{
		"plain upstream": servePlain,
		"gzip upstream": func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Encoding", "gzip")
			_, _ = w.Write(gz)
		},
		"gzip upstream without the header": func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(gz) },
	} {
		t.Run(name, func(t *testing.T) {
			h, c := tileProxy(t, serve)
			// The first request fills the cache, the second is a hit.
			for range 2 {
				rec := getEncoded(h, http.MethodGet, gzTile, "gzip, deflate, br")
				stored, err := c.Get(TileKey(3, 1, 1))
				if err != nil {
					t.Fatal(err)
				}
				if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
					t.Errorf("Content-Encoding = %q, want gzip", got)
				}
				if !bytes.Equal(rec.Body.Bytes(), stored) {
					t.Error("body is not the stored bytes")
				}
				if !bytes.Equal(gunzip(t, rec.Body.Bytes()), tileBody) {
					t.Error("one gunzip does not give the tile")
				}

				plain := getEncoded(h, http.MethodGet, gzTile, "")
				if got := plain.Header().Get("Content-Encoding"); got != "" {
					t.Errorf("without Accept-Encoding: Content-Encoding = %q, want none", got)
				}
				if !bytes.Equal(plain.Body.Bytes(), tileBody) {
					t.Error("without Accept-Encoding: body is not the plain tile")
				}
				for _, r := range []*httptest.ResponseRecorder{rec, plain} {
					if got := r.Header().Get("Vary"); got != "Accept-Encoding" {
						t.Errorf("Vary = %q, want Accept-Encoding", got)
					}
					if got := r.Header().Get("Content-Type"); got != mvtType {
						t.Errorf("Content-Type = %q, want %q", got, mvtType)
					}
				}
			}
		})
	}
}

// TestPlainEntryFromOlderCache serves an entry stored before compression.
func TestPlainEntryFromOlderCache(t *testing.T) {
	h, c := tileProxy(t, func(w http.ResponseWriter, _ *http.Request) {
		t.Error("the cached tile was fetched")
		w.WriteHeader(http.StatusInternalServerError)
	})
	if err := c.Put(TileKey(3, 1, 1), tileBody); err != nil {
		t.Fatal(err)
	}
	rec := getEncoded(h, http.MethodGet, gzTile, "gzip")
	if rec.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(gunzip(t, rec.Body.Bytes()), tileBody) {
		t.Errorf("gzip client: status %d, headers %v", rec.Code, rec.Header())
	}
	if rec := getEncoded(h, http.MethodGet, gzTile, ""); !bytes.Equal(rec.Body.Bytes(), tileBody) {
		t.Errorf("plain client: status %d, %d bytes", rec.Code, rec.Body.Len())
	}
}

// TestHeadMatchesGet checks HEAD over a real connection: the headers of the
// GET and no body.
func TestHeadMatchesGet(t *testing.T) {
	h, c := tileProxy(t, servePlain)
	srv := httptest.NewServer(h)
	defer srv.Close()

	req, err := http.NewRequest(http.MethodHead, srv.URL+gzTile, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept-Encoding", "gzip")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	size, _ := c.Size(TileKey(3, 1, 1))
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Encoding") != "gzip" || resp.ContentLength != size {
		t.Errorf("status %d, encoding %q, length %d, want 200, gzip, %d", resp.StatusCode, resp.Header.Get("Content-Encoding"), resp.ContentLength, size)
	}
}

func TestSpriteImageIsNotCompressed(t *testing.T) {
	up := newUpstream(t)
	h := newProxy(t, up, t.TempDir()).Handler()
	target := "/tiles/sprites/" + strings.Repeat("a", 200) + ".png"
	rec := getEncoded(h, http.MethodGet, target, "gzip")
	if rec.Code != http.StatusOK || rec.Header().Get("Content-Encoding") != "" {
		t.Errorf("status %d, Content-Encoding %q, want 200 and none", rec.Code, rec.Header().Get("Content-Encoding"))
	}
}

func TestAcceptsGzip(t *testing.T) {
	for header, want := range map[string]bool{
		"":                     false,
		"gzip":                 true,
		"br, GZIP":             true,
		"gzip;q=0":             false,
		"gzip; q=0.5, br;q=1":  true,
		"identity":             false,
		"*":                    true,
		"*;q=0":                false,
		"*, gzip;q=0":          false,
		"gzip;q=0.0, *":        false,
		"x-gzip-like, deflate": false,
	} {
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		r.Header.Set("Accept-Encoding", header)
		if got := acceptsGzip(r); got != want {
			t.Errorf("acceptsGzip(%q) = %v, want %v", header, got, want)
		}
	}
}
