package proxy

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"log"
	"net/http"
	"path"
	"strconv"
	"strings"

	"github.com/day0ops/hail/pkg/httpx"
)

// isGzip reports whether data is a gzip stream. No tile, glyph range, PNG or
// JSON file starts with these bytes, so an entry's encoding needs no marker
// and caches filled before compression stay valid.
func isGzip(data []byte) bool {
	return len(data) >= 2 && data[0] == 0x1f && data[1] == 0x8b
}

// pack returns data gzipped, or unchanged when it is already gzipped, a PNG,
// or would not get smaller.
func pack(key string, data []byte) []byte {
	if isGzip(data) || path.Ext(key) == ".png" {
		return data
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	// Writes to a bytes.Buffer do not fail.
	_, _ = zw.Write(data)
	_ = zw.Close()
	if buf.Len() >= len(data) {
		return data
	}
	return buf.Bytes()
}

// unpack returns data without its gzip encoding, if it has one.
func unpack(data []byte) ([]byte, error) {
	if !isGzip(data) {
		return data, nil
	}
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("proxy: gunzip entry: %w", err)
	}
	out, err := io.ReadAll(io.LimitReader(zr, maxBody+1))
	if err != nil {
		return nil, fmt.Errorf("proxy: gunzip entry: %w", err)
	}
	if len(out) > maxBody {
		return nil, fmt.Errorf("proxy: entry exceeds %d bytes unpacked", maxBody)
	}
	return out, nil
}

// acceptsGzip reports whether the request's Accept-Encoding allows gzip.
func acceptsGzip(r *http.Request) bool {
	wildcard := false
	for _, part := range strings.Split(strings.Join(r.Header.Values("Accept-Encoding"), ","), ",") {
		coding, params, _ := strings.Cut(part, ";")
		allowed := true
		if q, ok := strings.CutPrefix(strings.ToLower(strings.TrimSpace(params)), "q="); ok {
			v, err := strconv.ParseFloat(q, 64)
			allowed = err == nil && v > 0
		}
		switch strings.ToLower(strings.TrimSpace(coding)) {
		case "gzip":
			return allowed
		case "*":
			wildcard = allowed
		}
	}
	return wildcard
}

// writeEntry writes the cache entry key, gzipped when the client accepts it.
// The caller has set Cache-Control.
func writeEntry(w http.ResponseWriter, r *http.Request, key, contentType string, data []byte) {
	h := w.Header()
	h.Set("Vary", "Accept-Encoding")
	if acceptsGzip(r) {
		// Entries cached by an older version are plain.
		data = pack(key, data)
		if isGzip(data) {
			h.Set("Content-Encoding", "gzip")
		}
	} else {
		var err error
		if data, err = unpack(data); err != nil {
			log.Printf("tiles: read %s: %v", key, err)
			h.Del("Cache-Control")
			httpx.WriteError(w, http.StatusInternalServerError, "internal", "cached entry is unreadable")
			return
		}
	}
	h.Set("Content-Type", contentType)
	h.Set("Content-Length", strconv.Itoa(len(data)))
	_, _ = w.Write(data)
}
