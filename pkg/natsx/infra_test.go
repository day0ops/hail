//go:build integration

package natsx_test

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/testutil"
)

// TestKeepInfraRestoresOps checks that OPS, lost with a restarted server's
// memory, is back after the reconnect and that a running FollowOps delivers
// again, however far the old stream had counted.
func TestKeepInfraRestoresOps(t *testing.T) {
	nc, js, err := natsx.Connect(testutil.StartNATS(t), "keep-infra-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	defer nc.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := natsx.KeepInfra(ctx, nc, js, 1); err != nil {
		t.Fatalf("keep infra: %v", err)
	}

	got := make(chan string, 1000)
	done := make(chan error, 1)
	go func() {
		done <- natsx.FollowOps(ctx, nc, []string{"ops.keep"}, func(m *nats.Msg) error {
			got <- string(m.Data)
			return nil
		})
	}()
	// deliver publishes body until the follower has it.
	deliver := func(body string) {
		t.Helper()
		tick := time.NewTicker(200 * time.Millisecond)
		defer tick.Stop()
		for {
			select {
			case b := <-got:
				if b == body {
					return
				}
			case err := <-done:
				t.Fatalf("FollowOps ended before delivering %q: %v", body, err)
			case <-tick.C:
				// Fails while the stream is missing; the next tick retries.
				_, _ = js.Publish(ctx, "ops.keep", []byte(body))
			case <-ctx.Done():
				t.Fatalf("%q was not delivered", body)
			}
		}
	}
	deliver("before")
	for range 500 {
		if _, err := js.Publish(ctx, "ops.keep", []byte("backlog")); err != nil {
			t.Fatalf("publish backlog: %v", err)
		}
	}

	if err := js.DeleteStream(ctx, natsx.OpsStream); err != nil {
		t.Fatalf("delete %s: %v", natsx.OpsStream, err)
	}
	if err := nc.ForceReconnect(); err != nil {
		t.Fatalf("reconnect: %v", err)
	}
	deliver("after")
}
