package capture

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/day0ops/hail/pkg/api"
)

// HTTPCharger calls the payment provider's POST /charges.
type HTTPCharger struct {
	BaseURL string
	HTTP    *http.Client
}

// Charge implements Charger, using tripID as the Idempotency-Key. 200 is
// success, 400 is a permanent ErrRejected, and any other status or transport
// error is returned as a retryable error.
func (h *HTTPCharger) Charge(ctx context.Context, tripID string, amountCents int64, currency string) (string, error) {
	body, err := json.Marshal(api.ChargeRequest{AmountCents: amountCents, Currency: currency})
	if err != nil {
		return "", fmt.Errorf("capture: marshal charge request: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.BaseURL+"/charges", bytes.NewReader(body))
	if err != nil {
		return "", fmt.Errorf("capture: build charge request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", tripID)

	resp, err := h.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("capture: call provider: %w", err)
	}
	defer resp.Body.Close()

	switch resp.StatusCode {
	case http.StatusOK:
	case http.StatusBadRequest:
		return "", fmt.Errorf("capture: provider returned 400: %w", ErrRejected)
	default:
		return "", fmt.Errorf("capture: provider returned %d", resp.StatusCode)
	}

	var out api.ChargeResponse
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return "", fmt.Errorf("capture: decode charge response: %w", err)
	}
	if out.ProviderRef == "" {
		return "", fmt.Errorf("capture: provider returned empty providerRef")
	}
	return out.ProviderRef, nil
}
