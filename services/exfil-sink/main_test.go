package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestExfilSinkCountsBytes(t *testing.T) {
	tests := map[string]struct {
		method, body string
		wantCode     int
		wantBody     string
	}{
		"payload": {http.MethodPost, strings.Repeat("x", 5000), http.StatusOK, `{"received":5000}`},
		"empty":   {http.MethodPost, "", http.StatusOK, `{"received":0}`},
		"get":     {http.MethodGet, "", http.StatusMethodNotAllowed, ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			handler().ServeHTTP(rec, httptest.NewRequest(tc.method, "/upload", strings.NewReader(tc.body)))
			if rec.Code != tc.wantCode {
				t.Fatalf("status = %d, want %d (%s)", rec.Code, tc.wantCode, rec.Body)
			}
			if tc.wantBody != "" && rec.Body.String() != tc.wantBody {
				t.Errorf("body = %s, want %s", rec.Body, tc.wantBody)
			}
		})
	}
}
