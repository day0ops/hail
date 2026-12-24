package engine_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/services/ops-api/internal/engine"
	"github.com/day0ops/hail/services/ops-api/internal/kube/kubetest"
	"github.com/day0ops/hail/services/ops-api/internal/marker"
)

var vars = scenarios.Vars{AppNamespace: "app", InfraNamespace: "infra", EgressNamespace: "egress"}

// fixture: canary (two route steps, excludes chaos), chaos (an action step
// then a policy step in the infra namespace, excludes canary).
var fixture = fstest.MapFS{
	"canary/scenario.yaml": {Data: []byte(`title: Canary
summary: Canary rollout
evidence: quotes
excludes: [chaos]
steps:
  - label: "20%"
    apply: [route-20.yaml]
  - label: "50%"
    apply: [route-50.yaml]
`)},
	"canary/route-20.yaml": {Data: []byte(route("20"))},
	"canary/route-50.yaml": {Data: []byte(route("50"))},
	"chaos/scenario.yaml": {Data: []byte(`title: Chaos
summary: Break one replica
evidence: matching
excludes: [canary]
steps:
  - label: Break one replica
    action: chaos-on
  - label: Lock
    apply: [policy.yaml]
`)},
	"chaos/policy.yaml": {Data: []byte(`apiVersion: security.istio.io/v1
kind: AuthorizationPolicy
metadata:
  name: scn-chaos-policy
  namespace: "{{ .InfraNamespace }}"
  labels:
    hail.demo/scenario: chaos
`)},
}

func route(weight string) string {
	return `apiVersion: gateway.networking.k8s.io/v1
kind: HTTPRoute
metadata:
  name: scn-canary-route
  labels:
    hail.demo/scenario: canary
spec:
  weight: "` + weight + `"
`
}

// recordingAction records calls. On Undo it also records whether the
// scenario's marker still existed, since Undo must be able to read it.
type recordingAction struct {
	markers marker.Store

	// held, if set, is closed when Do starts, which then waits for hold.
	held, hold chan struct{}

	mu           sync.Mutex
	fail         error
	done         []string
	undone       []string
	markerOnUndo []bool
}

