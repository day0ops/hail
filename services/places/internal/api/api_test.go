package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/places/internal/gazetteer"
)

type fakeSnapper struct{}

func (fakeSnapper) Nearest(context.Context, events.Place) (events.Place, string, error) {
	return events.Place{Lat: 37.7601, Lng: -122.4401}, "Clarendon Avenue", nil
}

func newHandler(t *testing.T, lines ...string) http.Handler {
	t.Helper()
	idx, err := gazetteer.Load(strings.NewReader(strings.Join(lines, "\n")))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return New(idx, fakeSnapper{})
}

func get(h http.Handler, path string, params url.Values) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path+"?"+params.Encode(), nil))
	return rec
}

func errCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body httpx.ErrorBody
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Error.Code
}

const ferry = `{"label":"Ferry Building","kind":"poi","category":"attraction","lat":37.7955,"lng":-122.3937}`

func TestSearchValidation(t *testing.T) {
	h := newHandler(t, ferry)
	tests := []struct {
		name   string
		params url.Values
		code   string
	}{
		{"missing", url.Values{}, "invalid_query"},
		{"empty", url.Values{"q": {""}}, "invalid_query"},
		{"whitespace", url.Values{"q": {"   "}}, "invalid_query"},
		{"101 runes", url.Values{"q": {strings.Repeat("é", 101)}}, "invalid_query"},
		{"bad lat", url.Values{"q": {"f"}, "lat": {"abc"}, "lng": {"-122.4"}}, "invalid_location"},
		{"bad lng", url.Values{"q": {"f"}, "lat": {"37.7"}, "lng": {"200"}}, "invalid_location"},
		{"lat only", url.Values{"q": {"f"}, "lat": {"37.7"}}, "invalid_location"},
		{"nan", url.Values{"q": {"f"}, "lat": {"NaN"}, "lng": {"-122.4"}}, "invalid_location"},
		{"bad limit", url.Values{"q": {"f"}, "limit": {"x"}}, "invalid_limit"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := get(h, "/search", tc.params)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400", rec.Code)
			}
			if got := errCode(t, rec); got != tc.code {
				t.Errorf("code = %q, want %q", got, tc.code)
			}
		})
	}

	rec := get(h, "/search", url.Values{"q": {strings.Repeat("é", 100)}})
	if rec.Code != http.StatusOK {
		t.Errorf("100 runes: status = %d, want 200", rec.Code)
	}
}

func TestSearchResults(t *testing.T) {
	h := newHandler(t, ferry)
	rec := get(h, "/search", url.Values{"q": {" ferry "}, "lat": {"37.79"}, "lng": {"-122.4"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d", rec.Code)
	}
	var body SearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Results) != 1 || body.Results[0].Label != "Ferry Building" {
		t.Errorf("results = %+v", body.Results)
	}

	rec = get(h, "/search", url.Values{"q": {"zzz"}})
	if !strings.Contains(rec.Body.String(), `"results":[]`) {
		t.Errorf("no-match body = %s, want an empty array", rec.Body.String())
	}
}

func TestLimitClamped(t *testing.T) {
	var lines []string
	for i := 0; i < 30; i++ {
		lines = append(lines, `{"label":"Cafe `+strings.Repeat("x", i+1)+`","kind":"poi","category":"cafe","lat":37.7955,"lng":-122.3937}`)
	}
	h := newHandler(t, lines...)

	count := func(limit string) int {
		rec := get(h, "/search", url.Values{"q": {"cafe"}, "limit": {limit}})
		if rec.Code != http.StatusOK {
			t.Fatalf("limit=%s: status = %d", limit, rec.Code)
		}
		var body SearchResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		return len(body.Results)
	}
	if got := count("500"); got != 20 {
		t.Errorf("limit=500 returned %d, want 20", got)
	}
	if got := count("0"); got != 1 {
		t.Errorf("limit=0 returned %d, want 1", got)
	}
	if got := count("3"); got != 3 {
		t.Errorf("limit=3 returned %d, want 3", got)
	}
	rec := get(h, "/search", url.Values{"q": {"cafe"}})
	var body SearchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if len(body.Results) != 8 {
		t.Errorf("default limit returned %d, want 8", len(body.Results))
	}
}

func TestReverseOutsideServiceArea(t *testing.T) {
	h := newHandler(t, ferry)
	rec := get(h, "/reverse", url.Values{"lat": {"37.8044"}, "lng": {"-122.2712"}})
	if rec.Code != http.StatusBadRequest || errCode(t, rec) != "outside_service_area" {
		t.Errorf("got %d %s", rec.Code, rec.Body.String())
	}
}

func TestReverseResponses(t *testing.T) {
	h := newHandler(t, ferry)

	rec := get(h, "/reverse", url.Values{"lat": {"37.7955"}, "lng": {"-122.3937"}})
	var e gazetteer.Entry
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || rec.Code != http.StatusOK || e.Label != "Ferry Building" {
		t.Errorf("poi: %d %s", rec.Code, rec.Body.String())
	}

	rec = get(h, "/reverse", url.Values{"lat": {"37.76"}, "lng": {"-122.44"}})
	if err := json.Unmarshal(rec.Body.Bytes(), &e); err != nil || e.Label != "Clarendon Avenue" || e.Kind != gazetteer.KindStreet {
		t.Errorf("street: %d %s", rec.Code, rec.Body.String())
	}

	for _, p := range []url.Values{{}, {"lat": {"x"}, "lng": {"1"}}} {
		if rec := get(h, "/reverse", p); rec.Code != http.StatusBadRequest || errCode(t, rec) != "invalid_location" {
			t.Errorf("params %v: %d %s", p, rec.Code, rec.Body.String())
		}
	}
}

func TestMethodNotAllowed(t *testing.T) {
	h := newHandler(t, ferry)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/search?q=f", nil))
	if rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want 405", rec.Code)
	}
}
