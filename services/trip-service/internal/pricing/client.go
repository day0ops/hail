// Package pricing is trip-service's client for the pricing service's
// POST /quote: the hop the canary and identity-routing mesh scenarios split
// traffic between.
package pricing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
)

// ErrOutsideServiceArea is returned by Quote when pricing rejects the
// pickup/dropoff pair as outside the service area (400 outside_service_area).
var ErrOutsideServiceArea = errors.New("pricing: pickup/dropoff outside service area")

// ErrUnavailable is returned by Quote for any other pricing failure: a
// non-2xx status, a transport error, or a timeout.
var ErrUnavailable = errors.New("pricing: service unavailable")

// Client calls pricing's POST /quote.
type Client struct {
	BaseURL    string
	HTTPClient *http.Client
}

// Quote calls pricing's POST /quote for pickup/dropoff, forwarding rider's
// identity headers (the mesh routes on its tier), and returns the fare,
// currency and the pricing version that served it.
func (c *Client) Quote(ctx context.Context, rider httpx.Rider, pickup, dropoff events.Place) (fareCents int64, currency, version string, err error) {
	body, err := json.Marshal(api.PriceRequest{Pickup: pickup, Dropoff: dropoff})
	if err != nil {
		return 0, "", "", fmt.Errorf("%w: marshal request: %w", ErrUnavailable, err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/quote", bytes.NewReader(body))
	if err != nil {
		return 0, "", "", fmt.Errorf("%w: build request: %w", ErrUnavailable, err)
	}
	req.Header.Set("Content-Type", "application/json")
	httpx.WithRider(req, rider)

	resp, err := c.HTTPClient.Do(req)
	if err != nil {
		return 0, "", "", fmt.Errorf("%w: %w", ErrUnavailable, err)
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusBadRequest {
		var e httpx.ErrorBody
		if json.NewDecoder(resp.Body).Decode(&e) == nil && e.Error.Code == "outside_service_area" {
			return 0, "", "", ErrOutsideServiceArea
		}
		return 0, "", "", fmt.Errorf("%w: pricing returned 400", ErrUnavailable)
	}
	if resp.StatusCode != http.StatusOK {
		return 0, "", "", fmt.Errorf("%w: pricing returned %d", ErrUnavailable, resp.StatusCode)
	}

	var q api.PriceResponse
	if err := json.NewDecoder(resp.Body).Decode(&q); err != nil {
		return 0, "", "", fmt.Errorf("%w: decode response: %w", ErrUnavailable, err)
	}
	if q.Version == "" || q.FareCents <= 0 {
		return 0, "", "", fmt.Errorf("%w: pricing returned an incomplete quote", ErrUnavailable)
	}
	return q.FareCents, q.Currency, q.Version, nil
}
