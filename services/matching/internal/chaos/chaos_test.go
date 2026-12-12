package chaos_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/day0ops/hail/services/matching/internal/chaos"
)

func TestMiddleware_Fail_Returns503(t *testing.T) {
	var s chaos.Switch
	s.Set(chaos.ModeFail)

	h := s.Middleware(okHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/match", nil))

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
}

func TestMiddleware_Off_PassesThrough(t *testing.T) {
	var s chaos.Switch
	s.Set(chaos.ModeFail)
	s.Set(chaos.ModeOff)

	h := s.Middleware(okHandler())
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/match", nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
}

func TestMiddleware_Stall_RespectsContextCancellation(t *testing.T) {
	var s chaos.Switch
	s.Set(chaos.ModeStall)

	h := s.Middleware(okHandler())
	req := httptest.NewRequest(http.MethodPost, "/match", nil)
	ctx, cancel := context.WithTimeout(req.Context(), 20*time.Millisecond)
	defer cancel()
	req = req.WithContext(ctx)

	rec := httptest.NewRecorder()
	start := time.Now()
	h.ServeHTTP(rec, req)
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("Middleware took %v, want it to return promptly once the request context is cancelled", elapsed)
	}
}

func TestAdminHandler_SetsMode(t *testing.T) {
	var s chaos.Switch
	admin := s.AdminHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/chaos", bytes.NewBufferString(`{"mode":"fail"}`))
	admin.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusOK)
	}
	if s.Mode() != chaos.ModeFail {
		t.Fatalf("Mode() = %q, want %q", s.Mode(), chaos.ModeFail)
	}
}

func TestAdminHandler_RejectsUnknownMode(t *testing.T) {
	var s chaos.Switch
	admin := s.AdminHandler()

	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/chaos", bytes.NewBufferString(`{"mode":"explode"}`))
	admin.ServeHTTP(rec, req)

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want %d", rec.Code, http.StatusBadRequest)
	}
	if s.Mode() != chaos.ModeOff {
		t.Fatalf("Mode() = %q, want unchanged %q", s.Mode(), chaos.ModeOff)
	}
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}
