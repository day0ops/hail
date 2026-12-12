package capture

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestHTTPCharger_StatusMapping(t *testing.T) {
	tests := map[string]struct {
		status   int
		body     string
		wantRef  string
		wantErr  bool
		rejected bool
	}{
		"ok":          {http.StatusOK, `{"providerRef":"ch_9"}`, "ch_9", false, false},
		"bad request": {http.StatusBadRequest, `{}`, "", true, true},
		"unavailable": {http.StatusServiceUnavailable, `{}`, "", true, false},
		"server err":  {http.StatusInternalServerError, `{}`, "", true, false},
		"not found":   {http.StatusNotFound, `{}`, "", true, false},
		"empty ref":   {http.StatusOK, `{}`, "", true, false},
		"bad json":    {http.StatusOK, `{`, "", true, false},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			var key, ctype string
			var payload []byte
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				key, ctype = r.Header.Get("Idempotency-Key"), r.Header.Get("Content-Type")
				payload, _ = io.ReadAll(r.Body)
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer srv.Close()

			c := &HTTPCharger{BaseURL: srv.URL, HTTP: srv.Client()}
			ref, err := c.Charge(context.Background(), "trip-7", 1250, "USD")
			if (err != nil) != tc.wantErr || ref != tc.wantRef {
				t.Fatalf("ref %q err %v", ref, err)
			}
			if errors.Is(err, ErrRejected) != tc.rejected {
				t.Errorf("rejected = %v, err %v", !tc.rejected, err)
			}
			if key != "trip-7" || ctype != "application/json" || string(payload) != `{"amountCents":1250,"currency":"USD"}` {
				t.Errorf("request key=%q type=%q body=%s", key, ctype, payload)
			}
		})
	}
}

func TestHTTPCharger_TransportErrorIsRetryable(t *testing.T) {
	srv := httptest.NewServer(http.NotFoundHandler())
	url := srv.URL
	srv.Close()

	_, err := (&HTTPCharger{BaseURL: url, HTTP: http.DefaultClient}).Charge(context.Background(), "t", 1, "USD")
	if err == nil || errors.Is(err, ErrRejected) {
		t.Fatalf("err = %v", err)
	}
}
