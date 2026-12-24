//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/day0ops/hail/pkg/api"
)

var opsURL = gatewayURL + "/api/ops"

const (
	// evidenceWindow is the span ops-api's rates and splits cover.
	evidenceWindow = 60 * time.Second
	evidenceEvery  = time.Second
	// scenarioLabel marks every object a scenario creates.
	scenarioLabel = "hail.demo/scenario"
	// scenarioKinds are the kinds ops-api's revert sweeps, the marker
	// ConfigMap included.
	scenarioKinds = "authorizationpolicies.security.istio.io,peerauthentications.security.istio.io," +
		"virtualservices.networking.istio.io,destinationrules.networking.istio.io," +
		"httproutes.gateway.networking.k8s.io,configmaps"
)

// opsClient outlasts ops-api's slowest calls (a step's 60 s budget, a
// reset's 75 s) but not the gateway's 90 s route timeout by much.
var opsClient = &http.Client{Timeout: 100 * time.Second}

// lockedDown reports whether the suite runs under the zero-trust lock-down,
// which hack/e2e-lockdown.sh signals with HAIL_LOCKDOWN=1.
func lockedDown() bool { return os.Getenv("HAIL_LOCKDOWN") == "1" }

// skipUnderLockdown skips a test that steps, reverts or resets scenarios:
// any of those would lift the lock-down the run is meant to cover.
func skipUnderLockdown(t *testing.T) {
	t.Helper()
	if lockedDown() {
		t.Skip("changes scenario state, which would lift the lock-down (HAIL_LOCKDOWN=1)")
	}
}

// opsRider signs in the ops fixture user, the only one with the ops role.
func opsRider(t *testing.T) rider {
	t.Helper()
	return login(t, "ops", fixturePassword(t))
}

// opsSend sends method path to ops-api through the gateway as ops and
// returns the status and body.
func opsSend(ops rider, method, path string, opts ...func(*http.Request)) (int, []byte, error) {
	req, err := http.NewRequest(method, opsURL+path, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Authorization", "Bearer "+ops.token)
	for _, o := range opts {
		o(req)
	}
	resp, err := opsClient.Do(req)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %s: %w", method, path, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	return resp.StatusCode, body, err
}

// opsBusyWait bounds how long opsJSON retries 409 engine_busy: past a
// running step's 60 s budget.
const opsBusyWait = 90 * time.Second

// opsJSON sends method path as ops, fails the test unless ops-api answers
// 200, and decodes the body into out when out is non-nil. It retries while
// ops-api answers 409 engine_busy, as it does while a step a failed call
// left running finishes.
func opsJSON(t *testing.T, ops rider, method, path string, out any) {
	t.Helper()
	deadline := time.Now().Add(opsBusyWait)
	status, body, err := opsSend(ops, method, path)
	for err == nil && status == http.StatusConflict && errorCode(body) == "engine_busy" && time.Now().Before(deadline) {
		time.Sleep(time.Second)
		status, body, err = opsSend(ops, method, path)
	}
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK {
		t.Fatalf("%s %s: status %d: %.300s", method, path, status, body)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			t.Fatalf("%s %s: decode %.300s: %v", method, path, body, err)
		}
	}
}

// stepView is one scenario step as GET /scenarios shows it.
type stepView struct {
	Label     string `json:"label"`
	Action    string `json:"action"`
	Manifests string `json:"manifests"`
}

// scenarioView is a scenario and its live state; CurrentStep is 1-based and
// 0 when reverted.
type scenarioView struct {
	Name        string     `json:"name"`
	CurrentStep int        `json:"currentStep"`
	Steps       []stepView `json:"steps"`
	BlockedBy   []string   `json:"blockedBy"`
}

// label is the label of the scenario's current step, empty at step 0.
func (s scenarioView) label() string {
	if s.CurrentStep < 1 || s.CurrentStep > len(s.Steps) {
		return ""
	}
	return s.Steps[s.CurrentStep-1].Label
}

// listScenarios returns every scenario's state, as ops.
func listScenarios(ops rider) ([]scenarioView, error) {
	status, body, err := opsSend(ops, http.MethodGet, "/scenarios")
	if err != nil {
		return nil, err
	}
	if status != http.StatusOK {
		return nil, fmt.Errorf("GET /scenarios: status %d: %.200s", status, body)
	}
	var all []scenarioView
	if err := json.Unmarshal(body, &all); err != nil {
		return nil, fmt.Errorf("decode scenarios: %w", err)
	}
	return all, nil
}

