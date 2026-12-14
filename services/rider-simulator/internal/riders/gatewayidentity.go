package riders

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
)

// AuthMode selects how the simulator identifies its riders.
type AuthMode string

// Supported auth modes.
const (
	// AuthDirect sets identity headers itself, for running without a gateway.
	AuthDirect AuthMode = "direct"
	// AuthGateway sends Keycloak bearer tokens for the gateway to validate.
	AuthGateway AuthMode = "gateway"
)

// ParseAuthMode parses the AUTH_MODE value: empty means direct.
func ParseAuthMode(v string) (AuthMode, error) {
	switch m := AuthMode(v); m {
	case "":
		return AuthDirect, nil
	case AuthDirect, AuthGateway:
		return m, nil
	}
	return "", fmt.Errorf("riders: AUTH_MODE must be %q or %q, got %q", AuthDirect, AuthGateway, v)
}

// refreshSkew is how long before expiry a token is replaced, so a request
// never reaches the gateway with a token about to lapse.
const refreshSkew = 30 * time.Second

// fetchTimeout bounds one token request.
const fetchTimeout = 10 * time.Second

// GatewayIdentity authenticates rider N with a Keycloak direct-grant token
// for user sim-rider-NN, and caches it per rider until shortly before it
// expires. The gateway derives the rider id and tier from the token claims.
// It is safe for concurrent use.
type GatewayIdentity struct {
	// TokenURL is the realm's OpenID Connect token endpoint.
	TokenURL string
	// ClientID is a public client with direct grants enabled.
	ClientID string
	// Password is the shared password of the simulated rider users.
	Password string
	// HTTP defaults to httpx.Client().
	HTTP *http.Client
	// Now defaults to time.Now.
	Now func() time.Time

	clientOnce sync.Once
	client     *http.Client

	mu     sync.Mutex
	tokens map[int]*cachedToken
}

type cachedToken struct {
	mu      sync.Mutex
	value   string
	expires time.Time
}

type tokenResponse struct {
	AccessToken string `json:"access_token"`
	ExpiresIn   int    `json:"expires_in"`
}

// Apply implements Identity. It fails when no token can be obtained.
func (g *GatewayIdentity) Apply(req *http.Request, riderIndex int) error {
	ct := g.entry(riderIndex)
	// Held across the fetch so concurrent requests of one rider share it.
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.value == "" || !g.now().Before(ct.expires.Add(-refreshSkew)) {
		tok, err := g.fetch(req, riderIndex)
		if err != nil {
			return fmt.Errorf("token for rider %d: %w", riderIndex+1, err)
		}
		ct.value = tok.AccessToken
		ct.expires = g.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	}
	req.Header.Set("Authorization", "Bearer "+ct.value)
	return nil
}

// Invalidate drops rider riderIndex's cached token so the next Apply fetches
// a new one, but only if it is still the one whose Authorization header
// value was rejected; a newer token fetched meanwhile is kept.
func (g *GatewayIdentity) Invalidate(riderIndex int, rejectedAuthorization string) {
	ct := g.entry(riderIndex)
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if "Bearer "+ct.value == rejectedAuthorization {
		ct.value = ""
	}
}

func (g *GatewayIdentity) entry(riderIndex int) *cachedToken {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tokens == nil {
		g.tokens = map[int]*cachedToken{}
	}
	ct, ok := g.tokens[riderIndex]
	if !ok {
		ct = &cachedToken{}
		g.tokens[riderIndex] = ct
	}
	return ct
}

func (g *GatewayIdentity) now() time.Time {
	if g.Now != nil {
		return g.Now()
	}
	return time.Now()
}

func (g *GatewayIdentity) fetch(orig *http.Request, riderIndex int) (*tokenResponse, error) {
	form := url.Values{
		"grant_type": {"password"},
		"client_id":  {g.ClientID},
		"username":   {fmt.Sprintf("%s%02d", riderUsernamePrefix, riderIndex+1)},
		"password":   {g.Password},
	}
	// Detached from the caller: the fetch is shared by every request of this
	// rider, so one cancelled request must not fail it for the others.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(orig.Context()), fetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, g.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, fmt.Errorf("build request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	g.clientOnce.Do(func() {
		g.client = g.HTTP
		if g.client == nil {
			g.client = httpx.Client()
		}
	})
	resp, err := g.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("send request: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBodyBytes))
	if err != nil {
		return nil, fmt.Errorf("read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("token endpoint status %d", resp.StatusCode)
	}
	var tok tokenResponse
	if err := json.Unmarshal(body, &tok); err != nil {
		return nil, fmt.Errorf("decode response: %w", err)
	}
	if tok.AccessToken == "" {
		return nil, errors.New("token endpoint returned no access_token")
	}
	// A lifetime within the skew would make every Apply refetch.
	if time.Duration(tok.ExpiresIn)*time.Second <= refreshSkew {
		return nil, fmt.Errorf("token endpoint returned unusable expires_in %d", tok.ExpiresIn)
	}
	return &tok, nil
}
