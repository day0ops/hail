package api

import "github.com/day0ops/hail/pkg/events"

// PriceRequest is the body of pricing's POST /quote.
type PriceRequest struct {
	Pickup  events.Place `json:"pickup"`
	Dropoff events.Place `json:"dropoff"`
}

// PriceResponse is pricing's POST /quote response. Version names the
// pricing formula that served it.
type PriceResponse struct {
	FareCents int64  `json:"fareCents"`
	Currency  string `json:"currency"`
	Version   string `json:"version"`
}
