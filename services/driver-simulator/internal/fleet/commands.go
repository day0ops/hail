package fleet

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
)

// Lifecycle commands a driver sends to trip-service.
const (
	cmdArrive   = "arrive"
	cmdStart    = "start"
	cmdComplete = "complete"
)

// HTTPCommands sends driver lifecycle commands to trip-service.
type HTTPCommands struct {
	BaseURL string
	HTTP    *http.Client
}

// Send posts cmd for tripID and returns the HTTP status. A non-nil body is
// sent as JSON. A response of any status is not an error; only transport
// failures are.
func (c *HTTPCommands) Send(ctx context.Context, tripID, cmd string, body any) (int, error) {
	endpoint := fmt.Sprintf("%s/rides/%s/%s", c.BaseURL, url.PathEscape(tripID), cmd)
	var rdr io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return 0, fmt.Errorf("fleet: marshal %s body: %w", cmd, err)
		}
		rdr = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, rdr)
	if err != nil {
		return 0, fmt.Errorf("fleet: build %s request: %w", cmd, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return 0, fmt.Errorf("fleet: send %s for trip %s: %w", cmd, tripID, err)
	}
	defer resp.Body.Close()
	return resp.StatusCode, nil
}
