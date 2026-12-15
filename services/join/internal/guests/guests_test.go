package guests

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	mrand "math/rand/v2"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/time/rate"

	"github.com/day0ops/hail/services/join/internal/keycloak"
)

const validCode = "ABC234"

type fakeUser struct {
	rep     keycloak.NewUser
	created time.Time
}

// fakeKeycloak is an in-memory Keycloak realm. delay widens the window
// between counting and creating, to provoke cap races.
type fakeKeycloak struct {
	now       func() time.Time
	delay     time.Duration
	failGrant bool

	mu      sync.Mutex
	nextID  int
	users   map[string]fakeUser
	grants  []string
	deleted []string
	created atomic.Int64
	events  *[]string
}

func newFakeKeycloak(now func() time.Time) *fakeKeycloak {
	return &fakeKeycloak{now: now, users: map[string]fakeUser{}}
}

func (f *fakeKeycloak) record(e string) {
	if f.events != nil {
		*f.events = append(*f.events, e)
	}
}

func (f *fakeKeycloak) CountGuests(context.Context) (int, error) {
	f.mu.Lock()
	n := len(f.users)
	f.mu.Unlock()
	time.Sleep(f.delay)
	return n, nil
}

func (f *fakeKeycloak) CreateUser(ctx context.Context, u keycloak.NewUser) (string, error) {
	time.Sleep(f.delay)
	// Like a real HTTP call, a cancelled context fails the request.
	if err := ctx.Err(); err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.nextID++
	id := fmt.Sprintf("id-%d", f.nextID)
	f.users[id] = fakeUser{rep: u, created: f.now()}
	f.created.Add(1)
	return id, nil
}

func (f *fakeKeycloak) ListGuests(context.Context) ([]keycloak.User, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []keycloak.User
	for id, u := range f.users {
		out = append(out, keycloak.User{ID: id, CreatedAt: u.created})
	}
	return out, nil
}

func (f *fakeKeycloak) DeleteUser(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.users, id)
	f.deleted = append(f.deleted, id)
	f.record("user:" + id)
	return nil
}

func (f *fakeKeycloak) tokens(id string) keycloak.Tokens {
	u := f.users[id]
	return keycloak.Tokens{
		AccessToken:      "access-" + id,
		RefreshToken:     "refresh-" + id,
		ExpiresIn:        300,
		RefreshExpiresIn: 36000,
		Subject:          id,
		Name:             u.rep.FirstName + " " + u.rep.LastName,
		Tier:             u.rep.Attributes["tier"][0],
	}
}

func (f *fakeKeycloak) PasswordGrant(ctx context.Context, username, password string) (keycloak.Tokens, error) {
	if err := ctx.Err(); err != nil {
		return keycloak.Tokens{}, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.grants = append(f.grants, username)
	if f.failGrant {
		return keycloak.Tokens{}, errors.New("token endpoint status 503")
	}
	for id, u := range f.users {
		if u.rep.Username == username && u.rep.Credentials[0].Value == password {
			return f.tokens(id), nil
		}
	}
	return keycloak.Tokens{}, keycloak.ErrInvalidGrant
}

func (f *fakeKeycloak) Refresh(_ context.Context, refreshToken string) (keycloak.Tokens, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for id := range f.users {
		if refreshToken == "refresh-"+id {
			return f.tokens(id), nil
		}
	}
	return keycloak.Tokens{}, keycloak.ErrInvalidGrant
}

type fakeHistory struct {
	mu           sync.Mutex
	fail         map[string]bool
	failGuests   bool
	deleted      []string
	guestDeletes int
	events       *[]string
}

func (h *fakeHistory) DeleteGuests(context.Context) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failGuests {
		return errors.New("history unavailable")
	}
	h.guestDeletes++
	if h.events != nil {
		*h.events = append(*h.events, "history:guest-rides")
	}
	return nil
}

func (h *fakeHistory) DeleteRider(_ context.Context, riderID string) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.fail[riderID] {
		return errors.New("history unavailable")
	}
	h.deleted = append(h.deleted, riderID)
	if h.events != nil {
		*h.events = append(*h.events, "history:"+riderID)
	}
	return nil
}

type fakeCodes struct{}

func (fakeCodes) Check(_ context.Context, c string) (bool, error) { return c == validCode, nil }

