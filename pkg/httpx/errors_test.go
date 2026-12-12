package httpx

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func decodeErrorBody(t *testing.T, rec *httptest.ResponseRecorder) ErrorBody {
	t.Helper()
	var body ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode %s: %v", rec.Body.String(), err)
	}
	return body
}

// TestWriteError checks the nested {"error":{"code","message"}} shape.
func TestWriteError(t *testing.T) {
	rec := httptest.NewRecorder()
	WriteError(rec, http.StatusConflict, "ride_active", "busy")

	if rec.Code != http.StatusConflict {
		t.Errorf("status = %d, want %d", rec.Code, http.StatusConflict)
	}
	if got := decodeErrorBody(t, rec).Error; got != (Error{Code: "ride_active", Message: "busy"}) {
		t.Errorf("error = %+v, want ride_active/busy", got)
	}
}

// TestWriteBodyError checks the status and code for each kind of ReadJSON
// error, including a wrapped one.
func TestWriteBodyError(t *testing.T) {
	cases := []struct {
		err        error
		wantStatus int
		wantCode   string
	}{
		{fmt.Errorf("read: %w", ErrBodyTooLarge), http.StatusRequestEntityTooLarge, "body_too_large"},
		{fmt.Errorf("read: %w", ErrInvalidBody), http.StatusBadRequest, "invalid_body"},
		{errors.New("boom"), http.StatusInternalServerError, "internal"},
	}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		WriteBodyError(rec, c.err)
		if rec.Code != c.wantStatus {
			t.Errorf("%v: status = %d, want %d", c.err, rec.Code, c.wantStatus)
		}
		if got := decodeErrorBody(t, rec).Error.Code; got != c.wantCode {
			t.Errorf("%v: code = %q, want %q", c.err, got, c.wantCode)
		}
	}
}

// TestAllowMethod checks that a wrong method gets a JSON 405 with an Allow
// header and never reaches the handler, while the right one passes through.
func TestAllowMethod(t *testing.T) {
	called := false
	h := AllowMethod(http.MethodPost, func(w http.ResponseWriter, _ *http.Request) {
		called = true
		w.WriteHeader(http.StatusNoContent)
	})

	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, "/", nil))
	if rec.Code != http.StatusMethodNotAllowed || rec.Header().Get("Allow") != http.MethodPost {
		t.Errorf("GET: status = %d, Allow = %q, want 405 and POST", rec.Code, rec.Header().Get("Allow"))
	}
	if got := decodeErrorBody(t, rec).Error.Code; got != "method_not_allowed" {
		t.Errorf("GET: code = %q, want method_not_allowed", got)
	}
	if called {
		t.Error("handler ran for a GET")
	}

	rec = httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodPost, "/", nil))
	if rec.Code != http.StatusNoContent || !called {
		t.Errorf("POST: status = %d, called = %v, want 204 and true", rec.Code, called)
	}
}
