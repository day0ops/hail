// Package guests creates, refreshes and removes guest riders: real
// Keycloak users made on demand, capped in number, removed with their ride
// history when they expire or the session ends.
package guests

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/join/internal/keycloak"
)

const (
	emailDomain   = "guests.hail.invalid"
	passwordBytes = 32
	// joinTimeout bounds creating and signing in one guest.
	joinTimeout = 10 * time.Second
	// deleteTimeout bounds deleting one guest that leaves.
	deleteTimeout = 10 * time.Second
)

// Errors returned by Join, Refresh and DeleteGuest.
var (
	ErrInvalidCode  = errors.New("guests: invalid join code")
	ErrCapReached   = errors.New("guests: guest cap reached")
	ErrSessionEnded = errors.New("guests: guest session ended")
	ErrNotGuest     = errors.New("guests: not a guest")
)

// RateLimitedError is returned by Join when the global join rate is
// exceeded, or when the client IP has spent its wrong-code burst. RetryAfter
// is when the next attempt would be admitted.
type RateLimitedError struct {
	RetryAfter time.Duration
}

// Error reports the wait.
func (e *RateLimitedError) Error() string {
	return fmt.Sprintf("guests: join rate exceeded, retry after %v", e.RetryAfter)
}

// Keycloak is the part of keycloak.Client the service uses.
type Keycloak interface {
	CountGuests(ctx context.Context) (int, error)
	CreateUser(ctx context.Context, u keycloak.NewUser) (string, error)
	ListGuests(ctx context.Context) ([]keycloak.User, error)
	IsGuest(ctx context.Context, id string) (bool, error)
	DeleteUser(ctx context.Context, id string) error
	PasswordGrant(ctx context.Context, username, password string) (keycloak.Tokens, error)
	Refresh(ctx context.Context, refreshToken string) (keycloak.Tokens, error)
}

// History deletes ride history.
type History interface {
	// DeleteRider deletes one rider's history.
	DeleteRider(ctx context.Context, riderID string) error
	// DeleteGuests deletes every guest ride, including rows of guests
	// already gone from Keycloak.
	DeleteGuests(ctx context.Context) error
}

// Codes checks a submitted join code.
type Codes interface {
	Check(ctx context.Context, code string) (bool, error)
}

// Service runs guest joins, refreshes, the expiry janitor and End. The
// cap is enforced in-process, so exactly one replica may run.
type Service struct {
	Keycloak Keycloak
	History  History
	Codes    Codes
	// Cap is the most live guests at once.
	Cap int
	// TTL is how long a guest lives before the janitor deletes it.
	TTL time.Duration
	// Limiter is the global join rate, shared by every caller.
	Limiter *rate.Limiter
	// InvalidLimiter holds a wrong-code bucket per client IP. Only wrong
	// codes spend from it; once an IP's bucket is empty, that IP's codes are
	// refused before they are checked, so a guesser learns nothing more.
	InvalidLimiter *IPLimiter
	// Rand defaults to crypto/rand.Reader.
	Rand io.Reader
	// Now defaults to time.Now.
	Now func() time.Time

	// capMu serializes counting and creating, so racing joins never
	// overshoot Cap.
	capMu sync.Mutex
}

// Join admits one guest from clientIP: unless clientIP has spent its
// wrong-code burst, it checks the code and then the global rate, creates a
// Keycloak guest user under the cap and signs it in.
func (s *Service) Join(ctx context.Context, code, clientIP string) (api.GuestTokens, error) {
	refund, err := s.InvalidLimiter.Take(clientIP, s.now())
	if err != nil {
		return api.GuestTokens{}, err
	}
	// The code is checked before the global rate so wrong guesses can't
	// spend the room's join rate and lock real guests out with 429s.
	ok, err := s.Codes.Check(ctx, code)
	if err != nil {
		refund()
		return api.GuestTokens{}, err
	}
	if !ok {
		// The reserved token stays spent: that's what rate-limits guessing.
		return api.GuestTokens{}, ErrInvalidCode
	}
	refund()
	if err := admit(s.Limiter, s.now()); err != nil {
		return api.GuestTokens{}, err
	}

	u, err := s.newGuest()
	if err != nil {
		return api.GuestTokens{}, err
	}
	// Detached from the request: a client leaving after Keycloak commits the
	// create must not orphan a guest that holds a cap slot for TTL.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), joinTimeout)
	defer cancel()
	id, err := s.create(ctx, u)
	if err != nil {
		return api.GuestTokens{}, err
	}
	tok, err := s.Keycloak.PasswordGrant(ctx, u.Username, u.Credentials[0].Value)
	if err != nil {
		// A user nobody can sign in as would hold a cap slot for TTL.
		if delErr := s.Keycloak.DeleteUser(ctx, id); delErr != nil {
			log.Printf("join: delete guest %s after failed sign-in: %v", id, delErr)
		}
		return api.GuestTokens{}, fmt.Errorf("guests: sign in %s: %w", u.Username, err)
	}
	return toAPI(tok), nil
}