// scenarioState returns scenario name's live state.
func scenarioState(t *testing.T, ops rider, name string) scenarioView {
	t.Helper()
	all, err := listScenarios(ops)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range all {
		if s.Name == name {
			return s
		}
	}
	t.Fatalf("ops-api lists no scenario %s", name)
	return scenarioView{}
}

// stepNext advances scenario name one step and returns its new state.
func stepNext(t *testing.T, ops rider, name string) scenarioView {
	t.Helper()
	var v scenarioView
	opsJSON(t, ops, http.MethodPost, "/scenarios/"+name+"/next", &v)
	t.Logf("%s at step %d (%s)", name, v.CurrentStep, v.label())
	return v
}

// revertScenario reverts scenario name and checks it is back at step 0.
func revertScenario(t *testing.T, ops rider, name string) {
	t.Helper()
	var v scenarioView
	opsJSON(t, ops, http.MethodPost, "/scenarios/"+name+"/revert", &v)
	if v.CurrentStep != 0 {
		t.Fatalf("%s at step %d after revert, want 0", name, v.CurrentStep)
	}
}

// useScenario checks scenario name starts reverted and, when the test
// ends, reverts it and asserts it left no labeled object behind.
func useScenario(t *testing.T, ops rider, name string) {
	t.Helper()
	if s := scenarioState(t, ops, name); s.CurrentStep != 0 {
		t.Fatalf("%s is at step %d before the test; revert it or run `make reset`", name, s.CurrentStep)
	}
	t.Cleanup(func() {
		revertScenario(t, ops, name)
		assertNoScenarioObjects(t, name)
	})
}

// assertNoScenarioObjects fails the test if any object labeled for
// scenario name exists in any namespace.
func assertNoScenarioObjects(t *testing.T, name string) {
	t.Helper()
	if out := kubectlStdout(t, nil, "get", scenarioKinds, "-A", "-l", scenarioLabel+"="+name, "-o", "name"); out != "" {
		t.Errorf("scenario %s left labeled objects:\n%s", name, out)
	}
}

