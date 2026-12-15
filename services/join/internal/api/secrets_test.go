package api

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/day0ops/hail/services/join/internal/guests"
	"github.com/day0ops/hail/services/join/internal/keycloak"
)

const (
	testJoinSecret  = "join-client-secret-value"
	testAdminSecret = "admin-client-secret-value"
	testAdminToken  = "admin-access-token-value"
)

// leakyKeycloak is a fake Keycloak that echoes credentials back in its
// error responses, so any code path logging a response body leaks them.
type leakyKeycloak struct {
	mu        sync.Mutex
	failGrant bool
	created   time.Time
	users     map[string]string // id -> password
	secrets   []string          // every password and token handed out
}

func (k *leakyKeycloak) remember(s string) string {
	k.secrets = append(k.secrets, s)
	return s
}

func (k *leakyKeycloak) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		k.mu.Lock()
		defer k.mu.Unlock()
		f := r.PostForm
		switch f.Get("grant_type") {
		case "client_credentials":
			writeTestJSON(w, http.StatusOK, map[string]any{"access_token": testAdminToken, "expires_in": 300})
		case "password":
			if k.failGrant {
				writeTestJSON(w, http.StatusServiceUnavailable, map[string]string{
					"error":             "temporarily_unavailable",
					"error_description": "password " + f.Get("password") + " secret " + f.Get("client_secret"),
				})
				return
			}
			for id := range k.users {
				if k.users[id] == f.Get("password") {
					writeTestJSON(w, http.StatusOK, k.tokens(id))
					return
				}
			}
			writeTestJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid_grant"})
		case "refresh_token":
			id, ok := strings.CutPrefix(f.Get("refresh_token"), "refresh-token-for-")
			if _, live := k.users[id]; !ok || !live {
				writeTestJSON(w, http.StatusBadRequest, map[string]string{
					"error":             "invalid_grant",
					"error_description": "token " + f.Get("refresh_token"),
				})
				return
			}
			writeTestJSON(w, http.StatusOK, k.tokens(id))
		}
	})
	mux.HandleFunc("GET /auth/admin/realms/hail/users/count", func(w http.ResponseWriter, _ *http.Request) {
		k.mu.Lock()
		defer k.mu.Unlock()
		writeTestJSON(w, http.StatusOK, len(k.users))
	})
	mux.HandleFunc("GET /auth/admin/realms/hail/users", func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		defer k.mu.Unlock()
		out := []map[string]any{}
		if r.URL.Query().Get("first") == "0" {
			for id := range k.users {
				out = append(out, map[string]any{"id": id, "username": "guest-" + id, "createdTimestamp": k.created.UnixMilli()})
			}
		}
		writeTestJSON(w, http.StatusOK, out)
	})
	mux.HandleFunc("POST /auth/admin/realms/hail/users", func(w http.ResponseWriter, r *http.Request) {
		var u keycloak.NewUser
		_ = json.NewDecoder(r.Body).Decode(&u)
		k.mu.Lock()
		defer k.mu.Unlock()
		id := fmt.Sprintf("%08d", len(k.users)+1)
		k.users[id] = k.remember(u.Credentials[0].Value)
		w.Header().Set("Location", "/auth/admin/realms/hail/users/"+id)
		w.WriteHeader(http.StatusCreated)
	})
	mux.HandleFunc("DELETE /auth/admin/realms/hail/users/{id}", func(w http.ResponseWriter, r *http.Request) {
		k.mu.Lock()
		defer k.mu.Unlock()
		delete(k.users, r.PathValue("id"))
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func (k *leakyKeycloak) tokens(id string) map[string]any {
	payload, _ := json.Marshal(map[string]string{"sub": id, "name": "Guest 7F3A", "tier": "standard"})
	return map[string]any{
		"access_token":       k.remember("e30." + base64.RawURLEncoding.EncodeToString(payload) + ".sig"),
		"refresh_token":      k.remember("refresh-token-for-" + id),
		"expires_in":         300,
		"refresh_expires_in": 36000,
	}
}

func writeTestJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

type staticCodes struct{}

func (staticCodes) Get(context.Context) (string, error)    { return "ABC234", nil }
func (staticCodes) Rotate(context.Context) (string, error) { return "ABC234", nil }
func (staticCodes) Check(_ context.Context, c string) (bool, error) {
	return c == "ABC234", nil
}

// TestSecretsNeverLogged drives every join path, including the failing
// ones that log, against a Keycloak that echoes credentials in its errors,
// and asserts no secret, password or token reaches the log.
func TestSecretsNeverLogged(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })

	kc := &leakyKeycloak{users: map[string]string{}, created: time.Now().Add(-5 * time.Hour)}
	kcSrv := httptest.NewServer(kc.handler())
	t.Cleanup(kcSrv.Close)
	var historyUp atomic.Bool
	historySrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !historyUp.Load() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte(`{"deleted":0}`))
	}))
	t.Cleanup(historySrv.Close)

	svc := &guests.Service{
		Keycloak: &keycloak.Client{
			BaseURL:     kcSrv.URL + "/auth",
			TokenURL:    kcSrv.URL + "/token",
			JoinSecret:  testJoinSecret,
			AdminSecret: testAdminSecret,
		},
		History:        &guests.HTTPHistory{BaseURL: historySrv.URL},
		Codes:          staticCodes{},
		Cap:            100,
		TTL:            4 * time.Hour,
		Limiter:        rate.NewLimiter(rate.Inf, 0),
		InvalidLimiter: guests.NewIPLimiter(rate.Inf, 0, 100),
	}
	a := &API{Guests: svc, Codes: staticCodes{}, PublicURL: "http://localhost:8080", Cap: 100}
	pub, admin := a.PublicHandler(), a.AdminHandler()

	rec := do(t, pub, http.MethodPost, "/", `{"code":"ABC234"}`)
	if rec.Code != http.StatusOK {
		t.Fatalf("join: %d %s", rec.Code, rec.Body)
	}
	var joined struct {
		RefreshToken string `json:"refreshToken"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &joined)
	if rec := do(t, pub, http.MethodPost, "/refresh", `{"refreshToken":"`+joined.RefreshToken+`"}`); rec.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s", rec.Code, rec.Body)
	}

	kc.mu.Lock()
	kc.failGrant = true
	kc.mu.Unlock()
	if rec := do(t, pub, http.MethodPost, "/", `{"code":"ABC234"}`); rec.Code != http.StatusInternalServerError {
		t.Fatalf("join with failing sign-in: %d %s", rec.Code, rec.Body)
	}

	// History is down: the janitor and End both fail and log.
	if _, err := svc.Sweep(context.Background()); err == nil {
		t.Fatal("want the sweep to fail while history is down")
	}
	if rec := do(t, admin, http.MethodDelete, "/guests", ""); rec.Code != http.StatusInternalServerError {
		t.Fatalf("end with history down: %d %s", rec.Code, rec.Body)
	}

	historyUp.Store(true)
	if rec := do(t, admin, http.MethodDelete, "/guests", ""); rec.Code != http.StatusOK {
		t.Fatalf("end: %d %s", rec.Code, rec.Body)
	}
	if rec := do(t, pub, http.MethodPost, "/refresh", `{"refreshToken":"`+joined.RefreshToken+`"}`); rec.Code != http.StatusUnauthorized {
		t.Fatalf("refresh after end: %d %s", rec.Code, rec.Body)
	}

	out := logs.String()
	if out == "" {
		t.Fatal("no log output captured; the failure paths should have logged")
	}
	kc.mu.Lock()
	secrets := append([]string{testJoinSecret, testAdminSecret, testAdminToken}, kc.secrets...)
	kc.mu.Unlock()
	if len(secrets) < 6 {
		t.Fatalf("expected passwords and tokens to have been issued, got %d secrets", len(secrets))
	}
	for _, s := range secrets {
		if strings.Contains(out, s) {
			t.Errorf("log contains a secret value (len %d)", len(s))
		}
	}
}
