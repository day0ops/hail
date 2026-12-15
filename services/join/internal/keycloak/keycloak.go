// Package keycloak is join's client for the hail realm: the Admin API, used
// with the hail-admin service account, and the token endpoint, used with
// the confidential hail-join client to sign guests in and refresh them.
//
// Nothing here ever includes a password, secret, token or response body in
// an error, so callers can log errors freely.
package keycloak

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
)

const (
	realm         = "hail"
	joinClientID  = "hail-join"
	adminClientID = "hail-admin"
	guestQuery    = "guest:true"

	// tokenSkew is how long before expiry the admin token is replaced.
	tokenSkew = 30 * time.Second
	pageSize  = 100
	maxBody   = 1 << 20
)

// ErrInvalidGrant is returned when the token endpoint rejects a grant with
// invalid_grant: wrong credentials, or a refresh token whose session or
// user no longer exists.
var ErrInvalidGrant = errors.New("keycloak: invalid grant")

// ErrUserNotFound is returned by IsGuest when no user has the id.
var ErrUserNotFound = errors.New("keycloak: user not found")

// Credential is a user credential in a NewUser.
type Credential struct {
	Type      string `json:"type"`
	Value     string `json:"value"`
	Temporary bool   `json:"temporary"`
}

// NewUser is the Admin API representation of a user to create.
type NewUser struct {
	Username        string              `json:"username"`
	Enabled         bool                `json:"enabled"`
	FirstName       string              `json:"firstName"`
	LastName        string              `json:"lastName"`
	Email           string              `json:"email"`
	EmailVerified   bool                `json:"emailVerified"`
	RequiredActions []string            `json:"requiredActions"`
	Attributes      map[string][]string `json:"attributes"`
	Credentials     []Credential        `json:"credentials"`
}

// User is an existing user as listed by the Admin API. CreatedAt is zero
// when Keycloak reports no creation time.
type User struct {
	ID        string
	CreatedAt time.Time
}

// Tokens is a token endpoint response plus the claims join reports about
// the guest, read from the access token. Lifetimes are in seconds.
type Tokens struct {
	AccessToken      string
	RefreshToken     string
	ExpiresIn        int
	RefreshExpiresIn int
	Subject          string
	Name             string
	Tier             string
}

// Client calls Keycloak for the hail realm. It caches the hail-admin token
// until shortly before it expires. It is safe for concurrent use.
type Client struct {
	// BaseURL is Keycloak's in-cluster base URL including its relative
	// path, e.g. http://keycloak.rideshare-infra:8080/auth.
	BaseURL string
	// TokenURL is the realm's token endpoint as reached through the
	// ingress, so issued tokens carry the public issuer.
	TokenURL string
	// JoinSecret is the hail-join client secret.
	JoinSecret string
	// AdminSecret is the hail-admin client secret.
	AdminSecret string
	// HTTP defaults to httpx.Client().
	HTTP *http.Client
	// Now defaults to time.Now.
	Now func() time.Time

	clientOnce sync.Once
	client     *http.Client

	mu          sync.Mutex
	adminToken  string
	adminExpiry time.Time
}

type tokenResponse struct {
	AccessToken      string `json:"access_token"`
	RefreshToken     string `json:"refresh_token"`
	ExpiresIn        int    `json:"expires_in"`
	RefreshExpiresIn int    `json:"refresh_expires_in"`
	Error            string `json:"error"`
}

// PasswordGrant signs username in through hail-join's direct grant.
func (c *Client) PasswordGrant(ctx context.Context, username, password string) (Tokens, error) {
	return c.userTokens(ctx, url.Values{
		"grant_type": {"password"},
		"username":   {username},
		"password":   {password},
	})
}

// Refresh exchanges a hail-join refresh token for new tokens. It returns
// ErrInvalidGrant when the session or the user is gone.
func (c *Client) Refresh(ctx context.Context, refreshToken string) (Tokens, error) {
	return c.userTokens(ctx, url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {refreshToken},
	})
}

