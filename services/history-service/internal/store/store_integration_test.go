//go:build integration

package store_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/testutil"
	"github.com/day0ops/hail/services/history-service/internal/store"
)

func newStore(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	return newStoreIn(t, "UTC")
}

func newStoreIn(t *testing.T, zone string) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	pool, err := store.NewPool(ctx, testutil.StartPostgres(t), zone)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if err := store.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return &store.Store{Pool: pool}, pool
}

func summary(rider string, guest bool, ended time.Time) events.TripSummary {
	requested := ended.Add(-20 * time.Minute)
	return events.TripSummary{
		RiderID:     rider,
		Guest:       guest,
		Pickup:      events.Place{Lat: 37.77, Lng: -122.41, Label: "A"},
		Dropoff:     events.Place{Lat: 37.80, Lng: -122.27, Label: "B"},
		FareCents:   1500,
		Currency:    "USD",
		RequestedAt: &requested,
		EndedAt:     &ended,
	}
}

func TestMigrateIsIdempotent(t *testing.T) {
	_, pool := newStore(t)
	if err := store.Migrate(context.Background(), pool); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
}

func TestListPagesNewestFirst(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	base := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := range 5 {
		if err := s.UpsertTerminal(ctx, fmt.Sprintf("t%d", i), store.StatusCompleted, summary("r1", false, base.Add(time.Duration(i)*time.Hour)), 60); err != nil {
			t.Fatal(err)
		}
	}
	// Same ended_at as t4: trip_id breaks the tie.
	if err := s.UpsertTerminal(ctx, "t5", store.StatusCancelled, summary("r1", false, base.Add(4*time.Hour)), 60); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertTerminal(ctx, "other", store.StatusCompleted, summary("r2", false, base), 60); err != nil {
		t.Fatal(err)
	}
	// Payment-only rows are not rides yet.
	if err := s.UpsertPayment(ctx, "t-pay-only", store.PaymentPaid, "ch_1"); err != nil {
		t.Fatal(err)
	}

	var got []string
	var cur *store.Cursor
	for page := 0; ; page++ {
		rides, next, err := s.List(ctx, "r1", cur, 4)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range rides {
			got = append(got, r.TripID)
		}
		if next == nil {
			break
		}
		if page > 3 {
			t.Fatal("cursor never ended")
		}
		cur = next
	}
	want := []string{"t5", "t4", "t3", "t2", "t1", "t0"}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("pages = %v, want %v", got, want)
	}

	rides, next, err := s.List(ctx, "r1", nil, 6)
	if err != nil || len(rides) != 6 || next != nil {
		t.Fatalf("exact page: %d rides, next %v, err %v", len(rides), next, err)
	}
}

func TestGetScopesToRider(t *testing.T) {
	ctx := context.Background()
	s, _ := newStore(t)
	if err := s.UpsertTerminal(ctx, "t1", store.StatusCompleted, summary("r1", false, time.Now()), 60); err != nil {
		t.Fatal(err)
	}
	if err := s.UpsertPayment(ctx, "t2", store.PaymentPaid, "ch_2"); err != nil {
		t.Fatal(err)
	}

	if r, err := s.Get(ctx, "r1", "t1"); err != nil || r.TripID != "t1" {
		t.Fatalf("Get own ride = %+v, %v", r, err)
	}
	if _, err := s.Get(ctx, "r2", "t1"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Get other rider's ride: err = %v, want ErrNotFound", err)
	}
	if _, err := s.Get(ctx, "", "t2"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("Get payment-only row: err = %v, want ErrNotFound", err)
	}
}

func TestDeleteRiderAndGuests(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	now := time.Now()
	rows := []struct {
		trip, rider string
		guest       bool
	}{
		{"a1", "alice", false},
		{"a2", "alice", false},
		{"g1", "guest-1", true},
		{"g2", "guest-2", true},
		{"b1", "bob", false},
	}
	for _, r := range rows {
		if err := s.UpsertTerminal(ctx, r.trip, store.StatusCompleted, summary(r.rider, r.guest, now), 60); err != nil {
			t.Fatal(err)
		}
	}

	seedRows := func() int {
		var n int
		if err := pool.QueryRow(ctx, "SELECT count(*) FROM rides WHERE trip_id LIKE 'seed-%'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	seedBefore := seedRows()
	if seedBefore != 45 {
		t.Fatalf("seed rows = %d, want 45", seedBefore)
	}

	if n, err := s.DeleteRider(ctx, "alice"); err != nil || n != 2 {
		t.Fatalf("DeleteRider = %d, %v, want 2", n, err)
	}
	if n, err := s.DeleteGuests(ctx); err != nil || n != 2 {
		t.Fatalf("DeleteGuests = %d, %v, want 2", n, err)
	}
	if got := seedRows(); got != seedBefore {
		t.Fatalf("seed rows after deletes = %d, want %d", got, seedBefore)
	}
	var left []string
	r, err := pool.Query(ctx, "SELECT trip_id FROM rides WHERE trip_id NOT LIKE 'seed-%' ORDER BY trip_id")
	if err != nil {
		t.Fatal(err)
	}
	for r.Next() {
		var id string
		if err := r.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	if err := r.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(left) != "[b1]" {
		t.Fatalf("rows left = %v, want [b1]", left)
	}
}

func TestGuestRidesPrunesStaleNullStatusRows(t *testing.T) {
	ctx := context.Background()
	s, pool := newStore(t)
	if err := s.UpsertTerminal(ctx, "kept", store.StatusCompleted, summary("bob", false, time.Now()), 60); err != nil {
		t.Fatal(err)
	}
	for _, trip := range []string{"stale", "fresh", "stale-then-terminal"} {
		if err := s.UpsertPayment(ctx, trip, store.PaymentPaid, "ch_"+trip); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE rides SET updated_at = now() - interval '2 minutes'
		WHERE trip_id IN ('stale', 'stale-then-terminal', 'kept')`); err != nil {
		t.Fatal(err)
	}
	// Its terminal event lands: no longer payment-only, so never pruned.
	if err := s.UpsertTerminal(ctx, "stale-then-terminal", store.StatusCompleted, summary("bob", false, time.Now()), 60); err != nil {
		t.Fatal(err)
	}

	if n, err := s.DeleteGuests(ctx); err != nil || n != 1 {
		t.Fatalf("DeleteGuests = %d, %v, want 1", n, err)
	}
	var left []string
	rows, err := pool.Query(ctx, "SELECT trip_id FROM rides WHERE trip_id NOT LIKE 'seed-%' ORDER BY trip_id")
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		left = append(left, id)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(left) != "[fresh kept stale-then-terminal]" {
		t.Fatalf("rows left = %v, want [fresh kept stale-then-terminal]", left)
	}
}

func TestPing(t *testing.T) {
	s, pool := newStore(t)
	if err := s.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
	pool.Close()
	if err := s.Ping(context.Background()); err == nil {
		t.Fatal("Ping on a closed pool: want an error")
	}
}
