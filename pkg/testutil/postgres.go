package testutil

import (
	"context"
	"testing"

	pgtc "github.com/testcontainers/testcontainers-go/modules/postgres"
)

// postgresImage pins the Postgres image used by StartPostgres. It must
// match POSTGRES_IMAGE in deploy/platform/versions.env.
const postgresImage = "postgres:19.0-alpine@sha256:6b82e2d3451fb17269ec8993e3aaad8e02f8d729c8c207a0a3cb83a3e938b6b8"

// StartPostgres runs an empty Postgres server via testcontainers and returns
// a connection URL for its database. The container is terminated when t's
// test (and any subtests) finish.
func StartPostgres(t *testing.T) string {
	t.Helper()

	ctx := context.Background()
	container, err := pgtc.Run(ctx, postgresImage,
		pgtc.WithDatabase("hail"),
		pgtc.WithUsername("hail"),
		pgtc.WithPassword("hail-test"),
		pgtc.BasicWaitStrategies(),
	)
	if container != nil {
		t.Cleanup(func() {
			if err := container.Terminate(context.Background()); err != nil {
				t.Logf("testutil: terminate postgres container: %v", err)
			}
		})
	}
	if err != nil {
		t.Fatalf("testutil: start postgres container: %v", err)
	}

	url, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		t.Fatalf("testutil: postgres connection string: %v", err)
	}
	return url
}
