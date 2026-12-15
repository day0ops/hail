package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
	"time"

	pkgapi "github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/history-service/internal/api"
	"github.com/day0ops/hail/services/history-service/internal/store"
)

// fakeStore mirrors store.Store's ordering and keyset semantics in memory.
type fakeStore struct {
	rides   []store.Ride
	pingErr error
}

func (f *fakeStore) Ping(context.Context) error { return f.pingErr }

func (f *fakeStore) List(_ context.Context, riderID string, before *store.Cursor, limit int) ([]store.Ride, *store.Cursor, error) {
	var mine []store.Ride
	for _, r := range f.rides {
		if r.RiderID != riderID {
			continue
		}
		if before != nil && !r.EndedAt.Before(before.EndedAt) && (!r.EndedAt.Equal(before.EndedAt) || r.TripID >= before.TripID) {
			continue
		}
		mine = append(mine, r)
	}
	sort.Slice(mine, func(i, j int) bool {
		if !mine[i].EndedAt.Equal(mine[j].EndedAt) {
			return mine[i].EndedAt.After(mine[j].EndedAt)
		}
		return mine[i].TripID > mine[j].TripID
	})
	if len(mine) <= limit {
		return mine, nil, nil
	}
	mine = mine[:limit]
	last := mine[limit-1]
	return mine, &store.Cursor{EndedAt: last.EndedAt, TripID: last.TripID}, nil
}

func (f *fakeStore) Get(_ context.Context, riderID, tripID string) (store.Ride, error) {
	for _, r := range f.rides {
		if r.TripID == tripID && r.RiderID == riderID {
			return r, nil
		}
	}
	return store.Ride{}, store.ErrNotFound
}

func (f *fakeStore) DeleteRider(_ context.Context, riderID string) (int64, error) {
	var kept []store.Ride
	for _, r := range f.rides {
		if r.RiderID != riderID {
			kept = append(kept, r)
		}
	}
	n := int64(len(f.rides) - len(kept))
	f.rides = kept
	return n, nil
}

func (f *fakeStore) DeleteGuests(_ context.Context) (int64, error) {
	var kept []store.Ride
	for _, r := range f.rides {
		if !r.Guest {
			kept = append(kept, r)
		}
	}
	n := int64(len(f.rides) - len(kept))
	f.rides = kept
	return n, nil
}

var base = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func ride(rider string, i int, endedAt time.Time) store.Ride {
	return store.Ride{
		TripID:        fmt.Sprintf("trip-%03d", i),
		RiderID:       rider,
		Status:        store.StatusCompleted,
		EndedAt:       endedAt,
		RequestedAt:   endedAt.Add(-10 * time.Minute),
		Currency:      "USD",
		PaymentStatus: store.PaymentPaid,
	}
}

func get(t *testing.T, h http.Handler, path, rider string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if rider != "" {
		req.Header.Set("x-rider-id", rider)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func page(t *testing.T, rec *httptest.ResponseRecorder) pkgapi.HistoryPage {
	t.Helper()
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, body %s", rec.Code, rec.Body)
	}
	var p pkgapi.HistoryPage
	if err := json.Unmarshal(rec.Body.Bytes(), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var b httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &b); err != nil {
		t.Fatalf("body %q: %v", rec.Body, err)
	}
	return b.Error.Code
}

// walk follows nextCursor from the first page and returns every trip id in
// order plus the page sizes.
func walk(t *testing.T, h http.Handler, rider string, limit int) (ids []string, sizes []int) {
	t.Helper()
	cursor := ""
	for range 20 {
		p := page(t, get(t, h, fmt.Sprintf("/rides?limit=%d&cursor=%s", limit, cursor), rider))
		sizes = append(sizes, len(p.Rides))
		for _, r := range p.Rides {
			ids = append(ids, r.TripID)
		}
		if p.NextCursor == "" {
			return ids, sizes
		}
		cursor = p.NextCursor
	}
	t.Fatal("cursor never ended")
	return nil, nil
}

func TestListNewestFirstWithCursor(t *testing.T) {
	f := &fakeStore{}
	for i := range 45 {
		f.rides = append(f.rides, ride("r1", i, base.Add(time.Duration(i)*time.Hour)))
	}
	h := (&api.API{Store: f}).PublicHandler()
	ids, sizes := walk(t, h, "r1", 20)
	if fmt.Sprint(sizes) != "[20 20 5]" {
		t.Fatalf("page sizes = %v", sizes)
	}
	for i, id := range ids {
		if want := fmt.Sprintf("trip-%03d", 44-i); id != want {
			t.Fatalf("ids[%d] = %s, want %s", i, id, want)
		}
	}
}

func TestCursorStableOnEqualEndedAt(t *testing.T) {
	f := &fakeStore{}
	for i := range 10 {
		f.rides = append(f.rides, ride("r1", i, base))
	}
	h := (&api.API{Store: f}).PublicHandler()
	ids, _ := walk(t, h, "r1", 3)
	if len(ids) != 10 {
		t.Fatalf("got %d rides, want 10: %v", len(ids), ids)
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			t.Fatalf("duplicate %s in %v", id, ids)
		}
		seen[id] = true
	}
	if ids[0] != "trip-009" || ids[9] != "trip-000" {
		t.Fatalf("tie order = %v", ids)
	}
}

func TestListScopedToRider(t *testing.T) {
	f := &fakeStore{rides: []store.Ride{ride("r1", 1, base), ride("r2", 2, base)}}
	h := (&api.API{Store: f}).PublicHandler()
	p := page(t, get(t, h, "/rides", "r1"))
	if len(p.Rides) != 1 || p.Rides[0].TripID != "trip-001" {
		t.Fatalf("rides = %+v", p.Rides)
	}
}

