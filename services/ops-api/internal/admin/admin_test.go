package admin

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestCallsAdminEndpoints(t *testing.T) {
	var got []string
	mux := http.NewServeMux()
	mux.HandleFunc("POST /code/rotate", func(w http.ResponseWriter, _ *http.Request) {
		got = append(got, "rotate")
		_, _ = w.Write([]byte(`{"code":"SECRET","joinUrl":"x","guests":0,"cap":100}`))
	})
	mux.HandleFunc("DELETE /guests", func(w http.ResponseWriter, _ *http.Request) {
		got = append(got, "guests")
		_, _ = w.Write([]byte(`{"deleted":4}`))
	})
	mux.HandleFunc("DELETE /guest-rides", func(w http.ResponseWriter, _ *http.Request) {
		got = append(got, "guest-rides")
		_, _ = w.Write([]byte(`{"deleted":2}`))
	})
	mux.HandleFunc("GET /db", func(w http.ResponseWriter, _ *http.Request) {
		got = append(got, "db")
		_, _ = w.Write([]byte(`{"ok":true}`))
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ctx := context.Background()
	j := &Join{BaseURL: srv.URL}
	h := &History{BaseURL: srv.URL}

	if err := j.RotateCode(ctx); err != nil {
		t.Fatalf("RotateCode: %v", err)
	}
	if n, err := j.DeleteGuests(ctx); err != nil || n != 4 {
		t.Fatalf("DeleteGuests = %d, %v; want 4", n, err)
	}
	if err := h.DeleteGuestRides(ctx); err != nil {
		t.Fatalf("DeleteGuestRides: %v", err)
	}
	if err := h.DB(ctx); err != nil {
		t.Fatalf("DB: %v", err)
	}
	if strings.Join(got, ",") != "rotate,guests,guest-rides,db" {
		t.Fatalf("calls = %v", got)
	}
}

func TestNon200IsAnErrorWithoutBody(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":{"code":"db_unavailable","message":"leaky detail"}}`))
	}))
	defer srv.Close()

	err := (&History{BaseURL: srv.URL}).DB(context.Background())
	if err == nil || !strings.Contains(err.Error(), "status 503") || strings.Contains(err.Error(), "leaky") {
		t.Fatalf("DB error = %v, want status 503 without the body", err)
	}
}
