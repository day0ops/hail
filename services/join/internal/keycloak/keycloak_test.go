package keycloak

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"
	"time"
)

const (
	joinSecret  = "join-secret"
	adminSecret = "admin-secret"
)

// fakeKeycloak serves the token endpoint at /token and the hail realm's
// Admin API under /auth/admin/realms/hail.
type fakeKeycloak struct {
	t   *testing.T
	srv *httptest.Server

	mu          sync.Mutex
	adminGrants int
	adminToken  string
	// rejectNext makes the next Admin API call 401, as if the cached admin
	// token had been revoked.
	rejectNext bool
	users      []map[string]any
	created    map[string]any
	lastForm   map[string]string
	lastQuery  map[string]string
	deleted    []string
}

func newFake(t *testing.T) *fakeKeycloak {
	f := &fakeKeycloak{t: t}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", f.token)
	mux.HandleFunc("GET /auth/admin/realms/hail/users/count", f.admin(f.count))
	mux.HandleFunc("GET /auth/admin/realms/hail/users", f.admin(f.list))
	mux.HandleFunc("POST /auth/admin/realms/hail/users", f.admin(f.create))
	mux.HandleFunc("GET /auth/admin/realms/hail/users/{id}", f.admin(f.get))
	mux.HandleFunc("DELETE /auth/admin/realms/hail/users/{id}", f.admin(f.delete))
	f.srv = httptest.NewServer(mux)
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeKeycloak) client(now func() time.Time) *Client {
	return &Client{
		BaseURL:     f.srv.URL + "/auth",
		TokenURL:    f.srv.URL + "/token",
		JoinSecret:  joinSecret,
		AdminSecret: adminSecret,
		Now:         now,
	}
}

func jwt(claims map[string]any) string {
	payload, _ := json.Marshal(claims)
	return "e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeKeycloak) token(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		f.t.Errorf("parse form: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lastForm = map[string]string{}
	for k := range r.PostForm {
		f.lastForm[k] = r.PostForm.Get(k)
	}
	switch r.PostForm.Get("grant_type") {
	case "client_credentials":
		if r.PostForm.Get("client_id") != "hail-admin" || r.PostForm.Get("client_secret") != adminSecret {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized_client"})
			return
		}
		f.adminGrants++
		f.adminToken = fmt.Sprintf("admin-%d", f.adminGrants)
		writeJSON(w, http.StatusOK, map[string]any{"access_token": f.adminToken, "expires_in": 300})
	case "password", "refresh_token":
		if r.PostForm.Get("client_id") != "hail-join" || r.PostForm.Get("client_secret") != joinSecret {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized_client"})
			return
		}
		if r.PostForm.Get("refresh_token") == "dead" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid_grant", "error_description": "Session not active"})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"access_token":       jwt(map[string]any{"sub": "u-1", "name": "Guest 7F3A", "tier": "beta", "guest": "true"}),
			"refresh_token":      "refresh-1",
			"expires_in":         300,
			"refresh_expires_in": 36000,
		})
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported_grant_type"})
	}
}

func (f *fakeKeycloak) admin(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		reject := f.rejectNext || r.Header.Get("Authorization") != "Bearer "+f.adminToken
		f.rejectNext = false
		f.lastQuery = map[string]string{}
		for k := range r.URL.Query() {
			f.lastQuery[k] = r.URL.Query().Get(k)
		}
		f.mu.Unlock()
		if reject {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		h(w, r)
	}
}

func (f *fakeKeycloak) count(w http.ResponseWriter, _ *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	writeJSON(w, http.StatusOK, len(f.users))
}

func (f *fakeKeycloak) list(w http.ResponseWriter, r *http.Request) {
	first, _ := strconv.Atoi(r.URL.Query().Get("first"))
	limit, _ := strconv.Atoi(r.URL.Query().Get("max"))
	f.mu.Lock()
	defer f.mu.Unlock()
	end := min(first+limit, len(f.users))
	page := []map[string]any{}
	if first < end {
		page = f.users[first:end]
	}
	writeJSON(w, http.StatusOK, page)
}

