// Package api is ops-api's HTTP surface. The gateway serves it under
// /api/ops with the prefix stripped and admits only the ops role.
package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"strings"
	"time"

	"github.com/day0ops/hail/pkg/httpx"
	"github.com/day0ops/hail/services/ops-api/internal/engine"
	"github.com/day0ops/hail/services/ops-api/internal/evidence"
	"github.com/day0ops/hail/services/ops-api/internal/preflight"
	"github.com/day0ops/hail/services/ops-api/internal/reset"
)

// Engine is the scenario engine the API drives.
type Engine interface {
	List(ctx context.Context) ([]engine.ScenarioView, error)
	Next(ctx context.Context, name string) (engine.ScenarioView, error)
	Revert(ctx context.Context, name string) (engine.ScenarioView, error)
	Rerun(ctx context.Context, name string) (engine.ScenarioView, error)
}

// Evidence is the scenario evidence the API reports.
type Evidence interface {
	Snapshot(now time.Time) evidence.View
}

// Resetter runs reset and end session.
type Resetter interface {
	Reset(ctx context.Context) (reset.Result, error)
	EndSession(ctx context.Context) (reset.EndSessionResult, error)
}

// Preflight runs the preflight checks.
type Preflight interface {
	Run(ctx context.Context) preflight.Report
}

// API serves the scenario, evidence, feed, reset and preflight endpoints.
type API struct {
	Engine   Engine
	Evidence Evidence
	// Feed streams live events as Server-Sent Events.
	Feed      http.Handler
	Resetter  Resetter
	Preflight Preflight
}

// conflictBody is the 409 scenario_conflict body: the shared error shape
// plus the active scenarios that block the step.
type conflictBody struct {
	httpx.ErrorBody
	BlockedBy []string `json:"blockedBy"`
}

// resetFailure is the 500 reset_failed body a failed reset or end session
// answers: the shared error shape plus the step that failed, the reset
// steps that ran (including any recovery after the failure) and, for end
// session, the guests already deleted.
type resetFailure struct {
	httpx.ErrorBody
	FailedStep    string       `json:"failedStep"`
	Steps         []reset.Step `json:"steps"`
	GuestsDeleted *int         `json:"guestsDeleted,omitempty"`
}

// EchoResponse is the GET /echo body.
type EchoResponse struct {
	Headers map[string]string `json:"headers"`
}

// Handler returns the API's routes.
func (a *API) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/scenarios", httpx.AllowMethod(http.MethodGet, a.list))
	mux.HandleFunc("/scenarios/{name}/next", httpx.AllowMethod(http.MethodPost, a.step(a.Engine.Next)))
	mux.HandleFunc("/scenarios/{name}/revert", httpx.AllowMethod(http.MethodPost, a.step(a.Engine.Revert)))
	mux.HandleFunc("/scenarios/{name}/rerun", httpx.AllowMethod(http.MethodPost, a.step(a.Engine.Rerun)))
	mux.HandleFunc("/evidence", httpx.AllowMethod(http.MethodGet, a.evidence))
	mux.HandleFunc("/feed", httpx.AllowMethod(http.MethodGet, a.Feed.ServeHTTP))
	mux.HandleFunc("/reset", httpx.AllowMethod(http.MethodPost, a.reset))
	mux.HandleFunc("/end-session", httpx.AllowMethod(http.MethodPost, a.endSession))
	mux.HandleFunc("/preflight", httpx.AllowMethod(http.MethodGet, a.preflight))
	mux.HandleFunc("/echo", httpx.AllowMethod(http.MethodGet, echo))
	return mux
}

func (a *API) reset(w http.ResponseWriter, r *http.Request) {
	res, err := a.Resetter.Reset(r.Context())
	if err != nil {
		log.Printf("ops-api: reset: %v", err)
		writeResetFailure(w, err, res.Steps, nil)
		return
	}
	log.Printf("ops-api: reset in %d ms", res.DurationMs)
	httpx.WriteJSON(w, http.StatusOK, res)
}

