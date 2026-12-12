package api

// TripState is a trip's lifecycle state, as carried in every trip view.
type TripState string

// Trip lifecycle states.
const (
	TripRequested      TripState = "Requested"
	TripDriverAssigned TripState = "DriverAssigned"
	TripDriverArrived  TripState = "DriverArrived"
	TripInProgress     TripState = "InProgress"
	TripCompleted      TripState = "Completed"
	TripCancelled      TripState = "Cancelled"
	TripNoDriverFound  TripState = "NoDriverFound"
)

// Terminal reports whether s is an end state: no further event can follow
// it in a trip's stream.
func (s TripState) Terminal() bool {
	switch s {
	case TripCompleted, TripCancelled, TripNoDriverFound:
		return true
	default:
		return false
	}
}
