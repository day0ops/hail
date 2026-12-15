package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/services/join/internal/guests"
)

type fakeGuests struct {
	joinErr    error
	refreshErr error
	gotCode    string
	gotRefresh string
	count      int
	ended      int
}

var sampleTokens = api.GuestTokens{
	AccessToken:      "access",
	RefreshToken:     "refresh",
	ExpiresIn:        300,
	RefreshExpiresIn: 36000,
	Guest:            api.Guest{ID: "id-1", Name: "Guest 7F3A", Tier: "beta"},
}

func (f *fakeGuests) Join(_ context.Context, code string) (api.GuestTokens, error) {
	f.gotCode = code
	if f.joinErr != nil {
		return api.GuestTokens{}, f.joinErr
	}
	return sampleTokens, nil
}

func (f *fakeGuests) Refresh(_ context.Context, rt string) (api.GuestTokens, error) {
	f.gotRefresh = rt
	if f.refreshErr != nil {
		return api.GuestTokens{}, f.refreshErr
	}
	return sampleTokens, nil
}

func (f *fakeGuests) Count(context.Context) (int, error) { return f.count, nil }

func (f *fakeGuests) End(context.Context) (int, error) { return f.ended, nil }

type fakeCodes struct{ code string }

func (f *fakeCodes) Get(context.Context) (string, error) { return f.code, nil }

func (f *fakeCodes) Rotate(context.Context) (string, error) {
	f.code = "NEW234"
	return f.code, nil
}

func newAPI(g *fakeGuests) *API {
	return &API{Guests: g, Codes: &fakeCodes{code: "ABC234"}, PublicURL: "http://localhost:8080", Cap: 100}
}

func do(t *testing.T, h http.Handler, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

func errorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body struct {
		Error struct {
			Code string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode error body %q: %v", rec.Body.String(), err)
	}
	return body.Error.Code
}

func TestJoinReturnsTokens(t *testing.T) {
	g := &fakeGuests{}
	rec := do(t, newAPI(g).PublicHandler(), http.MethodPost, "/", `{"code":"ABC234"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rec.Code, rec.Body)
	}
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, k := range []string{"accessToken", "refreshToken", "expiresIn", "refreshExpiresIn", "guest"} {
		if _, ok := got[k]; !ok {
			t.Errorf("response lacks %s", k)
		}
	}
	guest := got["guest"].(map[string]any)
	if guest["id"] != "id-1" || guest["name"] != "Guest 7F3A" || guest["tier"] != "beta" {
		t.Errorf("guest %v", guest)
	}
	if g.gotCode != "ABC234" {
		t.Errorf("code passed %q", g.gotCode)
	}
}

func TestJoinInvalidRequestIs400(t *testing.T) {
	for _, body := range []string{``, `{}`, `{"code":""}`, `{"code":"ABC234","x":1}`, `not json`} {
		rec := do(t, newAPI(&fakeGuests{}).PublicHandler(), http.MethodPost, "/", body)
		if rec.Code != http.StatusBadRequest || errorCode(t, rec) != "invalid_request" {
			t.Errorf("body %q: status %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestInvalidCodeIs403(t *testing.T) {
	rec := do(t, newAPI(&fakeGuests{joinErr: guests.ErrInvalidCode}).PublicHandler(), http.MethodPost, "/", `{"code":"ZZZZZZ"}`)
	if rec.Code != http.StatusForbidden || errorCode(t, rec) != "invalid_code" {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
}

func TestCapReachedIs409(t *testing.T) {
	rec := do(t, newAPI(&fakeGuests{joinErr: guests.ErrCapReached}).PublicHandler(), http.MethodPost, "/", `{"code":"ABC234"}`)
	if rec.Code != http.StatusConflict || errorCode(t, rec) != "guest_cap_reached" {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
}

func TestRateLimitedHasRetryAfter(t *testing.T) {
	g := &fakeGuests{joinErr: &guests.RateLimitedError{RetryAfter: 1200 * time.Millisecond}}
	rec := do(t, newAPI(g).PublicHandler(), http.MethodPost, "/", `{"code":"ABC234"}`)
	if rec.Code != http.StatusTooManyRequests || errorCode(t, rec) != "rate_limited" {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get("Retry-After"); got != "2" {
		t.Fatalf("want Retry-After 2 (rounded up), got %q", got)
	}
}

func TestJoinUnexpectedErrorIs500(t *testing.T) {
	rec := do(t, newAPI(&fakeGuests{joinErr: errors.New("boom")}).PublicHandler(), http.MethodPost, "/", `{"code":"ABC234"}`)
	if rec.Code != http.StatusInternalServerError || errorCode(t, rec) != "internal" {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
}

func TestRefresh(t *testing.T) {
	g := &fakeGuests{}
	h := newAPI(g).PublicHandler()

	rec := do(t, h, http.MethodPost, "/refresh", `{"refreshToken":"rt"}`)
	if rec.Code != http.StatusOK || g.gotRefresh != "rt" {
		t.Fatalf("status %d, refresh %q", rec.Code, g.gotRefresh)
	}
	rec = do(t, h, http.MethodPost, "/refresh", `{}`)
	if rec.Code != http.StatusBadRequest || errorCode(t, rec) != "invalid_request" {
		t.Fatalf("empty refresh: status %d %s", rec.Code, rec.Body)
	}
}

func TestRefreshAfterDeleteIsSessionEnded(t *testing.T) {
	rec := do(t, newAPI(&fakeGuests{refreshErr: guests.ErrSessionEnded}).PublicHandler(), http.MethodPost, "/refresh", `{"refreshToken":"rt"}`)
	if rec.Code != http.StatusUnauthorized || errorCode(t, rec) != "session_ended" {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
}

func TestCodeAndRotate(t *testing.T) {
	h := newAPI(&fakeGuests{count: 7}).PublicHandler()

	rec := do(t, h, http.MethodGet, "/code", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	var got api.JoinCode
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	want := api.JoinCode{Code: "ABC234", JoinURL: "http://localhost:8080/join?code=ABC234", Guests: 7, Cap: 100}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}

	rec = do(t, h, http.MethodPost, "/code/rotate", "")
	if rec.Code != http.StatusOK {
		t.Fatalf("rotate status %d %s", rec.Code, rec.Body)
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if got.Code != "NEW234" || got.JoinURL != "http://localhost:8080/join?code=NEW234" {
		t.Fatalf("rotate got %+v", got)
	}
}

func TestAdminDeleteGuests(t *testing.T) {
	a := newAPI(&fakeGuests{ended: 3})
	rec := do(t, a.AdminHandler(), http.MethodDelete, "/guests", "")
	if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"deleted":3}` {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
	// The admin endpoint is never reachable on the public handler.
	rec = do(t, a.PublicHandler(), http.MethodDelete, "/guests", "")
	if rec.Code == http.StatusOK {
		t.Fatal("DELETE /guests served on the public handler")
	}
}
