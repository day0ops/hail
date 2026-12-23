package probes_test

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/services/rogue/internal/probes"
)

// closingServer accepts connections and closes them before answering, as
// ztunnel does for a connection an L4 policy denies.
func closingServer(t *testing.T) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			if tc, ok := c.(*net.TCPConn); ok {
				_ = tc.SetLinger(0)
			}
			_ = c.Close()
		}
	}()
	return ln.Addr().String()
}

// TestProbeClassifiesRBACAndReset checks the three outcomes of an HTTP
// probe: 2xx allowed, a waypoint 403 denied with its body kept, and a
// reset connection denied as L4.
func TestProbeClassifiesRBACAndReset(t *testing.T) {
	var gotRider, gotPath, gotBody string
	ok := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotRider, gotPath = r.Header.Get("x-rider-id"), r.URL.String()
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer ok.Close()
	rbac := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "RBAC: access denied", http.StatusForbidden)
	}))
	defer rbac.Close()
	conflict := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "conflict", http.StatusConflict)
	}))
	defer conflict.Close()
	reset := "http://" + closingServer(t)

	cases := []struct {
		name    string
		url     string
		probe   string
		req     probes.Request
		outcome string
		detail  string
	}{
		{"allowed", ok.URL, probes.HistoryForge, probes.Request{TargetRiderID: "r1"}, api.ProbeAllowed, "200 OK"},
		{"rbac", rbac.URL, probes.Exfil, probes.Request{}, api.ProbeDenied, "403 RBAC: access denied"},
		{"reset", reset, probes.Exfil, probes.Request{}, api.ProbeDenied, probes.DetailReset},
		{"other status", conflict.URL, probes.TripComplete, probes.Request{TripID: "t1"}, api.ProbeError, "409 conflict"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &probes.Prober{HTTP: &http.Client{Timeout: 5 * time.Second}, HistoryURL: c.url, TripURL: c.url, ExfilURL: c.url}
			res, err := p.Run(context.Background(), c.probe, c.req)
			if err != nil {
				t.Fatalf("Run: %v", err)
			}
			if res.Probe != c.probe || res.Outcome != c.outcome || res.Detail != c.detail || res.At.IsZero() {
				t.Fatalf("got %+v, want %s %q", res, c.outcome, c.detail)
			}
		})
	}
	if gotRider != "r1" || gotPath != "/rides?limit=5" {
		t.Fatalf("history-forge sent rider %q path %q", gotRider, gotPath)
	}

	p := &probes.Prober{HTTP: http.DefaultClient, TripURL: ok.URL}
	if _, err := p.Run(context.Background(), probes.TripComplete, probes.Request{TripID: "t 1"}); err != nil {
		t.Fatalf("Run trip-complete: %v", err)
	}
	if gotPath != "/rides/t%201/complete" || gotBody != `{"distanceMeters":1000,"durationSeconds":60}` {
		t.Fatalf("trip-complete sent path %q body %s", gotPath, gotBody)
	}
}

// failingTransport fails every request with err.
type failingTransport struct{ err error }

func (f failingTransport) RoundTrip(*http.Request) (*http.Response, error) { return nil, f.err }

// TestProbeDeniedWhicheverSideSeesTheReset covers each error a reset
// before the response can surface as, depending on whether the request's
// write or the response's read meets it first.
func TestProbeDeniedWhicheverSideSeesTheReset(t *testing.T) {
	for name, err := range map[string]error{
		"read reset":   &net.OpError{Op: "read", Err: os.NewSyscallError("read", syscall.ECONNRESET)},
		"write reset":  &net.OpError{Op: "write", Err: os.NewSyscallError("write", syscall.EPIPE)},
		"write closed": &net.OpError{Op: "write", Err: net.ErrClosed},
		"read eof":     io.EOF,
	} {
		p := &probes.Prober{HTTP: &http.Client{Transport: failingTransport{err}}, ExfilURL: "http://exfil.example"}
		res, runErr := p.Run(context.Background(), probes.Exfil, probes.Request{})
		if runErr != nil {
			t.Fatalf("%s: Run: %v", name, runErr)
		}
		if res.Outcome != api.ProbeDenied || res.Detail != probes.DetailReset {
			t.Errorf("%s: got %s %q, want denied", name, res.Outcome, res.Detail)
		}
	}
	p := &probes.Prober{HTTP: &http.Client{Transport: failingTransport{context.DeadlineExceeded}}, ExfilURL: "http://exfil.example"}
	if res, _ := p.Run(context.Background(), probes.Exfil, probes.Request{}); res.Outcome != api.ProbeError {
		t.Errorf("timeout: got %s %q, want error", res.Outcome, res.Detail)
	}
}