// Do fails on a cancelled context, like a real cluster call would, and
// stages chaosPod.
func (a *recordingAction) Do(ctx context.Context, scenario string, step scenarios.Step) error {
	if a.held != nil {
		close(a.held)
		<-a.hold
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.fail != nil {
		return a.fail
	}
	a.done = append(a.done, scenario+":"+step.Label)
	return marker.Stage(ctx, "chaosPod", fmt.Sprintf("pod-%d", len(a.done)))
}

func (a *recordingAction) Undo(ctx context.Context, scenario string) error {
	data, err := a.markers.Data(ctx, scenario)
	if err != nil {
		return err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.undone = append(a.undone, scenario)
	a.markerOnUndo = append(a.markerOnUndo, data != nil)
	return nil
}

// recordingPublisher records every published step as "scenario/step/label".
type recordingPublisher struct {
	mu        sync.Mutex
	published []string
}

func (p *recordingPublisher) PublishStep(_ context.Context, scenario string, step int, label string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.published = append(p.published, fmt.Sprintf("%s/%d/%s", scenario, step, label))
}

type rig struct {
	fake   *kubetest.Fake
	action *recordingAction
	steps  *recordingPublisher
	list   []scenarios.Scenario
}

func newRig(t *testing.T) *rig {
	t.Helper()
	list, err := scenarios.Load(fixture)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	fake := kubetest.NewFake()
	return &rig{
		fake:   fake,
		action: &recordingAction{markers: marker.Store{Client: fake, Namespace: "app"}},
		steps:  &recordingPublisher{},
		list:   list,
	}
}

func (r *rig) engine(t *testing.T) *engine.Engine {
	t.Helper()
	e, err := engine.New(r.fake, r.list, vars, map[string]engine.Action{"chaos-on": r.action}, r.steps)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return e
}

func currentSteps(t *testing.T, e *engine.Engine) map[string]int {
	t.Helper()
	views, err := e.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	out := map[string]int{}
	for _, v := range views {
		out[v.Name] = v.CurrentStep
	}
	return out
}

func names(objs []*unstructured.Unstructured) []string {
	var out []string
	for _, o := range objs {
		out = append(out, o.GetKind()+" "+o.GetNamespace()+"/"+o.GetName())
	}
	return out
}

func TestNextAppliesStepAndWritesMarker(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()

	v, err := e.Next(ctx, "canary")
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if v.CurrentStep != 1 || v.Steps[0].Manifests == "" {
		t.Fatalf("Next: got step %d, manifests %q", v.CurrentStep, v.Steps[0].Manifests)
	}
	got := names(r.fake.All("hail.demo/scenario=canary"))
	want := []string{"ConfigMap app/scn-canary-step", "HTTPRoute app/scn-canary-route"}
	if !slices.Equal(got, want) {
		t.Fatalf("objects: got %v, want %v", got, want)
	}
	if _, err := e.Next(ctx, "canary"); err != nil {
		t.Fatalf("second Next: %v", err)
	}
	for _, o := range r.fake.All("hail.demo/scenario=canary") {
		switch o.GetKind() {
		case "ConfigMap":
			if s, _, _ := unstructured.NestedString(o.Object, "data", "step"); s != "2" {
				t.Fatalf("marker step: got %q, want 2", s)
			}
		case "HTTPRoute":
			if w, _, _ := unstructured.NestedString(o.Object, "spec", "weight"); w != "50" {
				t.Fatalf("route weight: got %q, want 50", w)
			}
		}
	}
	if _, err := e.Next(ctx, "canary"); !errors.Is(err, engine.ErrLastStep) {
		t.Fatalf("third Next: got %v, want ErrLastStep", err)
	}
}

// TestListIncludesSummary checks that List carries each scenario's summary
// through to the view, for the presenter console's scenario cards.
func TestListIncludesSummary(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	views, err := e.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	want := map[string]string{"canary": "Canary rollout", "chaos": "Break one replica"}
	for _, v := range views {
		if v.Summary != want[v.Name] {
			t.Fatalf("%s: summary = %q, want %q", v.Name, v.Summary, want[v.Name])
		}
	}
}

func TestNextRejectsExcluded(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()

	if _, err := e.Next(ctx, "chaos"); err != nil {
		t.Fatalf("Next(chaos): %v", err)
	}
	_, err := e.Next(ctx, "canary")
	var conflict *engine.ConflictError
	if !errors.As(err, &conflict) || !slices.Equal(conflict.BlockedBy, []string{"chaos"}) {
		t.Fatalf("Next(canary): got %v, want conflict blocked by chaos", err)
	}
	if got := currentSteps(t, e); got["canary"] != 0 {
		t.Fatalf("canary step: got %d, want 0", got["canary"])
	}
	views, err := e.List(ctx)
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	for _, v := range views {
		if v.Name == "canary" && !slices.Equal(v.BlockedBy, []string{"chaos"}) {
			t.Fatalf("canary blockedBy: got %v", v.BlockedBy)
		}
	}
	if _, err := e.Next(ctx, "nope"); !errors.Is(err, engine.ErrUnknownScenario) {
		t.Fatalf("Next(nope): got %v, want ErrUnknownScenario", err)
	}
}

func TestRevertDeletesAllLabeledKindsAndUndoesActions(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()

	for range 2 {
		if _, err := e.Next(ctx, "chaos"); err != nil {
			t.Fatalf("Next: %v", err)
		}
	}
	got := names(r.fake.All("hail.demo/scenario=chaos"))
	want := []string{"AuthorizationPolicy infra/scn-chaos-policy", "ConfigMap app/scn-chaos-step"}
	if !slices.Equal(got, want) {
		t.Fatalf("before revert: got %v, want %v", got, want)
	}
	v, err := e.Revert(ctx, "chaos")
	if err != nil {
		t.Fatalf("Revert: %v", err)
	}
	if v.CurrentStep != 0 {
		t.Fatalf("Revert: got step %d, want 0", v.CurrentStep)
	}
	if left := r.fake.All("hail.demo/scenario=chaos"); len(left) != 0 {
		t.Fatalf("after revert: %v remain", names(left))
	}
	if !slices.Equal(r.action.done, []string{"chaos:Break one replica"}) {
		t.Fatalf("Do calls: got %v", r.action.done)
	}
	if !slices.Equal(r.action.undone, []string{"chaos"}) || !r.action.markerOnUndo[0] {
		t.Fatalf("Undo calls: got %v, marker present %v", r.action.undone, r.action.markerOnUndo)
	}
}

func TestRevertDeletesUnmanagedLabeledResources(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)

	manual := func(name string, lbls map[string]string) *unstructured.Unstructured {
		o := &unstructured.Unstructured{}
		o.SetAPIVersion("gateway.networking.k8s.io/v1")
		o.SetKind("HTTPRoute")
		o.SetNamespace("app")
		o.SetName(name)
		o.SetLabels(lbls)
		return o
	}
	r.fake.Put(manual("scn-canary-by-hand", map[string]string{"hail.demo/scenario": "canary"}))
	r.fake.Put(manual("unrelated", map[string]string{"app": "pricing"}))

	if got := currentSteps(t, e); got["canary"] != 0 {
		t.Fatalf("hand-applied object changed the step: %d", got["canary"])
	}
	if _, err := e.Revert(context.Background(), "canary"); err != nil {
		t.Fatalf("Revert: %v", err)
	}
	if left := r.fake.All("hail.demo/scenario=canary"); len(left) != 0 {
		t.Fatalf("after revert: %v remain", names(left))
	}
	if left := r.fake.All("app=pricing"); len(left) != 1 {
		t.Fatalf("unlabeled object deleted: %v", names(left))
	}
}

func TestStateRebuiltFromCluster(t *testing.T) {
	r := newRig(t)
	ctx := context.Background()
	first := r.engine(t)
	for range 2 {
		if _, err := first.Next(ctx, "canary"); err != nil {
			t.Fatalf("Next: %v", err)
		}
	}
	got := currentSteps(t, r.engine(t))
	if got["canary"] != 2 || got["chaos"] != 0 {
		t.Fatalf("new engine: got %v, want canary 2 and chaos 0", got)
	}
}

// TestConcurrentNextAppliesEachStepOnce races two Next calls: each either
// applies the next step or is turned away busy, so no step is skipped or
// applied twice.
func TestConcurrentNextAppliesEachStepOnce(t *testing.T) {
	r := newRig(t)
	r.fake.ApplyDelay = 20 * time.Millisecond
	e := r.engine(t)

	var wg sync.WaitGroup
	var mu sync.Mutex
	var steps []int
	for range 2 {
		wg.Go(func() {
			v, err := e.Next(context.Background(), "canary")
			switch {
			case errors.Is(err, engine.ErrBusy):
			case err != nil:
				t.Errorf("Next: %v", err)
			default:
				mu.Lock()
				steps = append(steps, v.CurrentStep)
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	slices.Sort(steps)
	want := []int{1, 2}[:len(steps)]
	if len(steps) == 0 || !slices.Equal(steps, want) {
		t.Fatalf("concurrent Next: got steps %v, want %v", steps, want)
	}
	if got := currentSteps(t, e)["canary"]; got != len(steps) {
		t.Fatalf("canary at step %d after %d successful Next calls", got, len(steps))
	}
}

// TestMutationsFailFastWhileOneRuns holds a step's action: Next, Revert and
// Rerun answer ErrBusy at once rather than queue, and the slot frees once
// the step is done.
func TestMutationsFailFastWhileOneRuns(t *testing.T) {
	r := newRig(t)
	r.action.held, r.action.hold = make(chan struct{}), make(chan struct{})
	e := r.engine(t)
	ctx := context.Background()

	done := make(chan error, 1)
	go func() {
		_, err := e.Next(ctx, "chaos")
		done <- err
	}()
	<-r.action.held
	for name, fn := range map[string]func(context.Context, string) (engine.ScenarioView, error){
		"Next": e.Next, "Revert": e.Revert, "Rerun": e.Rerun,
	} {
		if _, err := fn(ctx, "canary"); !errors.Is(err, engine.ErrBusy) {
			t.Errorf("%s while a step runs: got %v, want ErrBusy", name, err)
		}
	}
	close(r.action.hold)
	if err := <-done; err != nil {
		t.Fatalf("running Next: %v", err)
	}
	if got := currentSteps(t, e)["chaos"]; got != 1 {
		t.Fatalf("chaos at step %d, want 1", got)
	}
	r.action.held = nil
	if _, err := e.Revert(ctx, "chaos"); err != nil {
		t.Fatalf("Revert after the step: %v", err)
	}
}

func TestRerunRepeatsCurrentAction(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()

	if _, err := e.Rerun(ctx, "chaos"); !errors.Is(err, engine.ErrNotActive) {
		t.Fatalf("Rerun at step 0: got %v, want ErrNotActive", err)
	}
	if _, err := e.Next(ctx, "chaos"); err != nil {
		t.Fatalf("Next: %v", err)
	}
	if _, err := e.Rerun(ctx, "chaos"); err != nil {
		t.Fatalf("Rerun: %v", err)
	}
	if len(r.action.done) != 2 {
		t.Fatalf("Do calls: got %v, want 2", r.action.done)
	}
	if _, err := e.Next(ctx, "chaos"); err != nil {
		t.Fatalf("Next: %v", err)
	}
	if _, err := e.Rerun(ctx, "chaos"); !errors.Is(err, engine.ErrNotActive) {
		t.Fatalf("Rerun on an action-less step: got %v, want ErrNotActive", err)
	}
}

func TestNewRejectsUnregisteredAction(t *testing.T) {
	r := newRig(t)
	if _, err := engine.New(r.fake, r.list, vars, nil, nil); err == nil {
		t.Fatal("New: want error for unregistered chaos-on")
	}
}

func markerData(t *testing.T, r *rig, scenario string) map[string]string {
	t.Helper()
	data, err := r.action.markers.Data(context.Background(), scenario)
	if err != nil {
		t.Fatalf("Data: %v", err)
	}
	return data
}

func TestNextWritesStagedActionStateWithStep(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()
	if _, err := e.Next(ctx, "chaos"); err != nil {
		t.Fatalf("Next: %v", err)
	}
	if d := markerData(t, r, "chaos"); d["step"] != "1" || d["chaosPod"] != "pod-1" {
		t.Fatalf("marker: got %v, want step 1 and chaosPod pod-1", d)
	}
	if _, err := e.Rerun(ctx, "chaos"); err != nil {
		t.Fatalf("Rerun: %v", err)
	}
	if d := markerData(t, r, "chaos"); d["step"] != "1" || d["chaosPod"] != "pod-2" {
		t.Fatalf("marker after rerun: got %v, want step 1 and chaosPod pod-2", d)
	}
}

func TestNextIgnoresCallerCancellation(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	v, err := e.Next(ctx, "chaos")
	if err != nil || v.CurrentStep != 1 {
		t.Fatalf("Next on a cancelled request: got %d, %v; want step 1", v.CurrentStep, err)
	}
}

func TestNextPartialFailureKeepsStepAndSaysSo(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	r.action.fail = errors.New("no ready pod")
	_, err := e.Next(context.Background(), "chaos")
	if err == nil || !strings.Contains(err.Error(), "step 1 partially applied; retry next or revert") {
		t.Fatalf("Next: got %v, want a partial-apply error", err)
	}
	if d := markerData(t, r, "chaos"); d != nil {
		t.Fatalf("marker written despite the failure: %v", d)
	}
}

func TestStepUnknownReadsActive(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()
	if _, err := e.Next(ctx, "chaos"); err != nil {
		t.Fatalf("Next: %v", err)
	}
	cm := r.fake.All("hail.demo/marker=true")[0]
	cm.Object["data"] = map[string]any{"chaosPod": "pod-1"}
	r.fake.Put(cm)

	if got := currentSteps(t, e); got["chaos"] != marker.StepUnknown {
		t.Fatalf("stepless marker: got step %d, want StepUnknown", got["chaos"])
	}
	var conflict *engine.ConflictError
	if _, err := e.Next(ctx, "canary"); !errors.As(err, &conflict) {
		t.Fatalf("Next(canary) beside a stepless chaos: got %v, want conflict", err)
	}
	if _, err := e.Next(ctx, "chaos"); !errors.Is(err, engine.ErrStepUnknown) {
		t.Fatalf("Next(chaos): got %v, want ErrStepUnknown", err)
	}
	if _, err := e.Revert(ctx, "chaos"); err != nil {
		t.Fatalf("Revert: %v", err)
	}
	if got := currentSteps(t, e); got["chaos"] != 0 {
		t.Fatalf("after revert: got step %d, want 0", got["chaos"])
	}
}

// A reconcile loop writing action state outside a step reads the marker,
// a revert deletes it, and the write must fail rather than recreate it.
func TestRevertRacingReconcileLeavesNoMarker(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()
	if _, err := e.Next(ctx, "chaos"); err != nil {
		t.Fatalf("Next: %v", err)
	}
	err := r.action.markers.Update(ctx, "chaos", func(d map[string]string) {
		if _, err := e.Revert(ctx, "chaos"); err != nil {
			t.Fatalf("Revert: %v", err)
		}
		d["chaosPod"] = "pod-moved"
	})
	if !errors.Is(err, marker.ErrNoMarker) {
		t.Fatalf("reconcile Update: got %v, want ErrNoMarker", err)
	}
	if left := r.fake.All("hail.demo/scenario=chaos"); len(left) != 0 {
		t.Fatalf("after revert: %v remain", names(left))
	}
	if got := currentSteps(t, e); got["chaos"] != 0 {
		t.Fatalf("chaos step: got %d, want 0", got["chaos"])
	}
}

func TestRevertSweepsKindsNoStepRenders(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	vs := &unstructured.Unstructured{}
	vs.SetAPIVersion("networking.istio.io/v1")
	vs.SetKind("VirtualService")
	vs.SetNamespace("app")
	vs.SetName("scn-canary-vs")
	vs.SetLabels(map[string]string{"hail.demo/scenario": "canary"})
	r.fake.Put(vs)
	pa := vs.DeepCopy()
	pa.SetAPIVersion("security.istio.io/v1")
	pa.SetKind("PeerAuthentication")
	pa.SetNamespace("infra")
	pa.SetName("scn-canary-pa")
	r.fake.Put(pa)
	ap := vs.DeepCopy()
	ap.SetAPIVersion("security.istio.io/v1")
	ap.SetKind("AuthorizationPolicy")
	ap.SetNamespace("egress")
	ap.SetName("scn-canary-egress")
	r.fake.Put(ap)

	if _, err := e.Revert(context.Background(), "canary"); err != nil {
		t.Fatalf("Revert: %v", err)
	}
	if left := r.fake.All("hail.demo/scenario=canary"); len(left) != 0 {
		t.Fatalf("after revert: %v remain", names(left))
	}
}

func TestRevertSkipsUninstalledKinds(t *testing.T) {
	r := newRig(t)
	r.fake.Missing = []string{"VirtualService", "AuthorizationPolicy"}
	e := r.engine(t)
	ctx := context.Background()
	if _, err := e.Next(ctx, "canary"); err != nil {
		t.Fatalf("Next: %v", err)
	}
	if _, err := e.Revert(ctx, "canary"); err != nil {
		t.Fatalf("Revert with uninstalled kinds: %v", err)
	}
	if left := r.fake.All("hail.demo/scenario=canary"); len(left) != 0 {
		t.Fatalf("after revert: %v remain", names(left))
	}
}

// TestStepsPublished checks that applied steps and reverts are announced
// with their labels, and a failed step is not.
func TestStepsPublished(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()
	for range 2 {
		if _, err := e.Next(ctx, "canary"); err != nil {
			t.Fatalf("Next: %v", err)
		}
	}
	if _, err := e.Revert(ctx, "canary"); err != nil {
		t.Fatalf("Revert: %v", err)
	}
	r.action.fail = errors.New("no ready pod")
	if _, err := e.Next(ctx, "chaos"); err == nil {
		t.Fatal("Next: want the action's failure")
	}
	want := []string{"canary/1/20%", "canary/2/50%", "canary/0/" + engine.RevertedLabel}
	if !slices.Equal(r.steps.published, want) {
		t.Fatalf("published %v, want %v", r.steps.published, want)
	}
}

func TestRevertAllRevertsEveryScenario(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()
	for range 2 {
		if _, err := e.Next(ctx, "canary"); err != nil {
			t.Fatalf("Next: %v", err)
		}
	}
	stray := &unstructured.Unstructured{}
	stray.SetAPIVersion("security.istio.io/v1")
	stray.SetKind("AuthorizationPolicy")
	stray.SetNamespace("infra")
	stray.SetName("scn-chaos-by-hand")
	stray.SetLabels(map[string]string{"hail.demo/scenario": "chaos"})
	r.fake.Put(stray)

	err := e.Exclusive(ctx, func(rv engine.Reverter) error { return rv.RevertAll(ctx) })
	if err != nil {
		t.Fatalf("RevertAll: %v", err)
	}
	if left := r.fake.All("hail.demo/scenario"); len(left) != 0 {
		t.Fatalf("after RevertAll: %v remain", names(left))
	}
	if got := currentSteps(t, e); got["canary"] != 0 || got["chaos"] != 0 {
		t.Fatalf("steps after RevertAll: %v", got)
	}
	if !slices.Equal(r.action.undone, []string{"chaos"}) {
		t.Fatalf("Undo calls: got %v, want [chaos]", r.action.undone)
	}
	// Only scenarios that were active announce their revert.
	want := []string{"canary/1/20%", "canary/2/50%", "canary/0/" + engine.RevertedLabel}
	if !slices.Equal(r.steps.published, want) {
		t.Fatalf("published %v, want %v", r.steps.published, want)
	}
}

// TestStepsFailFastDuringExclusive checks that Next, Revert and Rerun
// answer ErrBusy while a reset holds the engine, and work again after.
func TestStepsFailFastDuringExclusive(t *testing.T) {
	r := newRig(t)
	e := r.engine(t)
	ctx := context.Background()

	inside := make(chan struct{})
	release := make(chan struct{})
	done := make(chan error, 1)
	go func() {
		done <- e.Exclusive(ctx, func(engine.Reverter) error {
			close(inside)
			<-release
			return nil
		})
	}()
	<-inside
	for name, fn := range map[string]func(context.Context, string) (engine.ScenarioView, error){
		"Next": e.Next, "Revert": e.Revert, "Rerun": e.Rerun,
	} {
		if _, err := fn(ctx, "canary"); !errors.Is(err, engine.ErrBusy) {
			t.Errorf("%s during Exclusive: got %v, want ErrBusy", name, err)
		}
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatalf("Exclusive: %v", err)
	}
	if _, err := e.Next(ctx, "canary"); err != nil {
		t.Fatalf("Next after Exclusive: %v", err)
	}
}

// TestExclusiveWaitsForRunningStep checks that a reset waits for a running
// step within its budget, and gives up when the budget runs out first.
func TestExclusiveWaitsForRunningStep(t *testing.T) {
	r := newRig(t)
	r.action.held, r.action.hold = make(chan struct{}), make(chan struct{})
	e := r.engine(t)
	ctx := context.Background()

	next := make(chan error, 1)
	go func() {
		_, err := e.Next(ctx, "chaos")
		next <- err
	}()
	<-r.action.held

	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	ran := false
	err := e.Exclusive(short, func(engine.Reverter) error { ran = true; return nil })
	if !errors.Is(err, context.DeadlineExceeded) || ran {
		t.Fatalf("Exclusive past its deadline: got %v, ran %v; want DeadlineExceeded without running", err, ran)
	}

	done := make(chan error, 1)
	go func() {
		done <- e.Exclusive(ctx, func(engine.Reverter) error { ran = true; return nil })
	}()
	select {
	case err := <-done:
		t.Fatalf("Exclusive returned while a step ran: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(r.action.hold)
	if err := <-next; err != nil {
		t.Fatalf("Next: %v", err)
	}
	if err := <-done; err != nil || !ran {
		t.Fatalf("Exclusive after the step: got %v, ran %v", err, ran)
	}
}

// lockFixture is a scenario whose one step applies a policy and verifies
// exfil is denied.
var lockFixture = fstest.MapFS{
	"lock/scenario.yaml": {Data: []byte(`title: Lock
summary: Lock egress
evidence: egress
steps:
  - label: Lock egress
    apply: [policy.yaml]
    verify: [exfil]
`)},
	"lock/policy.yaml": {Data: []byte(`apiVersion: security.istio.io/v1
kind: AuthorizationPolicy
metadata:
  name: scn-lock-policy
  namespace: "{{ .EgressNamespace }}"
  labels:
    hail.demo/scenario: lock
`)},
}

// verifyingProbe is a rogue-probe action that can verify. It records which
// policies were applied when Verify ran, and answers fail.
type verifyingProbe struct {
	fake     *kubetest.Fake
	fail     error
	probes   []string
	policies int
}

func (*verifyingProbe) Do(context.Context, string, scenarios.Step) error { return nil }

func (*verifyingProbe) Undo(context.Context, string) error { return nil }

func (p *verifyingProbe) Verify(ctx context.Context, probes []string) error {
	if _, ok := ctx.Deadline(); !ok {
		return errors.New("verify ran without a deadline")
	}
	p.probes = probes
	p.policies = len(p.fake.All("hail.demo/scenario=lock"))
	return p.fail
}

func lockEngine(t *testing.T, fake *kubetest.Fake, probe engine.Action) (*engine.Engine, error) {
	t.Helper()
	list, err := scenarios.Load(lockFixture)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	return engine.New(fake, list, vars, map[string]engine.Action{scenarios.ProbeAction: probe}, nil)
}

func TestNextVerifiesAfterApplying(t *testing.T) {
	fake := kubetest.NewFake()
	probe := &verifyingProbe{fake: fake}
	e, err := lockEngine(t, fake, probe)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	v, err := e.Next(context.Background(), "lock")
	if err != nil {
		t.Fatalf("Next: %v", err)
	}
	if v.CurrentStep != 1 {
		t.Fatalf("step: got %d, want 1", v.CurrentStep)
	}
	if !slices.Equal(probe.probes, []string{"exfil"}) || probe.policies != 1 {
		t.Fatalf("Verify saw probes %v with %d policies applied, want [exfil] after the policy", probe.probes, probe.policies)
	}
}

func TestListReportsVerifiedSteps(t *testing.T) {
	list, err := scenarios.Load(scenarios.FS)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	fake := kubetest.NewFake()
	actions := map[string]engine.Action{scenarios.ProbeAction: &verifyingProbe{fake: fake}}
	for _, name := range []string{"chaos-on", "chaos-off", "kill-query-service"} {
		actions[name] = &recordingAction{}
	}
	e, err := engine.New(fake, list, vars, actions, nil)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	views, err := e.List(context.Background())
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	var got []string
	for _, v := range views {
		for _, st := range v.Steps {
			if st.Verified {
				got = append(got, v.Name+"/"+st.Label)
			}
		}
	}
	if want := []string{"egress-control/Lock egress", "zero-trust/Lock down"}; !slices.Equal(got, want) {
		t.Fatalf("verified steps: got %v, want %v", got, want)
	}
}

func TestNextFailsWhenStepNotInEffect(t *testing.T) {
	fake := kubetest.NewFake()
	probe := &verifyingProbe{fake: fake, fail: errors.New("probe exfil not denied after 50s: allowed 200 OK")}
	e, err := lockEngine(t, fake, probe)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	_, err = e.Next(context.Background(), "lock")
	if err == nil || !strings.Contains(err.Error(), "not in effect") || !strings.Contains(err.Error(), "exfil") {
		t.Fatalf("Next: got %v, want a not-in-effect error naming exfil", err)
	}
	if got := currentSteps(t, e)["lock"]; got != 0 {
		t.Fatalf("step: got %d, want 0 (unrecorded)", got)
	}
}

func TestNewRejectsVerifyWithoutVerifier(t *testing.T) {
	if _, err := lockEngine(t, kubetest.NewFake(), &recordingAction{}); err == nil {
		t.Fatal("New: want error for a verify step without a verifying probe action")
	}
}