func TestGetOtherRidersRideIs404(t *testing.T) {
	f := &fakeStore{rides: []store.Ride{ride("r1", 1, base)}}
	h := (&api.API{Store: f}).PublicHandler()
	if rec := get(t, h, "/rides/trip-001", "r1"); rec.Code != http.StatusOK {
		t.Fatalf("own ride status = %d", rec.Code)
	}
	rec := get(t, h, "/rides/trip-001", "r2")
	if rec.Code != http.StatusNotFound || errCode(t, rec) != "not_found" {
		t.Fatalf("other rider: %d %s", rec.Code, rec.Body)
	}
	rec = get(t, h, "/rides/missing", "r1")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("missing: %d", rec.Code)
	}
}

func TestMissingRiderHeaderIs401(t *testing.T) {
	h := (&api.API{Store: &fakeStore{}}).PublicHandler()
	for _, path := range []string{"/rides", "/rides/trip-001"} {
		rec := get(t, h, path, "")
		if rec.Code != http.StatusUnauthorized || errCode(t, rec) != "unauthenticated" {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestBadCursorIs400(t *testing.T) {
	h := (&api.API{Store: &fakeStore{}}).PublicHandler()
	for _, c := range []string{"!!!", "bm90LWpzb24", "e30"} {
		rec := get(t, h, "/rides?cursor="+c, "r1")
		if rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_cursor" {
			t.Fatalf("cursor %q: %d %s", c, rec.Code, rec.Body)
		}
	}
}

func TestLimitClamped(t *testing.T) {
	f := &fakeStore{}
	for i := range 80 {
		f.rides = append(f.rides, ride("r1", i, base.Add(time.Duration(i)*time.Minute)))
	}
	h := (&api.API{Store: f}).PublicHandler()
	for _, tc := range []struct {
		query string
		want  int
	}{{"", 20}, {"?limit=7", 7}, {"?limit=500", 50}, {"?limit=0", 1}, {"?limit=-3", 1}} {
		if got := len(page(t, get(t, h, "/rides"+tc.query, "r1")).Rides); got != tc.want {
			t.Fatalf("%q: got %d rides, want %d", tc.query, got, tc.want)
		}
	}
	if rec := get(t, h, "/rides?limit=abc", "r1"); rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_limit" {
		t.Fatalf("limit=abc: %d %s", rec.Code, rec.Body)
	}
}

func TestAdminRoutesNotOnPublicMux(t *testing.T) {
	f := &fakeStore{rides: []store.Ride{ride("x", 1, base)}}
	h := (&api.API{Store: f}).PublicHandler()
	for _, path := range []string{"/riders/x", "/guest-rides"} {
		req := httptest.NewRequest(http.MethodDelete, path, nil)
		req.Header.Set("x-rider-id", "x")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound && rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("DELETE %s on public = %d", path, rec.Code)
		}
	}
	if len(f.rides) != 1 {
		t.Fatal("public handler deleted a ride")
	}
}

func TestAdminDeletes(t *testing.T) {
	guest := ride("g1", 3, base)
	guest.Guest = true
	f := &fakeStore{rides: []store.Ride{ride("x", 1, base), ride("x", 2, base), guest, ride("y", 4, base)}}
	h := (&api.API{Store: f}).AdminHandler()

	del := func(path string) int64 {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, path, nil))
		var d pkgapi.HistoryDeleted
		if rec.Code != http.StatusOK || json.Unmarshal(rec.Body.Bytes(), &d) != nil {
			t.Fatalf("DELETE %s: %d %s", path, rec.Code, rec.Body)
		}
		return d.Deleted
	}
	if n := del("/riders/x"); n != 2 {
		t.Fatalf("riders/x deleted %d", n)
	}
	if n := del("/guest-rides"); n != 1 {
		t.Fatalf("guest-rides deleted %d", n)
	}
	if len(f.rides) != 1 || f.rides[0].RiderID != "y" {
		t.Fatalf("remaining = %+v", f.rides)
	}
	if rec := get(t, h, "/rides", "y"); rec.Code == http.StatusOK {
		t.Fatal("admin handler serves public routes")
	}
}

func TestDBHealth(t *testing.T) {
	f := &fakeStore{}
	h := (&api.API{Store: f}).AdminHandler()

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/db", nil))
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"ok":true}` {
		t.Fatalf("healthy: %d %s", rec.Code, rec.Body)
	}

	f.pingErr = errors.New("connection refused")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/db", nil))
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"db_unavailable"`) {
		t.Fatalf("down: %d %s", rec.Code, rec.Body)
	}
	if rec := get(t, (&api.API{Store: f}).PublicHandler(), "/db", "r1"); rec.Code == http.StatusOK || rec.Code == http.StatusServiceUnavailable {
		t.Fatalf("public handler serves /db: %d", rec.Code)
	}
}

func TestRideJSONShape(t *testing.T) {
	r := ride("r1", 1, base)
	r.Driver = &store.Driver{Name: "Ana", Car: "Prius", Color: "white", Plate: "7ABC123"}
	f := &fakeStore{rides: []store.Ride{r}}
	h := (&api.API{Store: f}).PublicHandler()
	body := get(t, h, "/rides/trip-001", "r1").Body.String()
	for _, want := range []string{`"tripId"`, `"durationSeconds"`, `"pricingVersion"`, `"paymentStatus"`, `"driver":{"name":"Ana"`} {
		if !strings.Contains(body, want) {
			t.Fatalf("missing %s in %s", want, body)
		}
	}
	for _, absent := range []string{`"rating"`, `"startedAt"`, `"providerRef"`, `"riderId"`, `"guest"`} {
		if strings.Contains(body, absent) {
			t.Fatalf("unexpected %s in %s", absent, body)
		}
	}
}
