// Package admin calls the admin ports of join and history-service, which
// no route exposes: ops-api reaches them inside the mesh, and the zero-trust
// lock-down admits ops-api to both on port 9090.
package admin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/httpx"
)

// Join is join's admin API.
type Join struct {
	// BaseURL is the admin base, e.g. http://join.rideshare:9090.
	BaseURL string
	// HTTP defaults to httpx.Client().
	HTTP *http.Client
}

// RotateCode calls POST /code/rotate. The new code is not returned, so it
// never reaches ops-api's logs or responses.
func (j *Join) RotateCode(ctx context.Context) error {
	return call(ctx, j.HTTP, http.MethodPost, j.BaseURL+"/code/rotate", nil)
}

// DeleteGuests calls DELETE /guests, which deletes every guest and its
// history, and returns how many guests it deleted.
func (j *Join) DeleteGuests(ctx context.Context) (int, error) {
	var out api.GuestsDeleted
	if err := call(ctx, j.HTTP, http.MethodDelete, j.BaseURL+"/guests", &out); err != nil {
		return 0, err
	}
	return out.Deleted, nil
}

// History is history-service's admin API.
type History struct {
	// BaseURL is the admin base, e.g. http://history-service.rideshare:9090.
	BaseURL string
	// HTTP defaults to httpx.Client().
	HTTP *http.Client
}

// DeleteGuestRides calls DELETE /guest-rides.
func (h *History) DeleteGuestRides(ctx context.Context) error {
	return call(ctx, h.HTTP, http.MethodDelete, h.BaseURL+"/guest-rides", nil)
}

// DB calls GET /db, which answers 200 only when the database does.
func (h *History) DB(ctx context.Context) error {
	return call(ctx, h.HTTP, http.MethodGet, h.BaseURL+"/db", nil)
}

// call sends a bodiless request and wants a 200, decoding the body into out
// when out is not nil. Errors never include the response body.
func call(ctx context.Context, client *http.Client, method, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		return fmt.Errorf("admin: build request: %w", err)
	}
	if client == nil {
		client = httpx.Client()
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("admin: %s %s: %w", method, req.URL.Path, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		_, _ = io.Copy(io.Discard, resp.Body)
		return fmt.Errorf("admin: %s %s: status %d", method, req.URL.Path, resp.StatusCode)
	}
	if out == nil {
		_, _ = io.Copy(io.Discard, resp.Body)
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("admin: %s %s: decode: %w", method, req.URL.Path, err)
	}
	return nil
}
