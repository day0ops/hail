//go:build integration

package api_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/history-service/internal/api"
	"github.com/day0ops/hail/services/history-service/internal/store"
)

// TestPaginationAcrossTiesWithRealStore walks every page through the JSON
// cursor against Postgres, with ties on ended_at spanning page boundaries.
func TestPaginationAcrossTiesWithRealStore(t *testing.T) {
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, testutil.StartPostgres(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	s := &store.Store{Pool: pool}

	// Sub-microsecond precision and a non-UTC zone exercise timestamptz
	// truncation and the cursor's time round trip.
	zone := time.FixedZone("UTC+5", 5*3600)
	tie := time.Date(2026, 12, 1, 12, 0, 0, 123456789, zone)
	insert := func(id string, ended time.Time) {
		t.Helper()
		requested := ended.Add(-20 * time.Minute)
		sum := events.TripSummary{RiderID: "r1", RequestedAt: &requested, EndedAt: &ended, Currency: "USD"}
		if err := s.UpsertTerminal(ctx, id, store.StatusCompleted, sum, 60); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 8 {
		insert(fmt.Sprintf("tie-%d", i), tie)
	}
	insert("newer-a", tie.Add(time.Hour))
	insert("newer-b", tie.Add(2*time.Hour))
	insert("older-a", tie.Add(-time.Hour))
	insert("older-b", tie.Add(-2*time.Hour))

	h := (&api.API{Store: s}).PublicHandler()
	ids, _ := walk(t, h, "r1", 3)
	wantOrder := []string{
		"newer-b", "newer-a",
		"tie-7", "tie-6", "tie-5", "tie-4", "tie-3", "tie-2", "tie-1", "tie-0",
		"older-a", "older-b",
	}
	if fmt.Sprint(ids) != fmt.Sprint(wantOrder) {
		t.Fatalf("order = %v\nwant    %v", ids, wantOrder)
	}
}
