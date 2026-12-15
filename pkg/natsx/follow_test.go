//go:build integration

package natsx_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/day0ops/hail/pkg/natsx"
)

// TestFollowOpsDeliversOnlyNewMessages checks that FollowOps skips what OPS
// already holds and delivers what is published after it starts.
func TestFollowOpsDeliversOnlyNewMessages(t *testing.T) {
	_, js := newTestStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	subject := "ops.follow-test." + t.Name()
	if err := natsx.Publish(ctx, js, subject, map[string]string{"n": "old"}); err != nil {
		t.Fatalf("publish old: %v", err)
	}

	got := make(chan string, 2)
	done := make(chan error, 1)
	go func() {
		done <- natsx.FollowOps(ctx, js, []string{subject}, func(m jetstream.Msg) error {
			var v map[string]string
			if err := json.Unmarshal(m.Data(), &v); err != nil {
				return err
			}
			got <- v["n"]
			return nil
		})
	}()

	// The consumer starts asynchronously, so publish until it delivers.
	tick := time.NewTicker(100 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case n := <-got:
			if n != "new" {
				t.Fatalf("delivered %q, want only new messages", n)
			}
			cancel()
			if err := <-done; err != nil {
				t.Fatalf("FollowOps: %v", err)
			}
			return
		case <-tick.C:
			if err := natsx.Publish(ctx, js, subject, map[string]string{"n": "new"}); err != nil {
				t.Fatalf("publish new: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("no message delivered")
		}
	}
}