func (c *Client) userTokens(ctx context.Context, form url.Values) (Tokens, error) {
	form.Set("client_id", joinClientID)
	form.Set("client_secret", c.JoinSecret)
	tok, err := c.token(ctx, form)
	if err != nil {
		return Tokens{}, err
	}
	claims, err := accessClaims(tok.AccessToken)
	if err != nil {
		return Tokens{}, err
	}
	return Tokens{
		AccessToken:      tok.AccessToken,
		RefreshToken:     tok.RefreshToken,
		ExpiresIn:        tok.ExpiresIn,
		RefreshExpiresIn: tok.RefreshExpiresIn,
		Subject:          claims.Sub,
		Name:             claims.Name,
		Tier:             claims.Tier,
	}, nil
}

type claims struct {
	Sub  string `json:"sub"`
	Name string `json:"name"`
	Tier string `json:"tier"`
}

// accessClaims reads the payload of an access token just received from
// Keycloak over our own connection, so its signature needs no check here.
func accessClaims(token string) (claims, error) {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return claims{}, errors.New("keycloak: access token is not a JWT")
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return claims{}, errors.New("keycloak: access token payload is not base64url")
	}
	var cl claims
	if err := json.Unmarshal(raw, &cl); err != nil || cl.Sub == "" {
		return claims{}, errors.New("keycloak: access token payload lacks sub")
	}
	return cl, nil
}

func (c *Client) token(ctx context.Context, form url.Values) (tokenResponse, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return tokenResponse{}, fmt.Errorf("keycloak: build token request: %w", err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, body, err := c.do(req)
	if err != nil {
		return tokenResponse{}, err
	}
	status := resp.StatusCode
	var tok tokenResponse
	if err := json.Unmarshal(body, &tok); err != nil && status == http.StatusOK {
		return tokenResponse{}, errors.New("keycloak: decode token response")
	}
	if status == http.StatusBadRequest && tok.Error == "invalid_grant" {
		return tokenResponse{}, ErrInvalidGrant
	}
	if status != http.StatusOK {
		return tokenResponse{}, fmt.Errorf("keycloak: token endpoint status %d (%s)", status, oauthErrorCode(tok.Error))
	}
	if tok.AccessToken == "" {
		return tokenResponse{}, errors.New("keycloak: token response has no access_token")
	}
	return tok, nil
}

// oauthErrorCode keeps an OAuth error code only if it is a plain token,
// never free text that could echo a request value.
func oauthErrorCode(code string) string {
	if code == "" || len(code) > 64 || strings.ContainsFunc(code, func(r rune) bool {
		return r != '_' && (r < 'a' || r > 'z')
	}) {
		return "no error code"
	}
	return code
}

// CreateUser creates u in the realm and returns its id.
func (c *Client) CreateUser(ctx context.Context, u NewUser) (string, error) {
	body, err := json.Marshal(u)
	if err != nil {
		return "", fmt.Errorf("keycloak: encode user: %w", err)
	}
	resp, _, err := c.admin(ctx, http.MethodPost, "users", nil, body)
	if err != nil {
		return "", err
	}
	if resp.StatusCode != http.StatusCreated {
		return "", fmt.Errorf("keycloak: create user status %d", resp.StatusCode)
	}
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || path.Base(loc.Path) == "." || path.Base(loc.Path) == "/" {
		return "", errors.New("keycloak: create user returned no Location")
	}
	return path.Base(loc.Path), nil
}

// CountGuests returns the number of users whose guest attribute is "true".
func (c *Client) CountGuests(ctx context.Context) (int, error) {
	resp, body, err := c.admin(ctx, http.MethodGet, "users/count", url.Values{"q": {guestQuery}}, nil)
	if err != nil {
		return 0, err
	}
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("keycloak: count users status %d", resp.StatusCode)
	}
	n, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil {
		return 0, errors.New("keycloak: count users returned a non-integer")
	}
	return n, nil
}

