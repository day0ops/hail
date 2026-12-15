package api

import "time"

// Probe outcomes carried in ProbeResult.Outcome.
const (
	ProbeAllowed = "allowed"
	ProbeDenied  = "denied"
	ProbeError   = "error"
)

// ProbeResult is one rogue probe's result: the rogue service's probe
// response and the ops.probe payload ops-api publishes and relays to the
// console. Outcome is ProbeAllowed, ProbeDenied or ProbeError; Detail says
// why, such as "403 RBAC: access denied".
type ProbeResult struct {
	Probe   string    `json:"probe"`
	Outcome string    `json:"outcome"`
	Detail  string    `json:"detail"`
	At      time.Time `json:"at"`
}