func admit(l *rate.Limiter, now time.Time) error {
	r := l.ReserveN(now, 1)
	if !r.OK() {
		return &RateLimitedError{RetryAfter: time.Second}
	}
	if d := r.DelayFrom(now); d > 0 {
		r.CancelAt(now)
		return &RateLimitedError{RetryAfter: d}
	}
	return nil
}

func (s *Service) create(ctx context.Context, u keycloak.NewUser) (string, error) {
	s.capMu.Lock()
	defer s.capMu.Unlock()
	n, err := s.Keycloak.CountGuests(ctx)
	if err != nil {
		return "", err
	}
	if n >= s.Cap {
		return "", ErrCapReached
	}
	return s.Keycloak.CreateUser(ctx, u)
}

// newGuest builds a ready-to-sign-in guest with a random username, tier
// (about a third beta) and 32-byte password.
func (s *Service) newGuest() (keycloak.NewUser, error) {
	src := s.rand()
	buf := make([]byte, 4+passwordBytes)
	if _, err := io.ReadFull(src, buf); err != nil {
		return keycloak.NewUser{}, fmt.Errorf("guests: read random: %w", err)
	}
	third, err := rand.Int(src, big.NewInt(3))
	if err != nil {
		return keycloak.NewUser{}, fmt.Errorf("guests: read random: %w", err)
	}
	tier := "standard"
	if third.Sign() == 0 {
		tier = "beta"
	}
	username := "guest-" + hex.EncodeToString(buf[:4])
	return keycloak.NewUser{
		Username:        username,
		Enabled:         true,
		FirstName:       "Guest",
		Email:           username + "@" + emailDomain,
		EmailVerified:   true,
		RequiredActions: []string{},
		Attributes:      map[string][]string{"guest": {"true"}, "tier": {tier}},
		Credentials: []keycloak.Credential{{
			Type:  "password",
			Value: base64.RawURLEncoding.EncodeToString(buf[4:]),
		}},
	}, nil
}

// Refresh exchanges a guest's refresh token for new tokens. It returns
// ErrSessionEnded once the guest or its session is gone.
func (s *Service) Refresh(ctx context.Context, refreshToken string) (api.GuestTokens, error) {
	tok, err := s.Keycloak.Refresh(ctx, refreshToken)
	if errors.Is(err, keycloak.ErrInvalidGrant) {
		return api.GuestTokens{}, ErrSessionEnded
	}
	if err != nil {
		return api.GuestTokens{}, err
	}
	return toAPI(tok), nil
}

// Count returns the number of live guests.
func (s *Service) Count(ctx context.Context) (int, error) {
	return s.Keycloak.CountGuests(ctx)
}