func newService(kc *fakeKeycloak, h *fakeHistory, now func() time.Time) *Service {
	return &Service{
		Keycloak: kc,
		History:  h,
		Codes:    fakeCodes{},
		Cap:      100,
		TTL:      4 * time.Hour,
		Limiter:  rate.NewLimiter(rate.Inf, 0),
		Now:      now,
	}
}

func fixedNow() func() time.Time {
	t := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	return func() time.Time { return t }
}

func TestJoinCreatesGuestAndSignsIn(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())

	got, err := s.Join(context.Background(), validCode)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if len(kc.users) != 1 {
		t.Fatalf("want 1 user, got %d", len(kc.users))
	}
	var id string
	var u keycloak.NewUser
	for k, v := range kc.users {
		id, u = k, v.rep
	}

	if !regexp.MustCompile(`^guest-[0-9a-f]{8}$`).MatchString(u.Username) {
		t.Errorf("username %q", u.Username)
	}
	if u.FirstName != "Guest" || !regexp.MustCompile(`^[0-9A-F]{4}$`).MatchString(u.LastName) {
		t.Errorf("name %q %q", u.FirstName, u.LastName)
	}
	if u.Email != u.Username+"@guests.hail.invalid" || !u.EmailVerified {
		t.Errorf("email %q verified=%v", u.Email, u.EmailVerified)
	}
	if !u.Enabled {
		t.Error("user not enabled")
	}
	if u.RequiredActions == nil || len(u.RequiredActions) != 0 {
		t.Errorf("want empty, non-nil required actions, got %#v", u.RequiredActions)
	}
	if g := u.Attributes["guest"]; len(g) != 1 || g[0] != "true" {
		t.Errorf("guest attribute %v", g)
	}
	if tier := u.Attributes["tier"]; len(tier) != 1 || (tier[0] != "standard" && tier[0] != "beta") {
		t.Errorf("tier attribute %v", tier)
	}
	if len(u.Credentials) != 1 || u.Credentials[0].Type != "password" || u.Credentials[0].Temporary {
		t.Fatalf("credentials %d", len(u.Credentials))
	}
	raw, err := base64.RawURLEncoding.DecodeString(u.Credentials[0].Value)
	if err != nil || len(raw) != 32 {
		t.Errorf("password is not 32 random bytes (len %d, err %v)", len(raw), err)
	}
	if len(kc.grants) != 1 || kc.grants[0] != u.Username {
		t.Errorf("grants %v", kc.grants)
	}

	if got.AccessToken != "access-"+id || got.RefreshToken != "refresh-"+id || got.ExpiresIn != 300 || got.RefreshExpiresIn != 36000 {
		t.Errorf("tokens for %s not returned", id)
	}
	if got.Guest.ID != id || got.Guest.Name != "Guest "+u.LastName || got.Guest.Tier != u.Attributes["tier"][0] {
		t.Errorf("guest %+v", got.Guest)
	}
}

func TestJoinPasswordsDiffer(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())
	seen := map[string]bool{}
	for range 20 {
		if _, err := s.Join(context.Background(), validCode); err != nil {
			t.Fatalf("Join: %v", err)
		}
	}
	for _, u := range kc.users {
		if seen[u.rep.Credentials[0].Value] {
			t.Fatal("two guests share a password")
		}
		seen[u.rep.Credentials[0].Value] = true
	}
}

func TestBetaShareAboutAThird(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())
	s.Cap = 2000
	// Seeded so the share is the same on every run.
	s.Rand = mrand.NewChaCha8([32]byte{1})

	beta := 0
	for range 1000 {
		g, err := s.Join(context.Background(), validCode)
		if err != nil {
			t.Fatalf("Join: %v", err)
		}
		if g.Guest.Tier == "beta" {
			beta++
		}
	}
	if beta < 280 || beta > 380 {
		t.Fatalf("want 28-38%% beta, got %d of 1000", beta)
	}
}

func TestInvalidCodeRejected(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())

	if _, err := s.Join(context.Background(), "ZZZZZZ"); !errors.Is(err, ErrInvalidCode) {
		t.Fatalf("want ErrInvalidCode, got %v", err)
	}
	if len(kc.users) != 0 {
		t.Fatal("a user was created for an invalid code")
	}
}

