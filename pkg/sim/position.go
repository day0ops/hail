// Package sim holds the driver position value written by driver-simulator
// and read by matching and the rider-facing GPS stream, the JSON value
// stored in the driver_positions KV bucket.
package sim

import (
	"time"

	"github.com/day0ops/hail/pkg/events"
)

// Driver status values stored in DriverPosition.Status.
const (
	StatusIdle    = "idle"
	StatusEnroute = "enroute"
	StatusOntrip  = "ontrip"
)

// DriverPosition is the value stored at driver_positions/<driverId>: a
// driver's last known location, heading and speed, plus which trip (if any)
// it's currently assigned to.
type DriverPosition struct {
	Lat       float64              `json:"lat"`
	Lng       float64              `json:"lng"`
	Heading   float64              `json:"heading"`
	Speed     float64              `json:"speed"`
	Status    string               `json:"status"` // idle|enroute|ontrip
	TripID    string               `json:"tripId"`
	Profile   events.DriverProfile `json:"profile"`
	UpdatedAt time.Time            `json:"updatedAt"`
}