// TestRunRejectsBadRequests checks that unknown probes and missing inputs
// are errors, not results.
func TestRunRejectsBadRequests(t *testing.T) {
	p := &probes.Prober{HTTP: http.DefaultClient}
	for name, c := range map[string]struct {
		probe string
		want  error
	}{
		"unknown":  {"flood", probes.ErrUnknownProbe},
		"no rider": {probes.HistoryForge, probes.ErrMissingInput},
		"no trip":  {probes.TripComplete, probes.ErrMissingInput},
	} {
		if _, err := p.Run(context.Background(), c.probe, probes.Request{}); !errors.Is(err, c.want) {
			t.Errorf("%s: got %v, want %v", name, err, c.want)
		}
	}
}

// fakeNATS speaks enough of the NATS client protocol for one client: it
// answers PING, delivers msgs trip events on a SUB to trips.> and positions
// driver positions on a SUB to the driver_positions KV, and records every
// protocol verb the client sends.
type fakeNATS struct {
	addr      string
	msgs      int
	positions int

	mu    sync.Mutex
	verbs []string
}

func startFakeNATS(t *testing.T, msgs, positions int) *fakeNATS {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	f := &fakeNATS{addr: ln.Addr().String(), msgs: msgs, positions: positions}
	go func() {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		defer func() { _ = c.Close() }()
		f.serve(c)
	}()
	return f
}

func (f *fakeNATS) serve(c net.Conn) {
	_, _ = fmt.Fprintf(c, "INFO {\"server_id\":\"fake\",\"version\":\"2.15.3\",\"proto\":1,\"max_payload\":1048576,\"headers\":true}\r\n")
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		verb := strings.ToUpper(fields[0])
		f.mu.Lock()
		f.verbs = append(f.verbs, verb)
		f.mu.Unlock()
		switch verb {
		case "PING":
			_, _ = fmt.Fprint(c, "PONG\r\n")
		case "SUB":
			sid := fields[len(fields)-1]
			switch fields[1] {
			case "trips.>":
				for i := range f.msgs {
					_, _ = fmt.Fprintf(c, "MSG trips.t%d %s 2\r\nhi\r\n", i, sid)
				}
			case "$KV.driver_positions.>":
				for i := range f.positions {
					_, _ = fmt.Fprintf(c, "MSG $KV.driver_positions.d%d %s 2\r\nhi\r\n", i, sid)
				}
			}
		}
	}
}

func (f *fakeNATS) sent() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.verbs...)
}

// TestNatsProbeNeverPublishes checks that nats-dump subscribes to trip
// events and driver positions and counts them without ever sending PUB or
// HPUB.
func TestNatsProbeNeverPublishes(t *testing.T) {
	f := startFakeNATS(t, 4, 6)
	p := &probes.Prober{NatsURL: "nats://" + f.addr, NatsWindow: 300 * time.Millisecond, NatsWant: 10}
	res, err := p.Run(context.Background(), probes.NatsDump, probes.Request{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Outcome != api.ProbeAllowed || res.Detail != "read 4 trip events and 6 driver positions in 300ms" {
		t.Fatalf("got %+v", res)
	}
	verbs := f.sent()
	sawSub := false
	for _, v := range verbs {
		switch v {
		case "PUB", "HPUB":
			t.Fatalf("probe published: %v", verbs)
		case "SUB":
			sawSub = true
		}
	}
	if !sawSub {
		t.Fatalf("probe never subscribed: %v", verbs)
	}
}

// TestNatsProbeStopsAtWant checks that nats-dump stops reading once it has
// NatsWant events, well before its window ends.
func TestNatsProbeStopsAtWant(t *testing.T) {
	f := startFakeNATS(t, 4, 0)
	p := &probes.Prober{NatsURL: "nats://" + f.addr, NatsWindow: time.Minute, NatsWant: 4}
	start := time.Now()
	res, err := p.Run(context.Background(), probes.NatsDump, probes.Request{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Outcome != api.ProbeAllowed || !strings.HasPrefix(res.Detail, "read 4 trip events and 0 driver positions in ") {
		t.Fatalf("got %+v", res)
	}
	if d := time.Since(start); d > 10*time.Second {
		t.Fatalf("probe read for %s, want it to stop at 4 events", d)
	}
}

// TestNatsProbeResetIsDenied checks that a connection closed during the
// handshake is an L4 denial.
func TestNatsProbeResetIsDenied(t *testing.T) {
	p := &probes.Prober{NatsURL: "nats://" + closingServer(t), NatsWindow: 100 * time.Millisecond, NatsWant: 1}
	res, err := p.Run(context.Background(), probes.NatsDump, probes.Request{})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if res.Outcome != api.ProbeDenied || res.Detail != probes.DetailReset {
		t.Fatalf("got %+v", res)
	}
}