func TestJoinNeverExceedsCapUnderConcurrency(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	kc.delay = time.Millisecond
	s := newService(kc, &fakeHistory{}, fixedNow())

	var wg sync.WaitGroup
	var capped atomic.Int64
	errs := make(chan error, 200)
	for range 200 {
		wg.Go(func() {
			_, err := s.Join(context.Background(), validCode)
			switch {
			case errors.Is(err, ErrCapReached):
				capped.Add(1)
			case err != nil:
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("Join: %v", err)
	}
	if n := kc.created.Load(); n != 100 {
		t.Fatalf("want exactly 100 guests created, got %d", n)
	}
	if capped.Load() != 100 {
		t.Fatalf("want 100 cap rejections, got %d", capped.Load())
	}
}

func TestRateLimitedHasRetryAfter(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())
	s.Limiter = rate.NewLimiter(5, 10)

	for i := range 10 {
		if _, err := s.Join(context.Background(), validCode); err != nil {
			t.Fatalf("join %d within the burst: %v", i, err)
		}
	}
	_, err := s.Join(context.Background(), validCode)
	var rl *RateLimitedError
	if !errors.As(err, &rl) {
		t.Fatalf("want RateLimitedError, got %v", err)
	}
	if rl.RetryAfter <= 0 || rl.RetryAfter > time.Second {
		t.Fatalf("want a retry-after within 1s at 5/s, got %v", rl.RetryAfter)
	}
	if len(kc.users) != 10 {
		t.Fatalf("want 10 users, got %d", len(kc.users))
	}
}

func TestInvalidCodesNeverRateLimited(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())
	s.Limiter = rate.NewLimiter(5, 10)

	for i := range 100 {
		if _, err := s.Join(context.Background(), "ZZZZZZ"); !errors.Is(err, ErrInvalidCode) {
			t.Fatalf("wrong code %d: want ErrInvalidCode, got %v", i, err)
		}
	}
	// Wrong guesses spent none of the burst, so real guests still get in.
	for i := range 10 {
		if _, err := s.Join(context.Background(), validCode); err != nil {
			t.Fatalf("valid join %d after wrong guesses: %v", i, err)
		}
	}
}

func TestRefreshAfterDeleteIsSessionEnded(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())
	ctx := context.Background()

	g, err := s.Join(ctx, validCode)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	refreshed, err := s.Refresh(ctx, g.RefreshToken)
	if err != nil {
		t.Fatalf("Refresh: %v", err)
	}
	if refreshed.Guest != g.Guest {
		t.Fatalf("refreshed guest %+v, want %+v", refreshed.Guest, g.Guest)
	}

	if _, err := s.End(ctx); err != nil {
		t.Fatalf("End: %v", err)
	}
	if _, err := s.Refresh(ctx, g.RefreshToken); !errors.Is(err, ErrSessionEnded) {
		t.Fatalf("want ErrSessionEnded, got %v", err)
	}
}

func TestJanitorDeletesExpiredGuestsWithHistory(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	var events []string
	kc := newFakeKeycloak(clock)
	kc.events = &events
	h := &fakeHistory{events: &events}
	s := newService(kc, h, clock)
	ctx := context.Background()

	old, err := s.Join(ctx, validCode)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	now = now.Add(3 * time.Hour)
	fresh, err := s.Join(ctx, validCode)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	now = now.Add(time.Hour + time.Second)

	n, err := s.Sweep(ctx)
	if err != nil {
		t.Fatalf("Sweep: %v", err)
	}
	if n != 1 {
		t.Fatalf("want 1 deleted, got %d", n)
	}
	want := []string{"history:" + old.Guest.ID, "user:" + old.Guest.ID}
	if fmt.Sprint(events) != fmt.Sprint(want) {
		t.Fatalf("events %v, want %v", events, want)
	}
	if _, ok := kc.users[fresh.Guest.ID]; !ok {
		t.Fatal("the fresh guest was deleted")
	}
}

