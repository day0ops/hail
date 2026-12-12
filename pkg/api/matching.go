package api

import "github.com/day0ops/hail/pkg/events"

// MatchRequest is the body of matching's POST /match. Exclude lists drivers
// already found unusable for this trip.
type MatchRequest struct {
	TripID  string       `json:"tripId"`
	Pickup  events.Place `json:"pickup"`
	Exclude []string     `json:"exclude"`
}

// MatchResponse is matching's POST /match response. DriverID is "" when no
// driver was found.
type MatchResponse struct {
	DriverID   string `json:"driverId"`
	EtaSeconds int    `json:"etaSeconds"`
}
