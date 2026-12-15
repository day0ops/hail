// Package prom runs instant queries against the Prometheus HTTP API.
package prom

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Sample is one series of an instant vector result.
type Sample struct {
	Labels map[string]string
	// Value may be NaN or ±Inf, as Prometheus reports them.
	Value float64
}

// Client queries the Prometheus server at BaseURL.
type Client struct {
	BaseURL string
	HTTP    *http.Client
}

type response struct {
	Status string `json:"status"`
	Error  string `json:"error"`
	Data   struct {
		ResultType string `json:"resultType"`
		Result     []struct {
			Metric map[string]string `json:"metric"`
			Value  [2]any            `json:"value"`
		} `json:"result"`
	} `json:"data"`
}

// Query evaluates q now and returns its instant vector. An empty result is
// not an error.
func (c *Client) Query(ctx context.Context, q string) ([]Sample, error) {
	u := strings.TrimSuffix(c.BaseURL, "/") + "/api/v1/query?" + url.Values{"query": {q}}.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, fmt.Errorf("prom: %w", err)
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, fmt.Errorf("prom: query: %w", err)
	}
	defer resp.Body.Close()
	var body response
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("prom: decode %s response: %w", resp.Status, err)
	}
	if body.Status != "success" {
		return nil, fmt.Errorf("prom: query failed (%s): %s", resp.Status, body.Error)
	}
	if body.Data.ResultType != "vector" {
		return nil, fmt.Errorf("prom: result type %q, want vector", body.Data.ResultType)
	}
	out := make([]Sample, 0, len(body.Data.Result))
	for _, r := range body.Data.Result {
		s, ok := r.Value[1].(string)
		if !ok {
			return nil, fmt.Errorf("prom: sample value %v is not a string", r.Value[1])
		}
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("prom: sample value: %w", err)
		}
		out = append(out, Sample{Labels: r.Metric, Value: v})
	}
	return out, nil
}