// ListGuests returns every user whose guest attribute is "true".
func (c *Client) ListGuests(ctx context.Context) ([]User, error) {
	var out []User
	for first := 0; ; first += pageSize {
		q := url.Values{
			"q":                   {guestQuery},
			"briefRepresentation": {"true"},
			"first":               {strconv.Itoa(first)},
			"max":                 {strconv.Itoa(pageSize)},
		}
		resp, body, err := c.admin(ctx, http.MethodGet, "users", q, nil)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("keycloak: list users status %d", resp.StatusCode)
		}
		var page []struct {
			ID               string `json:"id"`
			CreatedTimestamp int64  `json:"createdTimestamp"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			return nil, fmt.Errorf("keycloak: decode users: %w", err)
		}
		for _, u := range page {
			user := User{ID: u.ID}
			if u.CreatedTimestamp > 0 {
				user.CreatedAt = time.UnixMilli(u.CreatedTimestamp).UTC()
			}
			out = append(out, user)
		}
		if len(page) < pageSize {
			return out, nil
		}
	}
}

// IsGuest reports whether the user with id has the guest attribute
// "true". It returns ErrUserNotFound when there is no such user.
func (c *Client) IsGuest(ctx context.Context, id string) (bool, error) {
	resp, body, err := c.admin(ctx, http.MethodGet, "users/"+url.PathEscape(id), nil, nil)
	if err != nil {
		return false, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusNotFound:
		return false, ErrUserNotFound
	default:
		return false, fmt.Errorf("keycloak: get user status %d", resp.StatusCode)
	}
	var u struct {
		Attributes map[string][]string `json:"attributes"`
	}
	if err := json.Unmarshal(body, &u); err != nil {
		return false, fmt.Errorf("keycloak: decode user: %w", err)
	}
	return slices.Contains(u.Attributes["guest"], "true"), nil
}

// DeleteUser deletes the user with id. A user that is already gone counts
// as deleted.
func (c *Client) DeleteUser(ctx context.Context, id string) error {
	resp, _, err := c.admin(ctx, http.MethodDelete, "users/"+url.PathEscape(id), nil, nil)
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusNoContent && resp.StatusCode != http.StatusNotFound {
		return fmt.Errorf("keycloak: delete user status %d", resp.StatusCode)
	}
	return nil
}

// admin calls the realm's Admin API at rel. A 401 drops the cached admin
// token and retries once with a new one.
func (c *Client) admin(ctx context.Context, method, rel string, query url.Values, body []byte) (*http.Response, []byte, error) {
	for attempt := 0; ; attempt++ {
		tok, err := c.adminTokenValue(ctx)
		if err != nil {
			return nil, nil, err
		}
		u := c.BaseURL + "/admin/realms/" + realm + "/" + rel
		if query != nil {
			u += "?" + query.Encode()
		}
		req, err := http.NewRequestWithContext(ctx, method, u, bytes.NewReader(body))
		if err != nil {
			return nil, nil, fmt.Errorf("keycloak: build admin request: %w", err)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		resp, respBody, err := c.do(req)
		if err != nil {
			return nil, nil, err
		}
		if resp.StatusCode == http.StatusUnauthorized && attempt == 0 {
			c.dropAdminToken(tok)
			continue
		}
		return resp, respBody, nil
	}
}

func (c *Client) adminTokenValue(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.adminToken != "" && c.now().Before(c.adminExpiry.Add(-tokenSkew)) {
		return c.adminToken, nil
	}
	tok, err := c.token(ctx, url.Values{
		"grant_type":    {"client_credentials"},
		"client_id":     {adminClientID},
		"client_secret": {c.AdminSecret},
	})
	if err != nil {
		return "", fmt.Errorf("keycloak: admin token: %w", err)
	}
	c.adminToken = tok.AccessToken
	c.adminExpiry = c.now().Add(time.Duration(tok.ExpiresIn) * time.Second)
	return c.adminToken, nil
}

// dropAdminToken forgets rejected, unless a newer token already replaced it.
func (c *Client) dropAdminToken(rejected string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.adminToken == rejected {
		c.adminToken = ""
	}
}

func (c *Client) do(req *http.Request) (*http.Response, []byte, error) {
	c.clientOnce.Do(func() {
		c.client = c.HTTP
		if c.client == nil {
			c.client = httpx.Client()
		}
	})
	resp, err := c.client.Do(req)
	if err != nil {
		// *url.Error names the URL only, never the form body or headers.
		return nil, nil, fmt.Errorf("keycloak: %w", err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
	if err != nil {
		return nil, nil, fmt.Errorf("keycloak: read response: %w", err)
	}
	return resp, body, nil
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}