// DeleteGuest deletes guest id's history and then the user, for a guest
// leaving on its own. It returns ErrNotGuest unless Keycloak says id is a
// guest, so a forged guest header can never delete a regular rider. A user
// already gone counts as deleted.
func (s *Service) DeleteGuest(ctx context.Context, id string) error {
	// Detached from the request: a leaving guest's page navigates away, and a
	// delete stopped halfway leaves a guest that holds a cap slot for TTL.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), deleteTimeout)
	defer cancel()
	guest, err := s.Keycloak.IsGuest(ctx, id)
	if errors.Is(err, keycloak.ErrUserNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	if !guest {
		return ErrNotGuest
	}
	if err := s.History.DeleteRider(ctx, id); err != nil {
		return fmt.Errorf("guests: delete history of %s: %w", id, err)
	}
	if err := s.Keycloak.DeleteUser(ctx, id); err != nil {
		return fmt.Errorf("guests: delete user %s: %w", id, err)
	}
	return nil
}

// Sweep deletes every guest older than TTL with its history, and returns
// how many it deleted. A guest whose history delete fails is kept for the
// next sweep, so no history outlives its user. A guest without a creation
// time is never treated as expired.
func (s *Service) Sweep(ctx context.Context) (int, error) {
	cutoff := s.now().Add(-s.TTL)
	return s.deleteWhere(ctx, func(u keycloak.User) bool {
		return !u.CreatedAt.IsZero() && u.CreatedAt.Before(cutoff)
	})
}

// End deletes every guest with its history, and returns how many it
// deleted. It then deletes all guest rides, catching rides that finished
// after their guest's own history delete.
func (s *Service) End(ctx context.Context) (int, error) {
	n, err := s.deleteWhere(ctx, func(keycloak.User) bool { return true })
	if histErr := s.History.DeleteGuests(ctx); histErr != nil {
		err = errors.Join(err, fmt.Errorf("guests: delete guest rides: %w", histErr))
	}
	return n, err
}

func (s *Service) deleteWhere(ctx context.Context, match func(keycloak.User) bool) (int, error) {
	users, err := s.Keycloak.ListGuests(ctx)
	if err != nil {
		return 0, err
	}
	var (
		deleted int
		errs    []error
	)
	for _, u := range users {
		if !match(u) {
			continue
		}
		if err := s.History.DeleteRider(ctx, u.ID); err != nil {
			errs = append(errs, fmt.Errorf("guests: delete history of %s: %w", u.ID, err))
			continue
		}
		if err := s.Keycloak.DeleteUser(ctx, u.ID); err != nil {
			errs = append(errs, fmt.Errorf("guests: delete user %s: %w", u.ID, err))
			continue
		}
		deleted++
	}
	return deleted, errors.Join(errs...)
}

// RunJanitor sweeps at once and then every interval until ctx ends.
func (s *Service) RunJanitor(ctx context.Context, interval time.Duration) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		n, err := s.Sweep(ctx)
		if n > 0 {
			log.Printf("join: janitor deleted %d expired guests", n)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("join: janitor: %v", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// displayName names a guest after its rider ID, which is all the ops console
// knows a guest by, so both show the same name.
func displayName(id string) string {
	return "Guest " + strings.ToUpper(id[:min(4, len(id))])
}

func toAPI(t keycloak.Tokens) api.GuestTokens {
	return api.GuestTokens{
		AccessToken:      t.AccessToken,
		RefreshToken:     t.RefreshToken,
		ExpiresIn:        t.ExpiresIn,
		RefreshExpiresIn: t.RefreshExpiresIn,
		Guest:            api.Guest{ID: t.Subject, Name: displayName(t.Subject), Tier: t.Tier},
	}
}

func (s *Service) rand() io.Reader {
	if s.Rand != nil {
		return s.Rand
	}
	return rand.Reader
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// HTTPHistory deletes history through history-service's admin port.
type HTTPHistory struct {
	// BaseURL is the admin base, e.g. http://history-service.rideshare:9090.
	BaseURL string
	// HTTP defaults to httpx.Client().
	HTTP *http.Client
}

// DeleteRider calls DELETE /riders/{riderID}.
func (h *HTTPHistory) DeleteRider(ctx context.Context, riderID string) error {
	return h.delete(ctx, "/riders/"+url.PathEscape(riderID))
}

// DeleteGuests calls DELETE /guest-rides.
func (h *HTTPHistory) DeleteGuests(ctx context.Context) error {
	return h.delete(ctx, "/guest-rides")
}

func (h *HTTPHistory) delete(ctx context.Context, rel string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodDelete, h.BaseURL+rel, nil)
	if err != nil {
		return fmt.Errorf("history: build request: %w", err)
	}
	client := h.HTTP
	if client == nil {
		client = httpx.Client()
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("history: %w", err)
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("history: DELETE %s status %d", rel, resp.StatusCode)
	}
	return nil
}