// kubectlStdout runs kubectl against the e2e cluster with stdin and returns
// its trimmed stdout, failing the test on error. Unlike kubectl it leaves
// out stderr, where kubectl reports "No resources found".
func kubectlStdout(t *testing.T, stdin []byte, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), kubectlTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "kubectl", append([]string{"--context", kubeContext()}, args...)...)
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("kubectl %s: %v: %s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// versionCounts counts quotes by pricing version.
type versionCounts struct {
	V1 int `json:"v1"`
	V2 int `json:"v2"`
}

// replayView is one query-service replica's finished replay.
type replayView struct {
	Replayed int       `json:"replayed"`
	Pod      string    `json:"pod"`
	At       time.Time `json:"at"`
}

// evidenceView is the part of GET /evidence the suite asserts on. Rates
// and splits cover the last 60 s; pointers are nil without data.
type evidenceView struct {
	Tiles struct {
		TripsPerMinute int `json:"tripsPerMinute"`
	} `json:"tiles"`
	Scenarios struct {
		Quotes       versionCounts `json:"quotes"`
		QuotesByTier struct {
			Standard versionCounts `json:"standard"`
			Beta     versionCounts `json:"beta"`
		} `json:"quotesByTier"`
		Mirror struct {
			EtaP50Seconds struct {
				V1 *float64 `json:"v1"`
				V2 *float64 `json:"v2"`
			} `json:"etaP50Seconds"`
			MirroredPerMinute *float64 `json:"mirroredPerMinute"`
		} `json:"mirror"`
		Matching struct {
			Searching        int      `json:"searching"`
			TimeToMatchP50Ms *int64   `json:"timeToMatchP50Ms"`
			MatchSuccessRate *float64 `json:"matchSuccessRate"`
			RetriesPerMinute *float64 `json:"retriesPerMinute"`
			EjectionsActive  *float64 `json:"ejectionsActive"`
		} `json:"matching"`
		Egress struct {
			CapturesPerMinute int              `json:"capturesPerMinute"`
			Exfil             *api.ProbeResult `json:"exfil"`
		} `json:"egress"`
		Probes map[string]api.ProbeResult `json:"probes"`
		Replay struct {
			Rebuilding *bool       `json:"rebuilding"`
			LastReplay *replayView `json:"lastReplay"`
		} `json:"replay"`
	} `json:"scenarios"`
	// raw is the response body, for failure messages.
	raw string
}

// fetchEvidence returns ops-api's evidence, as ops.
func fetchEvidence(ops rider) (evidenceView, error) {
	status, body, err := opsSend(ops, http.MethodGet, "/evidence")
	if err != nil {
		return evidenceView{}, err
	}
	if status != http.StatusOK {
		return evidenceView{}, fmt.Errorf("GET /evidence: status %d: %.200s", status, body)
	}
	var e evidenceView
	if err := json.Unmarshal(body, &e); err != nil {
		return evidenceView{}, fmt.Errorf("decode evidence: %w", err)
	}
	e.raw = string(body)
	return e, nil
}

// evidenceNow returns ops-api's evidence at this moment.
func evidenceNow(t *testing.T, ops rider) evidenceView {
	t.Helper()
	e, err := fetchEvidence(ops)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

// waitEvidence polls ops-api's evidence until ok accepts it and returns
// that evidence, failing the test with the last evidence seen once timeout
// passes.
func waitEvidence(t *testing.T, ops rider, what string, timeout time.Duration, ok func(evidenceView) bool) evidenceView {
	t.Helper()
	start := time.Now()
	deadline := start.Add(timeout)
	var (
		last    evidenceView
		lastErr error
	)
	for {
		e, err := fetchEvidence(ops)
		if err == nil && ok(e) {
			t.Logf("%s after %s", what, time.Since(start).Round(time.Second))
			return e
		}
		if err == nil {
			last = e
		}
		lastErr = err
		if time.Now().After(deadline) {
			t.Fatalf("%s: not seen within %s (last error: %v; last evidence: %s)", what, timeout, lastErr, last.raw)
		}
		time.Sleep(evidenceEvery)
	}
}

// probeSince returns probe's result if it is newer than the one in before.
// Results are compared by their own timestamps, never the test's clock, so
// clock skew between the host and the cluster cannot matter.
func probeSince(e, before evidenceView, probe string) (api.ProbeResult, bool) {
	res, ok := e.Scenarios.Probes[probe]
	if !ok {
		return res, false
	}
	prev, had := before.Scenarios.Probes[probe]
	return res, !had || res.At.After(prev.At)
}

// echoResponse is ops-api's GET /echo body.
type echoResponse struct {
	Headers map[string]string `json:"headers"`
}

// TestAuthorizationStripped asserts the gateway hands ops-api the caller's
// identity as rider headers taken from the token, never the token itself:
// Authorization is stripped and forged rider headers are overwritten.
func TestAuthorizationStripped(t *testing.T) {
	ops := opsRider(t)
	claims := decodeClaims(t, ops.token)
	status, body, err := opsSend(ops, http.MethodGet, "/echo",
		withHeader("x-rider-id", "00000000-0000-0000-0001-000000000001"),
		withHeader("x-rider-tier", "forged"))
	if err != nil {
		t.Fatal(err)
	}
	if status != http.StatusOK {
		t.Fatalf("GET /echo: status %d: %.200s", status, body)
	}
	var echo echoResponse
	if err := json.Unmarshal(body, &echo); err != nil {
		t.Fatalf("decode echo: %v", err)
	}
	if v, ok := echo.Headers["authorization"]; ok {
		t.Errorf("ops-api received an authorization header (%d bytes)", len(v))
	}
	if got := echo.Headers["x-rider-id"]; got != claims.Subject {
		t.Errorf("x-rider-id %q, want the token's sub %q", got, claims.Subject)
	}
	if got := echo.Headers["x-rider-tier"]; got != claims.Tier {
		t.Errorf("x-rider-tier %q, want the token's tier %q", got, claims.Tier)
	}
}

const (
	// stepQuiet is how long after a waypoint step ingress must answer
	// without a 5xx: past the waypoint's drain, when the connections the
	// step left on the old config are closed.
	stepQuiet = 60 * time.Second
	// stepWatchEvery is how often the watcher reads through ingress.
	stepWatchEvery = 100 * time.Millisecond
)

// ingressWatch reads a rider's trip through ingress and the waypoint in a
// loop, and holds the rider's SSE stream open the way the app does, while a
// waypoint step lands. It records every failed read and failed reconnect.
type ingressWatch struct {
	before int
	stop   chan struct{}
	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu       sync.Mutex
	reads    int
	streams  int
	drops    []string
	failures []string
}

// sseReconnect is the app's first reconnect delay after a dropped stream.
const sseReconnect = time.Second

// sseClient has no timeout: a stream stays open until the server ends it.
var sseClient = &http.Client{}

var ingress5xxSeries = regexp.MustCompile(`(?m)^envoy_http_downstream_rq_xx\{envoy_response_code_class="5",envoy_http_conn_manager_prefix="https?_\d+"\} (\d+)`)

// ingress5xx returns how many 5xx ingress has answered, read from its Envoy
// stats through the API server's pod proxy.
func ingress5xx(t *testing.T) int {
	t.Helper()
	pod := kubectlStdout(t, nil, "-n", appNS, "get", "pod", "-l", "gateway.networking.k8s.io/gateway-name=ingress",
		"-o", "jsonpath={.items[0].metadata.name}")
	stats := kubectlStdout(t, nil, "get", "--raw", "/api/v1/namespaces/"+appNS+"/pods/"+pod+":9091/proxy/stats/prometheus")
	// One series per listener port: http_80, and another under TLS.
	series := ingress5xxSeries.FindAllStringSubmatch(stats, -1)
	if len(series) == 0 {
		t.Fatal("ingress stats have no downstream 5xx count")
	}
	total := 0
	for _, m := range series {
		n, err := strconv.Atoi(m[1])
		if err != nil {
			t.Fatalf("ingress 5xx count %q: %v", m[1], err)
		}
		total += n
	}
	return total
}

// watchIngress starts watching ingress as r, before a waypoint step.
func watchIngress(t *testing.T, r rider) *ingressWatch {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	w := &ingressWatch{before: ingress5xx(t), stop: make(chan struct{}), cancel: cancel}
	w.wg.Go(w.poll(r))
	w.wg.Go(w.stream(ctx, r))
	t.Cleanup(w.halt)
	return w
}

func (w *ingressWatch) fail(format string, args ...any) {
	w.failures = append(w.failures, time.Now().Format(time.TimeOnly)+" "+fmt.Sprintf(format, args...))
}

func (w *ingressWatch) poll(r rider) func() {
	return func() {
		tick := time.NewTicker(stepWatchEvery)
		defer tick.Stop()
		for {
			select {
			case <-w.stop:
				return
			case <-tick.C:
			}
			status, body, err := send(&r, http.MethodGet, queryURL+"/me/trip", nil)
			w.mu.Lock()
			w.reads++
			switch {
			case err != nil:
				w.fail("read: %v", err)
			case status >= 500:
				w.fail("read: %d %.120s", status, body)
			}
			w.mu.Unlock()
		}
	}
}

// stream holds /me/stream open, reconnecting after sseReconnect whenever
// the server ends it. A drop is expected when the waypoint closes drained
// connections; a reconnect that fails is not.
func (w *ingressWatch) stream(ctx context.Context, r rider) func() {
	return func() {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, queryURL+"/me/stream", nil)
		if err != nil {
			w.mu.Lock()
			w.fail("stream request: %v", err)
			w.mu.Unlock()
			return
		}
		req.Header.Set("Authorization", "Bearer "+r.token)
		for ctx.Err() == nil {
			resp, err := sseClient.Do(req)
			w.mu.Lock()
			switch {
			case ctx.Err() != nil:
			case err != nil:
				w.fail("stream connect: %v", err)
			case resp.StatusCode != http.StatusOK:
				w.fail("stream connect: status %d", resp.StatusCode)
			default:
				w.streams++
			}
			w.mu.Unlock()
			if err == nil {
				_, _ = io.Copy(io.Discard, resp.Body)
				resp.Body.Close()
				if ctx.Err() == nil {
					w.mu.Lock()
					w.drops = append(w.drops, time.Now().Format(time.TimeOnly))
					w.mu.Unlock()
				}
			}
			select {
			case <-ctx.Done():
			case <-time.After(sseReconnect):
			}
		}
	}
}

func (w *ingressWatch) halt() {
	select {
	case <-w.stop:
	default:
		close(w.stop)
		w.cancel()
	}
	w.wg.Wait()
}

// assertClean waits until stepQuiet after stepped, when the step returned,
// then fails if any read failed or ingress answered any 5xx since the watch
// began.
func (w *ingressWatch) assertClean(t *testing.T, what string, stepped time.Time) {
	t.Helper()
	if wait := time.Until(stepped.Add(stepQuiet)); wait > 0 {
		// The watcher runs meanwhile; this only lets the drain pass.
		time.Sleep(wait)
	}
	w.halt()
	after := ingress5xx(t)
	w.mu.Lock()
	defer w.mu.Unlock()
	t.Logf("%s: %d reads through ingress; %d SSE streams, dropped at %v; %d failures; ingress answered %d 5xx",
		what, w.reads, w.streams, w.drops, len(w.failures), after-w.before)
	if len(w.failures) > 0 || after != w.before {
		t.Fatalf("%s: errors at ingress within %s of the step: %d 5xx, failures: %s",
			what, stepQuiet, after-w.before, strings.Join(w.failures, "; "))
	}
}
