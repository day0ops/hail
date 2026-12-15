// Package tracectx propagates the W3C traceparent/tracestate headers across
// an HTTP hop (via Middleware and Transport) or a NATS message (via
// InjectHeader and FromHeader), without pulling in a tracing SDK. Hail
// relies on the Istio ambient mesh for actual trace collection; services
// only need to carry the headers through so the mesh can stitch spans
// together.
package tracectx

import (
	"context"
	"net/http"
	"strings"
)

const (
	traceParentHeader = "traceparent"
	traceStateHeader  = "tracestate"
)

type contextKey int

const traceContextKey contextKey = iota

// traceContext holds the trace headers carried on a request context. Both
// fields are optional: a request with no inbound traceparent carries an
// empty traceContext, and propagation is a no-op.
type traceContext struct {
	traceParent string
	traceState  string
}

// Middleware stores the inbound traceparent/tracestate headers (if any) on
// the request context, so handlers and the clients they call via Transport
// can propagate them onward.
func Middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tc := traceContext{
			traceParent: r.Header.Get(traceParentHeader),
			traceState:  r.Header.Get(traceStateHeader),
		}
		ctx := context.WithValue(r.Context(), traceContextKey, tc)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

// Transport wraps base (or http.DefaultTransport if base is nil) and copies
// the request context's trace headers, if any, onto every outbound request.
func Transport(base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{base: base}
}

type transport struct {
	base http.RoundTripper
}

func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	tc, ok := req.Context().Value(traceContextKey).(traceContext)
	if ok && (tc.traceParent != "" || tc.traceState != "") {
		req = req.Clone(req.Context())
		if tc.traceParent != "" {
			req.Header.Set(traceParentHeader, tc.traceParent)
		}
		if tc.traceState != "" {
			req.Header.Set(traceStateHeader, tc.traceState)
		}
	}
	return t.base.RoundTrip(req)
}

// InjectHeader calls set with the trace headers carried on ctx, if any. It
// lets natsx attach the same headers used over HTTP onto a NATS message so a
// trace can span both transports.
func InjectHeader(ctx context.Context, set func(k, v string)) {
	tc, ok := ctx.Value(traceContextKey).(traceContext)
	if !ok {
		return
	}
	if tc.traceParent != "" {
		set(traceParentHeader, tc.traceParent)
	}
	if tc.traceState != "" {
		set(traceStateHeader, tc.traceState)
	}
}

// TraceID returns the trace id of the W3C traceparent header read via get,
// or "" when it is missing or malformed.
func TraceID(get func(k string) string) string {
	parts := strings.Split(get(traceParentHeader), "-")
	if len(parts) != 4 || len(parts[1]) != 32 {
		return ""
	}
	return parts[1]
}

// FromHeader reads the trace headers via get and returns a context carrying
// them, mirroring what Middleware does for an inbound HTTP request. It lets
// natsx recover a trace context from a received NATS message's headers.
func FromHeader(ctx context.Context, get func(k string) string) context.Context {
	tc := traceContext{
		traceParent: get(traceParentHeader),
		traceState:  get(traceStateHeader),
	}
	return context.WithValue(ctx, traceContextKey, tc)
}
