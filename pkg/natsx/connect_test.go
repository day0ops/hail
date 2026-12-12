package natsx

import (
	"errors"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
)

// TestConnectUnreachableTimesOut checks that Connect keeps retrying an
// unreachable server only up to its initial connect timeout, then fails
// with ErrNotConnected instead of hanging.
func TestConnectUnreachableTimesOut(t *testing.T) {
	start := time.Now()
	_, _, err := connect("nats://127.0.0.1:1", "connect-test", 300*time.Millisecond)
	if !errors.Is(err, ErrNotConnected) {
		t.Fatalf("connect error = %v, want ErrNotConnected", err)
	}
	if elapsed := time.Since(start); elapsed > 5*time.Second {
		t.Fatalf("connect took %s, want about the 300ms timeout", elapsed)
	}
}

// TestClosedHandler checks that a close is fatal unless Drain marked the
// connection.
func TestClosedHandler(t *testing.T) {
	var fatals int
	h := closedHandler("closed-test", func(string, ...any) { fatals++ })

	drained, unexpected := &nats.Conn{}, &nats.Conn{}
	// Stands in for a successful Drain, which needs a live server.
	draining.Store(drained, struct{}{})

	h(drained)
	if fatals != 0 {
		t.Fatalf("drained close called fatal %d times, want 0", fatals)
	}
	h(unexpected)
	if fatals != 1 {
		t.Fatalf("unexpected close called fatal %d times, want 1", fatals)
	}
}
