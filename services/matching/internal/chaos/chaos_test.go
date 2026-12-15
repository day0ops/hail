package chaos_test

import (
	"bytes"
	"context"
	"encoding/json"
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

// TestMixedModeFailsAndStalls checks that mixed mode answers some requests
// with an immediate 503 and stalls others until the client gives up.
func TestMixedModeFailsAndStalls(t *testing.T) {
	var s chaos.Switch
	s.Set(chaos.ModeMixed)
	h := s.Middleware(okHandler())

	var failed, stalled int
	for range 40 {
		req := httptest.NewRequest(http.MethodPost, "/match", nil)
		ctx, cancel := context.WithTimeout(req.Context(), 50*time.Millisecond)
		rec := httptest.NewRecorder()
		start := time.Now()
		h.ServeHTTP(rec, req.WithContext(ctx))
		elapsed := time.Since(start)
		cancel()
		switch {
		case rec.Code == http.StatusServiceUnavailable && elapsed < 40*time.Millisecond:
			failed++
		case !rec.Flushed && rec.Body.Len() == 0 && elapsed >= 50*time.Millisecond:
			stalled++
		default:
			t.Fatalf("request got %d after %v, want a fast 503 or a stall", rec.Code, elapsed)
		}
	}
	if failed == 0 || stalled == 0 {
		t.Fatalf("failed = %d, stalled = %d, want both", failed, stalled)
	}
}

func TestChaosGetReportsMode(t *testing.T) {
	var s chaos.Switch
	admin := s.AdminHandler()
	if got := getMode(t, admin); got != chaos.ModeOff {
		t.Fatalf("GET mode = %q, want %q", got, chaos.ModeOff)
	}

	rec := httptest.NewRecorder()
	admin.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/chaos", bytes.NewBufferString(`{"mode":"mixed"}`)))
	if rec.Code != http.StatusOK {
		t.Fatalf("POST status = %d, want %d", rec.Code, http.StatusOK)
	}
	if got := getMode(t, admin); got != chaos.ModeMixed {
		t.Fatalf("GET mode = %q, want %q", got, chaos.ModeMixed)
	}
}

func getMode(t *testing.T, admin http.Handler) string {
	t.Helper()
	rec := httptest.NewRecorder()
	admin.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/chaos", nil))
	var body struct {
		Mode string `json:"mode"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("GET = %d %q (%v)", rec.Code, rec.Body.String(), err)
	}
	return body.Mode
}

func okHandler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
}