func (f *fakeKeycloak) create(w http.ResponseWriter, r *http.Request) {
	var body map[string]any
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		f.t.Errorf("decode user: %v", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.created = body
	if body["username"] == "taken" {
		writeJSON(w, http.StatusConflict, map[string]string{"errorMessage": "User exists with same username"})
		return
	}
	w.Header().Set("Location", "http://elsewhere:1234/auth/admin/realms/hail/users/new-id")
	w.WriteHeader(http.StatusCreated)
}

func (f *fakeKeycloak) get(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, u := range f.users {
		if u["id"] == r.PathValue("id") {
			writeJSON(w, http.StatusOK, u)
			return
		}
	}
	writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
}

func (f *fakeKeycloak) delete(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	f.mu.Lock()
	defer f.mu.Unlock()
	if id == "missing" {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "User not found"})
		return
	}
	f.deleted = append(f.deleted, id)
	w.WriteHeader(http.StatusNoContent)
}

func TestPasswordGrantUsesJoinClient(t *testing.T) {
	f := newFake(t)
	c := f.client(nil)

	tok, err := c.PasswordGrant(context.Background(), "guest-0a1b2c3d", "pw")
	if err != nil {
		t.Fatalf("PasswordGrant: %v", err)
	}
	want := map[string]string{
		"grant_type":    "password",
		"client_id":     "hail-join",
		"client_secret": joinSecret,
		"username":      "guest-0a1b2c3d",
		"password":      "pw",
	}
	for k, v := range want {
		if f.lastForm[k] != v {
			t.Errorf("form %s = %q, want %q", k, f.lastForm[k], v)
		}
	}
	if tok.RefreshToken != "refresh-1" || tok.ExpiresIn != 300 || tok.RefreshExpiresIn != 36000 {
		t.Fatalf("unexpected tokens: expires %d/%d", tok.ExpiresIn, tok.RefreshExpiresIn)
	}
	if tok.Subject != "u-1" || tok.Name != "Guest 7F3A" || tok.Tier != "beta" {
		t.Fatalf("claims = %q %q %q", tok.Subject, tok.Name, tok.Tier)
	}
}

func TestRefreshInvalidGrant(t *testing.T) {
	f := newFake(t)
	c := f.client(nil)

	if _, err := c.Refresh(context.Background(), "dead"); !errors.Is(err, ErrInvalidGrant) {
		t.Fatalf("want ErrInvalidGrant, got %v", err)
	}
	tok, err := c.Refresh(context.Background(), "live")
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if f.lastForm["grant_type"] != "refresh_token" || f.lastForm["refresh_token"] != "live" || f.lastForm["client_id"] != "hail-join" {
		t.Fatalf("unexpected refresh form keys: grant_type=%q client_id=%q", f.lastForm["grant_type"], f.lastForm["client_id"])
	}
	if tok.Subject != "u-1" {
		t.Fatalf("want subject u-1, got %q", tok.Subject)
	}
}

func TestCreateUserReturnsID(t *testing.T) {
	f := newFake(t)
	c := f.client(nil)

	id, err := c.CreateUser(context.Background(), NewUser{
		Username:        "guest-0a1b2c3d",
		Enabled:         true,
		RequiredActions: []string{},
		Attributes:      map[string][]string{"guest": {"true"}},
		Credentials:     []Credential{{Type: "password", Value: "pw"}},
	})
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if id != "new-id" {
		t.Fatalf("want id new-id, got %q", id)
	}
	if f.created["username"] != "guest-0a1b2c3d" || f.created["enabled"] != true {
		t.Fatalf("unexpected body: username=%v enabled=%v", f.created["username"], f.created["enabled"])
	}
	creds := f.created["credentials"].([]any)[0].(map[string]any)
	if creds["temporary"] != false || creds["type"] != "password" {
		t.Fatalf("unexpected credential type=%v temporary=%v", creds["type"], creds["temporary"])
	}
	if ra, ok := f.created["requiredActions"].([]any); !ok || len(ra) != 0 {
		t.Fatalf("want requiredActions [], got %v", f.created["requiredActions"])
	}

	if _, err := c.CreateUser(context.Background(), NewUser{Username: "taken"}); err == nil {
		t.Fatal("want an error for a 409")
	}
}

func TestCountGuestsFiltersOnAttribute(t *testing.T) {
	f := newFake(t)
	f.users = []map[string]any{{"id": "a"}, {"id": "b"}}
	c := f.client(nil)

	n, err := c.CountGuests(context.Background())
	if err != nil {
		t.Fatalf("CountGuests: %v", err)
	}
	if n != 2 {
		t.Fatalf("want 2, got %d", n)
	}
	if f.lastQuery["q"] != "guest:true" {
		t.Fatalf("want q=guest:true, got %q", f.lastQuery["q"])
	}
}

