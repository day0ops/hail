// Package testutil holds test helpers shared across Hail services, kept
// out of the packages under test so importing them never pulls test-only
// dependencies into production builds.
package testutil

import (
	"context"
	"log"
	"testing"

	natstc "github.com/testcontainers/testcontainers-go/modules/nats"
)

// natsImage pins the NATS server image used by StartNATS. It must match
// NATS_IMAGE in deploy/platform/versions.env.
const natsImage = "nats:2.15.3-alpine@sha256:558394a23dd3c36f2d3a64b51865fd09908010e80a542cea5e75c2af543ed62a"

// sharedURL is the client URL of the container RunWithSharedNATS started for
// this test binary, empty when none is running.
var sharedURL string

// StartNATS runs a NATS server with JetStream enabled via testcontainers and
// returns its client URL. The container is terminated when t's test (and any
// subtests) finish. Use it for tests that need an empty server; SharedNATS
// is cheaper for tests isolated by subject or id.
func StartNATS(t *testing.T) string {
	t.Helper()

	ctx := context.Background()
	container, err := natstc.Run(ctx, natsImage)
	// Register cleanup before checking err: Run can return a non-nil
	// container alongside an error (e.g. it started but a later step
	// failed), and that container still needs terminating.
	if container != nil {
		t.Cleanup(func() {
			if err := container.Terminate(context.Background()); err != nil {
				t.Logf("testutil: terminate nats container: %v", err)
			}
		})
	}
	if err != nil {
		t.Fatalf("testutil: start nats container: %v", err)
	}

	url, err := container.ConnectionString(ctx)
	if err != nil {
		t.Fatalf("testutil: nats connection string: %v", err)
	}
	return url
}

// RunWithSharedNATS starts one NATS container, runs m's tests and then
// terminates it, returning m.Run's exit code. Call it from TestMain so
// SharedNATS can hand the container to every test in the package.
func RunWithSharedNATS(m *testing.M) int {
	ctx := context.Background()
	container, err := natstc.Run(ctx, natsImage)
	if container != nil {
		defer func() {
			if err := container.Terminate(context.Background()); err != nil {
				log.Printf("testutil: terminate shared nats container: %v", err)
			}
		}()
	}
	if err != nil {
		log.Printf("testutil: start shared nats container: %v", err)
		return 1
	}
	url, err := container.ConnectionString(ctx)
	if err != nil {
		log.Printf("testutil: shared nats connection string: %v", err)
		return 1
	}
	sharedURL = url
	return m.Run()
}

// SharedNATS returns the client URL of the package's shared NATS container.
// Tests using it must not depend on the server being empty: every test in
// the package sees the same streams, buckets and keys.
func SharedNATS(t *testing.T) string {
	t.Helper()
	if sharedURL == "" {
		t.Fatal("testutil: no shared nats container; call RunWithSharedNATS from TestMain")
	}
	return sharedURL
}
