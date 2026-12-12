// Command relay is a stand-in workload for the Hail spike. It exposes
// GET /hop?next=<url>, copies the inbound W3C traceparent/tracestate headers
// onto an outbound GET of <url>, and returns that response's body and status
// code. Chaining relay -> relay -> echo lets the spike check scripts verify
// that a trace context propagates across multiple mesh hops.
package main

import (
	"io"
	"log"
	"net/http"
	"os"
	"time"
)

const (
	traceParentHeader = "traceparent"
	traceStateHeader  = "tracestate"

	// hopTimeout bounds the outbound call a /hop makes, so a blackholed or
	// policy-stalled next hop fails fast instead of hanging the request (and
	// whatever check script is waiting on it) forever.
	hopTimeout = 10 * time.Second
)

// hopClient is a dedicated client (not http.DefaultClient) so its timeout is
// explicit and can't be weakened by anything else in the process touching
// the default client's settings.
var hopClient = &http.Client{Timeout: hopTimeout}

func hopHandler(w http.ResponseWriter, r *http.Request) {
	next := r.URL.Query().Get("next")
	if next == "" {
		http.Error(w, "missing required query parameter: next", http.StatusBadRequest)
		return
	}

	req, err := http.NewRequestWithContext(r.Context(), http.MethodGet, next, nil)
	if err != nil {
		http.Error(w, "invalid next URL: "+err.Error(), http.StatusBadRequest)
		return
	}
	if tp := r.Header.Get(traceParentHeader); tp != "" {
		req.Header.Set(traceParentHeader, tp)
	}
	if ts := r.Header.Get(traceStateHeader); ts != "" {
		req.Header.Set(traceStateHeader, ts)
	}

	resp, err := hopClient.Do(req)
	if err != nil {
		http.Error(w, "hop request failed: "+err.Error(), http.StatusBadGateway)
		return
	}
	defer resp.Body.Close()

	w.WriteHeader(resp.StatusCode)
	if _, err := io.Copy(w, resp.Body); err != nil {
		log.Printf("relay: error copying response body: %v", err)
	}
}

func main() {
	addr := os.Getenv("LISTEN_ADDR")
	if addr == "" {
		addr = ":8080"
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/hop", hopHandler)

	srv := &http.Server{
		Addr:    addr,
		Handler: mux,
		// Guards against a slow-headers client tying up a connection
		// indefinitely; the hop's own outbound call is bounded by hopClient.
		ReadHeaderTimeout: 10 * time.Second,
	}

	log.Printf("relay listening on %s", addr)
	if err := srv.ListenAndServe(); err != nil {
		log.Fatal(err)
	}
}
