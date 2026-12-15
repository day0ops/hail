//go:build integration

package code_test

import (
	"context"
	"os"
	"testing"

	"github.com/day0ops/hail/pkg/natsx"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/join/internal/code"
)

func TestMain(m *testing.M) {
	os.Exit(testutil.RunWithSharedNATS(m))
}

// newStore returns a Store on the shared container's join bucket, emptied
// first so each test starts without a code.
func newStore(t *testing.T) *code.Store {
	t.Helper()
	ctx := context.Background()
	nc, js, err := natsx.Connect(testutil.SharedNATS(t), "code-test")
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(nc.Close)
	if err := natsx.EnsureInfra(ctx, js, 1); err != nil {
		t.Fatalf("ensure infra: %v", err)
	}
	kv, err := js.KeyValue(ctx, natsx.JoinBucket)
	if err != nil {
		t.Fatalf("bucket: %v", err)
	}
	if err := kv.Purge(ctx, code.Key); err != nil {
		t.Fatalf("purge: %v", err)
	}
	return &code.Store{KV: kv}
}

func TestEnsureCreatesOnceAndKeeps(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	first, err := s.Ensure(ctx)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if len(first) != code.Length {
		t.Fatalf("want a %d-character code, got %q", code.Length, first)
	}
	again, err := s.Ensure(ctx)
	if err != nil {
		t.Fatalf("second Ensure: %v", err)
	}
	if again != first {
		t.Fatalf("Ensure replaced %q with %q", first, again)
	}
	got, err := s.Get(ctx)
	if err != nil || got != first {
		t.Fatalf("Get = %q, %v; want %q", got, err, first)
	}
}

func TestRotateInvalidatesOldCode(t *testing.T) {
	ctx := context.Background()
	s := newStore(t)

	old, err := s.Ensure(ctx)
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	rotated, err := s.Rotate(ctx)
	if err != nil {
		t.Fatalf("Rotate: %v", err)
	}
	if rotated == old {
		t.Fatalf("Rotate kept %q", old)
	}
	if ok, err := s.Check(ctx, old); err != nil || ok {
		t.Fatalf("Check(old) = %v, %v; want false", ok, err)
	}
	if ok, err := s.Check(ctx, rotated); err != nil || !ok {
		t.Fatalf("Check(rotated) = %v, %v; want true", ok, err)
	}
}
