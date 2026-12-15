package api_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
	"time"

	"github.com/day0ops/hail/services/ops-api/internal/api"
	"github.com/day0ops/hail/services/ops-api/internal/engine"
	"github.com/day0ops/hail/services/ops-api/internal/evidence"
	"github.com/day0ops/hail/services/ops-api/internal/preflight"
	"github.com/day0ops/hail/services/ops-api/internal/reset"
)

// stubEngine returns err from every step call, or a view naming the
// scenario at step 1.
type stubEngine struct{ err error }

func (s stubEngine) List(context.Context) ([]engine.ScenarioView, error) {
	return []engine.ScenarioView{{Name: "replay", Steps: []engine.StepView{{Label: "Kill query service"}}}}, s.err
}

func (s stubEngine) result(name string) (engine.ScenarioView, error) {
	return engine.ScenarioView{Name: name, CurrentStep: 1}, s.err
}

func (s stubEngine) Next(_ context.Context, n string) (engine.ScenarioView, error) {
	return s.result(n)
}

func (s stubEngine) Revert(_ context.Context, n string) (engine.ScenarioView, error) {
	return s.result(n)
}

func (s stubEngine) Rerun(_ context.Context, n string) (engine.ScenarioView, error) {
	return s.result(n)
}

// stubEvidence reports two active trips.
type stubEvidence struct{}

func (stubEvidence) Snapshot(time.Time) evidence.View {
	return evidence.View{Counters: evidence.Counters{ActiveTrips: 2}}
}

// stubFeed answers 204, standing in for the SSE stream.
type stubFeed struct{}

func (stubFeed) ServeHTTP(w http.ResponseWriter, _ *http.Request) {
	w.WriteHeader(http.StatusNoContent)
}

// stubResetter reports a one-step reset, or err.
type stubResetter struct{ err error }

func (s stubResetter) Reset(context.Context) (reset.Result, error) {
	return reset.Result{DurationMs: 1200, Steps: []reset.Step{{Name: "revert-scenarios", DurationMs: 1200}}}, s.err
}

func (s stubResetter) EndSession(ctx context.Context) (reset.EndSessionResult, error) {
	res, err := s.Reset(ctx)
	return reset.EndSessionResult{GuestsDeleted: 4, Reset: res}, err
}

// stubPreflight reports one failing check.
type stubPreflight struct{}

func (stubPreflight) Run(context.Context) preflight.Report {
	return preflight.Report{Checks: []preflight.Check{{Name: "public-url", Detail: "must be https"}}}
}

func serve(t *testing.T, e api.Engine, method, path string, header http.Header) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	for k, v := range header {
		req.Header[k] = v
	}
	rec := httptest.NewRecorder()
	(&api.API{Engine: e, Evidence: stubEvidence{}, Feed: stubFeed{}, Resetter: stubResetter{}, Preflight: stubPreflight{}}).Handler().ServeHTTP(rec, req)
	return rec
}

type errorBody struct {
	Error struct {
		Code string `json:"code"`
	} `json:"error"`
	BlockedBy []string `json:"blockedBy"`
}

func decode[T any](t *testing.T, rec *httptest.ResponseRecorder) T {
	t.Helper()
	var v T
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("decode %q: %v", rec.Body.String(), err)
	}
	return v
}

func TestListScenarios(t *testing.T) {
	rec := serve(t, stubEngine{}, http.MethodGet, "/scenarios", nil)
	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d", rec.Code)
	}
	views := decode[[]engine.ScenarioView](t, rec)
	if len(views) != 1 || views[0].Name != "replay" {
		t.Fatalf("body: got %+v", views)
	}
}

func TestStepEndpoints(t *testing.T) {
	for _, verb := range []string{"next", "revert", "rerun"} {
		rec := serve(t, stubEngine{}, http.MethodPost, "/scenarios/replay/"+verb, nil)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", verb, rec.Code)
		}
		if v := decode[engine.ScenarioView](t, rec); v.Name != "replay" {
			t.Fatalf("%s: got %+v", verb, v)
		}
	}
	if rec := serve(t, stubEngine{}, http.MethodGet, "/scenarios/replay/next", nil); rec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET next: status %d, want 405", rec.Code)
	}
}