func (a *API) endSession(w http.ResponseWriter, r *http.Request) {
	res, err := a.Resetter.EndSession(r.Context())
	if err != nil {
		log.Printf("ops-api: end session: %v", err)
		writeResetFailure(w, err, res.Reset.Steps, &res.GuestsDeleted)
		return
	}
	log.Printf("ops-api: end session deleted %d guests, reset in %d ms", res.GuestsDeleted, res.Reset.DurationMs)
	httpx.WriteJSON(w, http.StatusOK, res)
}

// writeResetFailure answers a failed reset or end session with the step that
// failed and the steps that ran, so the console can show why it failed
// rather than just that it did. guestsDeleted is nil for /reset, where
// nothing is ever deleted.
func writeResetFailure(w http.ResponseWriter, err error, steps []reset.Step, guestsDeleted *int) {
	var failedStep string
	var stepErr *reset.StepError
	if errors.As(err, &stepErr) {
		failedStep = stepErr.Step
	}
	// A failure before the first step has none; clients iterate steps, so
	// it must not encode as null.
	if steps == nil {
		steps = []reset.Step{}
	}
	httpx.WriteJSON(w, http.StatusInternalServerError, resetFailure{
		ErrorBody:     httpx.ErrorBody{Error: httpx.Error{Code: "reset_failed", Message: err.Error()}},
		FailedStep:    failedStep,
		Steps:         steps,
		GuestsDeleted: guestsDeleted,
	})
}

func (a *API) preflight(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, a.Preflight.Run(r.Context()))
}

func (a *API) list(w http.ResponseWriter, r *http.Request) {
	views, err := a.Engine.List(r.Context())
	if err != nil {
		log.Printf("ops-api: list scenarios: %v", err)
		httpx.WriteError(w, http.StatusInternalServerError, "internal", "failed to read scenario state")
		return
	}
	httpx.WriteJSON(w, http.StatusOK, views)
}

func (a *API) evidence(w http.ResponseWriter, _ *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, a.Evidence.Snapshot(time.Now()))
}

func (a *API) step(fn func(context.Context, string) (engine.ScenarioView, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		v, err := fn(r.Context(), r.PathValue("name"))
		if err != nil {
			writeEngineError(w, r, err)
			return
		}
		httpx.WriteJSON(w, http.StatusOK, v)
	}
}

func writeEngineError(w http.ResponseWriter, r *http.Request, err error) {
	var conflict *engine.ConflictError
	switch {
	case errors.Is(err, engine.ErrUnknownScenario):
		httpx.WriteError(w, http.StatusNotFound, "unknown_scenario", "no scenario named "+r.PathValue("name"))
	case errors.As(err, &conflict):
		httpx.WriteJSON(w, http.StatusConflict, conflictBody{
			ErrorBody: httpx.ErrorBody{Error: httpx.Error{Code: "scenario_conflict", Message: err.Error()}},
			BlockedBy: conflict.BlockedBy,
		})
	case errors.Is(err, engine.ErrLastStep):
		httpx.WriteError(w, http.StatusConflict, "last_step", "scenario is already at its last step")
	case errors.Is(err, engine.ErrNotActive):
		httpx.WriteError(w, http.StatusConflict, "not_active", "current step has no action to rerun")
	case errors.Is(err, engine.ErrStepUnknown):
		httpx.WriteError(w, http.StatusConflict, "step_unknown", "revert the scenario")
	case errors.Is(err, engine.ErrBusy):
		httpx.WriteError(w, http.StatusConflict, "engine_busy", "another step or reset is running; try again when it finishes")
	default:
		log.Printf("ops-api: %s %s: %v", r.Method, r.URL.Path, err)
		httpx.WriteError(w, http.StatusInternalServerError, "internal", err.Error())
	}
}

// echo reports the request headers ops-api received, so a test can prove
// the gateway strips Authorization and sets the rider headers. A present
// Authorization value is never echoed.
func echo(w http.ResponseWriter, r *http.Request) {
	headers := make(map[string]string, len(r.Header))
	for name, values := range r.Header {
		headers[strings.ToLower(name)] = strings.Join(values, ", ")
	}
	if _, ok := headers["authorization"]; ok {
		headers["authorization"] = "present"
	}
	httpx.WriteJSON(w, http.StatusOK, EchoResponse{Headers: headers})
}