func TestListGuestsPages(t *testing.T) {
	f := newFake(t)
	base := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	for i := range 250 {
		f.users = append(f.users, map[string]any{
			"id":               fmt.Sprintf("u-%d", i),
			"username":         fmt.Sprintf("guest-%08x", i),
			"createdTimestamp": base.Add(time.Duration(i) * time.Second).UnixMilli(),
		})
	}
	c := f.client(nil)

	users, err := c.ListGuests(context.Background())
	if err != nil {
		t.Fatalf("ListGuests: %v", err)
	}
	if len(users) != 250 {
		t.Fatalf("want 250 users, got %d", len(users))
	}
	if users[249].ID != "u-249" || !users[249].CreatedAt.Equal(base.Add(249*time.Second)) {
		t.Fatalf("unexpected last user %+v", users[249])
	}
	if f.lastQuery["q"] != "guest:true" {
		t.Fatalf("want q=guest:true, got %q", f.lastQuery["q"])
	}
}

func TestDeleteUserIgnoresMissing(t *testing.T) {
	f := newFake(t)
	c := f.client(nil)

	if err := c.DeleteUser(context.Background(), "u-1"); err != nil {
		t.Fatalf("DeleteUser: %v", err)
	}
	if err := c.DeleteUser(context.Background(), "missing"); err != nil {
		t.Fatalf("DeleteUser(missing): %v", err)
	}
	if len(f.deleted) != 1 || f.deleted[0] != "u-1" {
		t.Fatalf("deleted = %v", f.deleted)
	}
}

func TestIsGuestReadsAttribute(t *testing.T) {
	f := newFake(t)
	f.users = []map[string]any{
		{"id": "g", "attributes": map[string][]string{"guest": {"true"}, "tier": {"beta"}}},
		{"id": "r", "attributes": map[string][]string{"guest": {"false"}}},
		{"id": "bare"},
	}
	c := f.client(nil)

	for id, want := range map[string]bool{"g": true, "r": false, "bare": false} {
		got, err := c.IsGuest(context.Background(), id)
		if err != nil {
			t.Fatalf("IsGuest(%s): %v", id, err)
		}
		if got != want {
			t.Errorf("IsGuest(%s) = %v, want %v", id, got, want)
		}
	}
	if _, err := c.IsGuest(context.Background(), "missing"); !errors.Is(err, ErrUserNotFound) {
		t.Fatalf("IsGuest(missing): want ErrUserNotFound, got %v", err)
	}
}

func TestAdminTokenCachedUntilNearExpiry(t *testing.T) {
	f := newFake(t)
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	c := f.client(func() time.Time { return now })
	ctx := context.Background()

	for range 3 {
		if _, err := c.CountGuests(ctx); err != nil {
			t.Fatalf("CountGuests: %v", err)
		}
	}
	if f.adminGrants != 1 {
		t.Fatalf("want 1 admin grant, got %d", f.adminGrants)
	}

	// expires_in is 300s; within the skew of expiry a new token is fetched.
	now = now.Add(290 * time.Second)
	if _, err := c.CountGuests(ctx); err != nil {
		t.Fatalf("CountGuests: %v", err)
	}
	if f.adminGrants != 2 {
		t.Fatalf("want 2 admin grants, got %d", f.adminGrants)
	}
}

func TestAdminRetriesOnceAfter401(t *testing.T) {
	f := newFake(t)
	c := f.client(nil)
	ctx := context.Background()

	if _, err := c.CountGuests(ctx); err != nil {
		t.Fatalf("CountGuests: %v", err)
	}
	f.mu.Lock()
	f.rejectNext = true
	f.mu.Unlock()
	if _, err := c.CountGuests(ctx); err != nil {
		t.Fatalf("CountGuests after revoke: %v", err)
	}
	if f.adminGrants != 2 {
		t.Fatalf("want a fresh admin grant after the 401, got %d grants", f.adminGrants)
	}
}

func TestListGuestsMissingCreatedIsZero(t *testing.T) {
	f := newFake(t)
	f.users = []map[string]any{{"id": "u-0", "username": "guest-00000000"}}
	c := f.client(nil)

	users, err := c.ListGuests(context.Background())
	if err != nil {
		t.Fatalf("ListGuests: %v", err)
	}
	if len(users) != 1 || !users[0].CreatedAt.IsZero() {
		t.Fatalf("want one user with a zero CreatedAt, got %+v", users)
	}
}