func TestJanitorKeepsUserWhenHistoryDeleteFails(t *testing.T) {
	now := time.Date(2026, 12, 15, 10, 0, 0, 0, time.UTC)
	clock := func() time.Time { return now }
	kc := newFakeKeycloak(clock)
	h := &fakeHistory{fail: map[string]bool{}}
	s := newService(kc, h, clock)
	ctx := context.Background()

	g, err := s.Join(ctx, validCode)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	now = now.Add(5 * time.Hour)
	h.fail[g.Guest.ID] = true

	if n, err := s.Sweep(ctx); err == nil || n != 0 {
		t.Fatalf("Sweep = %d, %v; want 0 and an error", n, err)
	}
	if _, ok := kc.users[g.Guest.ID]; !ok {
		t.Fatal("user deleted although its history delete failed")
	}

	// The next pass retries once history is reachable again.
	h.fail[g.Guest.ID] = false
	if n, err := s.Sweep(ctx); err != nil || n != 1 {
		t.Fatalf("retry Sweep = %d, %v; want 1, nil", n, err)
	}
	if _, ok := kc.users[g.Guest.ID]; ok {
		t.Fatal("user kept after a successful retry")
	}
}

func TestEndDeletesAllGuests(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	h := &fakeHistory{}
	s := newService(kc, h, fixedNow())
	ctx := context.Background()

	for range 5 {
		if _, err := s.Join(ctx, validCode); err != nil {
			t.Fatalf("Join: %v", err)
		}
	}
	n, err := s.End(ctx)
	if err != nil {
		t.Fatalf("End: %v", err)
	}
	if n != 5 || len(kc.users) != 0 || len(h.deleted) != 5 {
		t.Fatalf("End deleted %d; %d users left, %d histories deleted", n, len(kc.users), len(h.deleted))
	}
}

func TestJoinDeletesUserWhenSignInFails(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	kc.failGrant = true
	s := newService(kc, &fakeHistory{}, fixedNow())

	if _, err := s.Join(context.Background(), validCode); err == nil {
		t.Fatal("want an error when sign-in fails")
	}
	if len(kc.users) != 0 || len(kc.deleted) != 1 {
		t.Fatalf("want the created user deleted; %d left, %d deleted", len(kc.users), len(kc.deleted))
	}
}

func TestJoinSurvivesCancelledRequest(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	// The guest is created and signed in, so no orphan holds a cap slot.
	if _, err := s.Join(ctx, validCode); err != nil {
		t.Fatalf("Join with a cancelled request: %v", err)
	}
	if len(kc.users) != 1 || len(kc.grants) != 1 {
		t.Fatalf("want 1 user signed in, got %d users, %d grants", len(kc.users), len(kc.grants))
	}
}

func TestJanitorKeepsGuestWithoutCreatedTime(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	s := newService(kc, &fakeHistory{}, fixedNow())
	g, err := s.Join(context.Background(), validCode)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	u := kc.users[g.Guest.ID]
	u.created = time.Time{}
	kc.users[g.Guest.ID] = u

	if n, err := s.Sweep(context.Background()); err != nil || n != 0 {
		t.Fatalf("Sweep = %d, %v; want 0, nil", n, err)
	}
	if _, ok := kc.users[g.Guest.ID]; !ok {
		t.Fatal("a guest without a creation time was deleted")
	}
}

func TestEndDeletesGuestRidesLast(t *testing.T) {
	var events []string
	kc := newFakeKeycloak(fixedNow())
	kc.events = &events
	h := &fakeHistory{events: &events}
	s := newService(kc, h, fixedNow())
	ctx := context.Background()

	g, err := s.Join(ctx, validCode)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	if _, err := s.End(ctx); err != nil {
		t.Fatalf("End: %v", err)
	}
	want := []string{"history:" + g.Guest.ID, "user:" + g.Guest.ID, "history:guest-rides"}
	if fmt.Sprint(events) != fmt.Sprint(want) {
		t.Fatalf("events %v, want %v", events, want)
	}
}

func TestEndSurfacesGuestRidesError(t *testing.T) {
	kc := newFakeKeycloak(fixedNow())
	h := &fakeHistory{failGuests: true}
	s := newService(kc, h, fixedNow())
	ctx := context.Background()

	if _, err := s.Join(ctx, validCode); err != nil {
		t.Fatalf("Join: %v", err)
	}
	n, err := s.End(ctx)
	if err == nil || !strings.Contains(err.Error(), "guest rides") {
		t.Fatalf("want the guest-rides error, got %v", err)
	}
	if n != 1 || len(kc.users) != 0 {
		t.Fatalf("End deleted %d, %d users left; want the guest still deleted", n, len(kc.users))
	}
}
