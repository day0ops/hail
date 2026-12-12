// Package clients is dispatch's HTTP clients for matching's POST /match and
// trip-service's dispatch-facing commands, implementing saga.Matcher and
// saga.Trips.
package clients

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"

	"github.com/day0ops/hail/pkg/api"
	"github.com/day0ops/hail/pkg/events"
	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/dispatch/internal/saga"
)

// errorCode decodes resp's httpx.ErrorBody for its error code, if any. It
// never fails the caller: an undecodable body just reports "".
func errorCode(resp *http.Response) string {
	var e httpx.ErrorBody
	if json.NewDecoder(resp.Body).Decode(&e) != nil {
		return ""
	}
	return e.Error.Code
}

// Matching calls matching's POST /match.
type Matching struct {
	BaseURL string
	HTTP    *http.Client
}

// Match implements saga.Matcher. Any non-2xx status or transport error is
// returned as an error, so the saga redelivers with backoff: matching
// failing under chaos is exactly what dispatch's redelivery is meant to
// heal from.
func (m *Matching) Match(ctx context.Context, tripID string, pickup events.Place, exclude []string) (string, int, error) {
	if exclude == nil {
		exclude = []string{}
	}
	body, err := json.Marshal(api.MatchRequest{TripID: tripID, Pickup: pickup, Exclude: exclude})
	if err != nil {
		return "", 0, fmt.Errorf("clients: marshal match request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, m.BaseURL+"/match", bytes.NewReader(body))
	if err != nil {
		return "", 0, fmt.Errorf("clients: build match request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := m.HTTP.Do(req)
	if err != nil {
		return "", 0, fmt.Errorf("clients: call matching: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", 0, fmt.Errorf("clients: matching returned %d", resp.StatusCode)
	}

	var r api.MatchResponse
	if err := json.NewDecoder(resp.Body).Decode(&r); err != nil {
		return "", 0, fmt.Errorf("clients: decode match response: %w", err)
	}
	return r.DriverID, r.EtaSeconds, nil
}

// Trips calls trip-service's dispatch-facing commands: assign and no-driver.
type Trips struct {
	BaseURL string
	HTTP    *http.Client
}

// Assign implements saga.Trips. It maps trip-service's response: 200 means
// applied; 409 driver_busy/driver_unavailable means busy=true, so the saga
// re-matches excluding this driver; 409 invalid_transition means the trip
// already moved on (cancelled, or assigned by a different delivery),
// returned as saga.ErrTripSettled; anything else (404, 5xx, a transport
// error) is an error the saga retries with backoff.
func (t *Trips) Assign(ctx context.Context, tripID, driverID string, eta int) (bool, error) {
	body, err := json.Marshal(api.AssignRequest{DriverID: driverID, EtaSeconds: eta})
	if err != nil {
		return false, fmt.Errorf("clients: marshal assign request: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.BaseURL+"/rides/"+url.PathEscape(tripID)+"/assign", bytes.NewReader(body))
	if err != nil {
		return false, fmt.Errorf("clients: build assign request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.HTTP.Do(req)
	if err != nil {
		return false, fmt.Errorf("clients: call trip-service assign: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
		return false, nil
	case http.StatusConflict:
		switch errorCode(resp) {
		case "driver_busy", "driver_unavailable":
			return true, nil
		case "invalid_transition":
			return false, saga.ErrTripSettled
		default:
			return false, errors.New("clients: trip-service assign returned an unrecognized 409")
		}
	default:
		return false, fmt.Errorf("clients: trip-service assign returned %d", resp.StatusCode)
	}
}

// NoDriver implements saga.Trips. 200 (applied) and 409 (already terminal)
// both mean dispatch is done with this trip; anything else is an error the
// saga retries with backoff.
func (t *Trips) NoDriver(ctx context.Context, tripID string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.BaseURL+"/rides/"+url.PathEscape(tripID)+"/no-driver", bytes.NewReader([]byte("{}")))
	if err != nil {
		return fmt.Errorf("clients: build no-driver request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := t.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("clients: call trip-service no-driver: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK, http.StatusConflict:
		return nil
	default:
		return fmt.Errorf("clients: trip-service no-driver returned %d", resp.StatusCode)
	}
}