func TestStepErrors(t *testing.T) {
	cases := []struct {
		err    error
		status int
		code   string
	}{
		{engine.ErrUnknownScenario, http.StatusNotFound, "unknown_scenario"},
		{engine.ErrLastStep, http.StatusConflict, "last_step"},
		{engine.ErrNotActive, http.StatusConflict, "not_active"},
		{engine.ErrStepUnknown, http.StatusConflict, "step_unknown"},
		{engine.ErrBusy, http.StatusConflict, "engine_busy"},
		{errors.New("boom"), http.StatusInternalServerError, "internal"},
	}
	for _, c := range cases {
		rec := serve(t, stubEngine{err: c.err}, http.MethodPost, "/scenarios/x/next", nil)
		if body := decode[errorBody](t, rec); rec.Code != c.status || body.Error.Code != c.code {
			t.Fatalf("%v: got %d %q, want %d %q", c.err, rec.Code, body.Error.Code, c.status, c.code)
		}
	}
}

func TestConflictReturns409WithBlockedBy(t *testing.T) {
	err := &engine.ConflictError{BlockedBy: []string{"identity-routing"}}
	rec := serve(t, stubEngine{err: err}, http.MethodPost, "/scenarios/pricing-canary/next", nil)
	body := decode[errorBody](t, rec)
	if rec.Code != http.StatusConflict || body.Error.Code != "scenario_conflict" {
		t.Fatalf("got %d %q", rec.Code, body.Error.Code)
	}
	if !slices.Equal(body.BlockedBy, []string{"identity-routing"}) {
		t.Fatalf("blockedBy: got %v", body.BlockedBy)
	}
}

func TestEchoRedactsAuthorization(t *testing.T) {
	h := http.Header{"Authorization": {"Bearer secret-token"}, "X-Rider-Id": {"rider-1"}}
	rec := serve(t, stubEngine{}, http.MethodGet, "/echo", h)
	got := decode[api.EchoResponse](t, rec).Headers
	if got["authorization"] != "present" || got["x-rider-id"] != "rider-1" {
		t.Fatalf("headers: got %v", got)
	}
}

func TestEvidenceAndFeedRoutes(t *testing.T) {
	rec := serve(t, stubEngine{}, http.MethodGet, "/evidence", nil)
	if v := decode[evidence.View](t, rec); rec.Code != http.StatusOK || v.Counters.ActiveTrips != 2 {
		t.Fatalf("evidence: got %d %+v", rec.Code, v)
	}
	if rec := serve(t, stubEngine{}, http.MethodGet, "/feed", nil); rec.Code != http.StatusNoContent {
		t.Fatalf("feed: status %d, want the feed handler's 204", rec.Code)
	}
	for _, path := range []string{"/evidence", "/feed"} {
		if rec := serve(t, stubEngine{}, http.MethodPost, path, nil); rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("POST %s: status %d, want 405", path, rec.Code)
		}
	}
}

func TestResetEndSessionAndPreflight(t *testing.T) {
	rec := serve(t, stubEngine{}, http.MethodPost, "/reset", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"durationMs":1200,"steps":[{"name":"revert-scenarios","durationMs":1200}]}` {
		t.Fatalf("reset: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, stubEngine{}, http.MethodPost, "/end-session", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"guestsDeleted":4,"reset":{"durationMs":1200,"steps":[{"name":"revert-scenarios","durationMs":1200}]}}` {
		t.Fatalf("end-session: %d %s", rec.Code, rec.Body)
	}
	rec = serve(t, stubEngine{}, http.MethodGet, "/preflight", nil)
	if rec.Code != http.StatusOK || rec.Body.String() != `{"ok":false,"checks":[{"name":"public-url","ok":false,"detail":"must be https"}]}` {
		t.Fatalf("preflight: %d %s", rec.Code, rec.Body)
	}
	for _, c := range []struct{ method, path string }{
		{http.MethodGet, "/reset"}, {http.MethodGet, "/end-session"}, {http.MethodPost, "/preflight"},
	} {
		if rec := serve(t, stubEngine{}, c.method, c.path, nil); rec.Code != http.StatusMethodNotAllowed {
			t.Errorf("%s %s: status %d, want 405", c.method, c.path, rec.Code)
		}
	}
}

func TestResetFailureIs500(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/reset", nil)
	rec := httptest.NewRecorder()
	a := &api.API{Engine: stubEngine{}, Evidence: stubEvidence{}, Feed: stubFeed{}, Resetter: stubResetter{err: errors.New("reset: purge-streams: purge OPS: timeout")}}
	a.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusInternalServerError || decode[errorBody](t, rec).Error.Code != "internal" {
		t.Fatalf("status %d %s", rec.Code, rec.Body)
	}
}
