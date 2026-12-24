// Package httpx holds the HTTP server and client setup shared by every
// Hail service: JSON encode/decode helpers, the rider identity headers,
// a server that always mounts /healthz and /readyz, and a separate /metrics
// server.
package httpx

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/day0ops/hail/pkg/tracectx"
)

const (
	riderIDHeader   = "x-rider-id"
	riderTierHeader = "x-rider-tier"

	// RiderGuestHeader carries the gateway's guest claim, "true" or "false".
	RiderGuestHeader = "x-rider-guest"

	// maxBodyBytes bounds a request body ReadJSON will decode, so a service
	// can't be made to buffer an unbounded request in memory.
	maxBodyBytes = 1 << 20 // 1 MiB

	// clientTimeout bounds every outbound call made with Client, standing in
	// for the retries/circuit breakers intentionally left out of app code.
	clientTimeout = 10 * time.Second

	// maxIdleConnsPerHost keeps enough warm connections for a worker pool
	// calling one service concurrently; net/http's default of 2 would
	// churn a new connection for almost every call.
	maxIdleConnsPerHost = 64

	// idleTimeout is longer than the hour Envoy keeps an idle connection, so
	// the proxy always closes first. A server that closes first can drop a
	// request already on its way, which the caller sees as a 503.
	idleTimeout = 65 * time.Minute
)

// ErrBodyTooLarge is returned by ReadJSON when the request body exceeds
// maxBodyBytes. Callers should respond 413 Request Entity Too Large.
var ErrBodyTooLarge = errors.New("httpx: request body too large")

// ErrInvalidBody is returned by ReadJSON when the body can't be read, isn't
// valid JSON, has fields unknown to v, or has data trailing the JSON value.
// Callers should respond 400 Bad Request.
var ErrInvalidBody = errors.New("httpx: invalid request body")

// Rider is the caller identity carried on every inbound request. Hail
// services never parse JWTs; the gateway resolves a rider's identity and
// forwards it as these two headers.
type Rider struct {
	ID   string
	Tier string
}

// RiderFrom reads the rider identity from r's x-rider-id/x-rider-tier
// headers. ok is false when x-rider-id is absent, meaning the request
// carries no rider identity.
func RiderFrom(r *http.Request) (Rider, bool) {
	id := r.Header.Get(riderIDHeader)
	if id == "" {
		return Rider{}, false
	}
	return Rider{ID: id, Tier: r.Header.Get(riderTierHeader)}, true
}

// WithRider sets rid's identity on req's x-rider-id/x-rider-tier headers,
// for a service forwarding the identity of the rider it's acting on behalf
// of to another service.
func WithRider(req *http.Request, rid Rider) {
	req.Header.Set(riderIDHeader, rid.ID)
	if rid.Tier != "" {
		req.Header.Set(riderTierHeader, rid.Tier)
	} else {
		req.Header.Del(riderTierHeader)
	}
}

// Error is the code and message of a non-2xx response.
type Error struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// ErrorBody is the JSON body every Hail service writes for a non-2xx
// response, and that callers decode to branch on Error.Code.
type ErrorBody struct {
	Error Error `json:"error"`
}

// WriteJSON marshals v and writes it as a JSON body with status and a
// matching Content-Type header. If v can't be marshaled, it writes a 500
// with an ErrorBody instead, since status/v are no longer trustworthy at
// that point.
func WriteJSON(w http.ResponseWriter, status int, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		log.Printf("httpx: marshal response: %v", err)
		status = http.StatusInternalServerError
		// ErrorBody always marshals successfully, so this can't recurse
		// into the same failure.
		data, _ = json.Marshal(ErrorBody{Error: Error{Code: "internal", Message: "failed to encode response"}})
	}

	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if _, err := w.Write(data); err != nil {
		// The status line and headers are already sent; there's nothing
		// left to do but log the failed write.
		log.Printf("httpx: write response: %v", err)
	}
}

// ReadJSON decodes r's body into v. The body is capped at 1 MiB, unknown
// JSON fields are rejected, and data trailing the single JSON value is
// rejected, so a typo'd field name or a smuggled second payload fails loudly
// instead of being silently ignored.
func ReadJSON(r *http.Request, v any) error {
	body, err := io.ReadAll(io.LimitReader(r.Body, maxBodyBytes+1))
	if err != nil {
		return fmt.Errorf("httpx: reading request body: %w: %w", ErrInvalidBody, err)
	}
	if len(body) > maxBodyBytes {
		return fmt.Errorf("httpx: request body exceeds %d bytes: %w", maxBodyBytes, ErrBodyTooLarge)
	}

	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		return fmt.Errorf("httpx: decoding request body: %w: %w", ErrInvalidBody, err)
	}
	// A second Decode call must hit EOF; anything else means the body held
	// more than one JSON value, or non-whitespace garbage after it.
	if err := dec.Decode(new(json.RawMessage)); !errors.Is(err, io.EOF) {
		if err == nil {
			err = errors.New("unexpected data after JSON value")
		}
		return fmt.Errorf("httpx: decoding request body: %w: %w", ErrInvalidBody, err)
	}
	return nil
}

// NewServer builds an *http.Server listening on addr that serves h wrapped
// in tracectx.Middleware, alongside /healthz (always 200) and /readyz (503
// until ready returns true, then 200). Metrics are served separately by
// NewMetricsServer.
func NewServer(addr string, h http.Handler, ready func() bool) *http.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	mux.HandleFunc("/readyz", func(w http.ResponseWriter, _ *http.Request) {
		if !ready() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("/", h)

	return &http.Server{
		Addr:    addr,
		Handler: tracectx.Middleware(mux),
		// Guards against a slow-headers client tying up a connection
		// indefinitely.
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       idleTimeout,
		// No WriteTimeout: a later service streams Server-Sent Events
		// through this server, which needs an unbounded response write.
	}
}

// NewMetricsServer builds an *http.Server listening on addr that serves only
// /metrics (Prometheus). It is a port of its own so L4 policy can admit the
// Prometheus identity to metrics without admitting it to the service's API.
func NewMetricsServer(addr string) *http.Server {
	mux := http.NewServeMux()
	mux.Handle("/metrics", promhttp.Handler())
	return &http.Server{
		Addr:              addr,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
}

// MetricsAddr returns the listen address for NewMetricsServer: METRICS_PORT,
// or 9102 when unset.
func MetricsAddr() string {
	if p := os.Getenv("METRICS_PORT"); p != "" {
		return ":" + p
	}
	return ":9102"
}

// baseTransport is shared by every Client, so all of a service's outbound
// calls draw on one connection pool.
var baseTransport = newBaseTransport()

func newBaseTransport() *http.Transport {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.MaxIdleConnsPerHost = maxIdleConnsPerHost
	return t
}

// Client returns an *http.Client set up for calls between Hail services:
// tracectx.Transport propagates the caller's trace headers over a shared
// connection pool, and a fixed timeout stands in for the retries/circuit
// breakers left out of app code.
func Client() *http.Client {
	return &http.Client{
		Transport: tracectx.Transport(baseTransport),
		Timeout:   clientTimeout,
	}
}
