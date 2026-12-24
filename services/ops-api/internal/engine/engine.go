// Package engine steps scenarios forward and reverts them. State lives in
// the cluster (spec 7.1): a scenario's current step is its marker
// ConfigMap, and revert deletes by label, so restarts and manual kubectl
// changes are reflected.
package engine

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
	"github.com/day0ops/hail/services/ops-api/internal/marker"
)

// Errors returned by Engine methods.
var (
	ErrUnknownScenario = errors.New("engine: unknown scenario")
	ErrLastStep        = errors.New("engine: scenario is at its last step")
	ErrNotActive       = errors.New("engine: no active step with an action to rerun")
	ErrStepUnknown     = errors.New("engine: marker has no valid step; revert the scenario")
	// ErrBusy is returned by Next, Revert and Rerun while another of them,
	// or a reset, is running.
	ErrBusy = errors.New("engine: another step or reset is running")
)

// mutationTimeout bounds one Next, Revert or Rerun. Mutations ignore the
// caller's cancellation, so a closed browser tab cannot stop a step halfway.
const mutationTimeout = 60 * time.Second

func detach(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), mutationTimeout)
}

// ConflictError is returned by Next when an excluded scenario is active.
type ConflictError struct {
	BlockedBy []string
}

func (e *ConflictError) Error() string {
	return "engine: blocked by active " + strings.Join(e.BlockedBy, ", ")
}

// Action is a step's side effect beyond manifests, registered by name.
type Action interface {
	// Do runs the action for step of scenario. State it keeps goes through
	// marker.Stage(ctx, ...) and is written with the step.
	Do(ctx context.Context, scenario string, step scenarios.Step) error
	// Undo reverses it on revert, while scenario's marker still exists.
	// It must succeed when there is nothing to undo.
	Undo(ctx context.Context, scenario string) error
}

// Verifier is implemented by the scenarios.ProbeAction action. Next uses it
// to hold back a step that lists verify probes until it is in effect.
type Verifier interface {
	// Verify returns once the mesh denies every one of probes, or an error
	// saying which probe still got through when ctx ends first.
	Verify(ctx context.Context, probes []string) error
}

// StepPublisher announces applied and reverted steps. It is best effort
// and reports nothing back, so a failed publish never fails a step.
type StepPublisher interface {
	// PublishStep announces scenario at step, 0 when reverted, labeled
	// label.
	PublishStep(ctx context.Context, scenario string, step int, label string)
}

// RevertedLabel labels the step 0 a revert publishes.
const RevertedLabel = "Reverted"

// StepView is one step as the API shows it.
type StepView struct {
	Label  string `json:"label"`
	Action string `json:"action,omitempty"`
	// Manifests is the rendered YAML the step applies.
	Manifests string `json:"manifests"`
	// Verified means Next returns only once the mesh denies the step's
	// verify probes.
	Verified bool `json:"verified"`
}

// ScenarioView is a scenario and its live state.
type ScenarioView struct {
	Name     string `json:"name"`
	Title    string `json:"title"`
	Summary  string `json:"summary"`
	Evidence string `json:"evidence"`
	// CurrentStep is 1-based; 0 means reverted and -1 means active in an
	// unknown state (a marker without a valid step).
	CurrentStep int        `json:"currentStep"`
	Steps       []StepView `json:"steps"`
	Excludes    []string   `json:"excludes"`
	// BlockedBy lists the excluded scenarios that are active now.
	BlockedBy []string `json:"blockedBy"`
}

// target is a kind and namespace revert sweeps by label.
type target struct {
	gvk schema.GroupVersionKind
	ns  string
}

// sweepTargets lists every kind and namespace any scenario may create
// objects in, so revert also removes hand-applied labeled objects of kinds
// the scenario itself never renders. Keep it in line with the ops-api
// Roles in the chart.
func sweepTargets(v scenarios.Vars) []target {
	var (
		authz = schema.GroupVersionKind{Group: "security.istio.io", Version: "v1", Kind: "AuthorizationPolicy"}
		peer  = schema.GroupVersionKind{Group: "security.istio.io", Version: "v1", Kind: "PeerAuthentication"}
		vs    = schema.GroupVersionKind{Group: "networking.istio.io", Version: "v1", Kind: "VirtualService"}
		dr    = schema.GroupVersionKind{Group: "networking.istio.io", Version: "v1", Kind: "DestinationRule"}
		route = schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "HTTPRoute"}
		cm    = schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}
	)
	var out []target
	for _, gvk := range []schema.GroupVersionKind{authz, peer, vs, dr, route, cm} {
		out = append(out, target{gvk: gvk, ns: v.AppNamespace})
	}
	return append(out,
		target{gvk: authz, ns: v.InfraNamespace},
		target{gvk: peer, ns: v.InfraNamespace},
		target{gvk: authz, ns: v.EgressNamespace},
	)
}

type entry struct {
	scenario scenarios.Scenario
	view     ScenarioView
	targets  []target
	actions  []string
}

// Engine runs one mutation at a time and reads state from the cluster on
// each call.
type Engine struct {
	// slot is held by the running mutation. Next, Revert and Rerun fail
	// fast with ErrBusy when it is taken rather than queue past the route
	// timeout and apply a step the caller already saw fail.
	slot    chan struct{}
	kube    kube.Client
	markers marker.Store
	vars    scenarios.Vars
	actions map[string]Action
	steps   StepPublisher
	entries []entry
	byName  map[string]int
}

// New builds an Engine over list. Markers live in vars.AppNamespace. Every
// action a step names must be in actions. steps, if not nil, hears of every
// applied step and revert.
func New(k kube.Client, list []scenarios.Scenario, vars scenarios.Vars, actions map[string]Action, steps StepPublisher) (*Engine, error) {
	e := &Engine{
		kube:    k,
		markers: marker.Store{Client: k, Namespace: vars.AppNamespace},
		vars:    vars,
		actions: actions,
		steps:   steps,
		byName:  map[string]int{},
		slot:    make(chan struct{}, 1),
	}
	for _, s := range list {
		en, err := e.newEntry(s)
		if err != nil {
			return nil, fmt.Errorf("engine: %s: %w", s.Name, err)
		}
		e.byName[s.Name] = len(e.entries)
		e.entries = append(e.entries, en)
	}
	return e, nil
}

func (e *Engine) newEntry(s scenarios.Scenario) (entry, error) {
	en := entry{scenario: s, targets: sweepTargets(e.vars), view: ScenarioView{
		Name:     s.Name,
		Title:    s.Title,
		Summary:  s.Summary,
		Evidence: s.Evidence,
		Excludes: append([]string{}, s.Excludes...),
	}}
	for i, st := range s.Steps {
		text, err := s.Manifests(i+1, e.vars)
		if err != nil {
			return entry{}, err
		}
		en.view.Steps = append(en.view.Steps, StepView{Label: st.Label, Action: st.Action, Manifests: text, Verified: len(st.Verify) > 0})
		applied, err := s.Render(i+1, e.vars)
		if err != nil {
			return entry{}, err
		}
		deleted, err := s.RenderDelete(i+1, e.vars)
		if err != nil {
			return entry{}, err
		}
		for _, o := range slices.Concat(applied, deleted) {
			t := target{gvk: o.GroupVersionKind(), ns: o.GetNamespace()}
			if !slices.Contains(en.targets, t) {
				en.targets = append(en.targets, t)
			}
		}
		if len(st.Verify) > 0 {
			if _, ok := e.actions[scenarios.ProbeAction].(Verifier); !ok {
				return entry{}, fmt.Errorf("step %d verifies probes, but no %s action that can verify is registered", i+1, scenarios.ProbeAction)
			}
		}
		if st.Action == "" || slices.Contains(en.actions, st.Action) {
			continue
		}
		if _, ok := e.actions[st.Action]; !ok {
			return entry{}, fmt.Errorf("action %q is not registered", st.Action)
		}
		en.actions = append(en.actions, st.Action)
	}
	return en, nil
}

// List returns every scenario with its current step.
func (e *Engine) List(ctx context.Context) ([]ScenarioView, error) {
	steps, err := e.markers.Steps(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]ScenarioView, len(e.entries))
	for i, en := range e.entries {
		out[i] = e.view(en, steps)
	}
	return out, nil
}

func (e *Engine) view(en entry, steps map[string]int) ScenarioView {
	v := en.view
	v.CurrentStep = steps[en.scenario.Name]
	v.BlockedBy = []string{}
	for _, x := range en.scenario.Excludes {
		if steps[x] != 0 {
			v.BlockedBy = append(v.BlockedBy, x)
		}
	}
	return v
}

func (e *Engine) tryAcquire() bool {
	select {
	case e.slot <- struct{}{}:
		return true
	default:
		return false
	}
}

func (e *Engine) release() { <-e.slot }

// lookup returns name's entry and the current steps of all scenarios.
func (e *Engine) lookup(ctx context.Context, name string) (entry, map[string]int, error) {
	i, ok := e.byName[name]
	if !ok {
		return entry{}, nil, ErrUnknownScenario
	}
	steps, err := e.markers.Steps(ctx)
	if err != nil {
		return entry{}, nil, err
	}
	return e.entries[i], steps, nil
}

// Next applies name's next step: its manifests, its deletes, then waits
// for its verify probes to be denied, then runs its action, and records the
// step with the action's staged state in the marker last. A failure partway
// leaves the step unrecorded; retrying Next re-applies it idempotently.
func (e *Engine) Next(ctx context.Context, name string) (ScenarioView, error) {
	if !e.tryAcquire() {
		return ScenarioView{}, ErrBusy
	}
	defer e.release()
	ctx, cancel := detach(ctx)
	defer cancel()
	en, steps, err := e.lookup(ctx, name)
	if err != nil {
		return ScenarioView{}, err
	}
	if v := e.view(en, steps); len(v.BlockedBy) > 0 {
		return ScenarioView{}, &ConflictError{BlockedBy: v.BlockedBy}
	}
	cur := steps[name]
	if cur == marker.StepUnknown {
		return ScenarioView{}, ErrStepUnknown
	}
	s := en.scenario
	next := cur + 1
	if next > len(s.Steps) {
		return ScenarioView{}, ErrLastStep
	}
	if err := e.applyStep(ctx, en, next); err != nil {
		return ScenarioView{}, fmt.Errorf("engine: %s step %d partially applied; retry next or revert: %w", name, next, err)
	}
	e.publishStep(ctx, name, next, s.Steps[next-1].Label)
	steps[name] = next
	return e.view(en, steps), nil
}

func (e *Engine) applyStep(ctx context.Context, en entry, step int) error {
	s := en.scenario
	applied, err := s.Render(step, e.vars)
	if err != nil {
		return err
	}
	for _, o := range applied {
		if err := e.kube.Apply(ctx, o); err != nil {
			return err
		}
	}
	deleted, err := s.RenderDelete(step, e.vars)
	if err != nil {
		return err
	}
	for _, o := range deleted {
		gvr, err := e.kube.ResourceFor(o.GroupVersionKind())
		if err != nil {
			return err
		}
		if err := e.kube.Delete(ctx, gvr, o.GetNamespace(), o.GetName()); err != nil {
			return err
		}
	}
	st := s.Steps[step-1]
	if len(st.Verify) > 0 {
		if err := e.actions[scenarios.ProbeAction].(Verifier).Verify(ctx, st.Verify); err != nil {
			return fmt.Errorf("not in effect: %w", err)
		}
	}
	ctx, staged := marker.WithStaging(ctx)
	if st.Action != "" {
		if err := e.actions[st.Action].Do(ctx, s.Name, st); err != nil {
			return fmt.Errorf("action %s: %w", st.Action, err)
		}
	}
	return e.markers.SetStep(ctx, s.Name, step, staged)
}

// Rerun repeats the current step's action.
func (e *Engine) Rerun(ctx context.Context, name string) (ScenarioView, error) {
	if !e.tryAcquire() {
		return ScenarioView{}, ErrBusy
	}
	defer e.release()
	ctx, cancel := detach(ctx)
	defer cancel()
	en, steps, err := e.lookup(ctx, name)
	if err != nil {
		return ScenarioView{}, err
	}
	cur := steps[name]
	if cur < 1 || cur > len(en.scenario.Steps) || en.scenario.Steps[cur-1].Action == "" {
		return ScenarioView{}, ErrNotActive
	}
	st := en.scenario.Steps[cur-1]
	actx, staged := marker.WithStaging(ctx)
	if err := e.actions[st.Action].Do(actx, name, st); err != nil {
		return ScenarioView{}, fmt.Errorf("engine: %s step %d action %s: %w", name, cur, st.Action, err)
	}
	if len(staged) > 0 {
		if err := e.markers.Update(ctx, name, func(d map[string]string) { maps.Copy(d, staged) }); err != nil {
			return ScenarioView{}, err
		}
	}
	return e.view(en, steps), nil
}

// Revert deletes every object labeled with name across the sweep targets
// and every kind and namespace its steps render, including objects applied
// by hand, then undoes its actions, then deletes the marker. A kind that is
// not installed has nothing to delete. A failure leaves the marker so the
// revert can be retried. It runs at any step, including 0.
func (e *Engine) Revert(ctx context.Context, name string) (ScenarioView, error) {
	if !e.tryAcquire() {
		return ScenarioView{}, ErrBusy
	}
	defer e.release()
	ctx, cancel := detach(ctx)
	defer cancel()
	en, steps, err := e.lookup(ctx, name)
	if err != nil {
		return ScenarioView{}, err
	}
	if err := e.revert(ctx, en); err != nil {
		return ScenarioView{}, err
	}
	e.publishStep(ctx, name, 0, RevertedLabel)
	delete(steps, name)
	return e.view(en, steps), nil
}

func (e *Engine) revert(ctx context.Context, en entry) error {
	name := en.scenario.Name
	sel := fmt.Sprintf("%s=%s,%s!=true", scenarios.LabelScenario, name, marker.LabelMarker)
	for _, t := range en.targets {
		gvr, err := e.kube.ResourceFor(t.gvk)
		if meta.IsNoMatchError(err) {
			continue
		}
		if err != nil {
			return err
		}
		if err := e.kube.DeleteByLabel(ctx, gvr, t.ns, sel); err != nil {
			return err
		}
	}
	for _, a := range en.actions {
		if err := e.actions[a].Undo(ctx, name); err != nil {
			return fmt.Errorf("engine: %s undo %s: %w", name, a, err)
		}
	}
	return e.markers.Delete(ctx, name)
}

// Reverter reverts every scenario. It is handed out by Exclusive and is
// valid only inside it.
type Reverter interface {
	// RevertAll reverts every scenario as Revert does, active or not, and
	// announces step 0 for those that were active. It tries them all and
	// joins their errors.
	RevertAll(ctx context.Context) error
}

// Exclusive runs fn holding the mutation slot, so no step, rerun or revert
// interleaves with it; reset and end session run inside it. It waits for a
// running mutation until ctx ends. The slot is not reentrant: fn reverts
// through r and must not call Engine's own methods other than List.
func (e *Engine) Exclusive(ctx context.Context, fn func(r Reverter) error) error {
	select {
	case e.slot <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("engine: wait for the running step: %w", ctx.Err())
	}
	defer e.release()
	return fn(lockedEngine{e})
}

type lockedEngine struct{ e *Engine }

func (l lockedEngine) RevertAll(ctx context.Context) error {
	e := l.e
	steps, err := e.markers.Steps(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, en := range e.entries {
		if err := e.revert(ctx, en); err != nil {
			errs = append(errs, fmt.Errorf("engine: revert %s: %w", en.scenario.Name, err))
			continue
		}
		if steps[en.scenario.Name] != 0 {
			e.publishStep(ctx, en.scenario.Name, 0, RevertedLabel)
		}
	}
	return errors.Join(errs...)
}

func (e *Engine) publishStep(ctx context.Context, scenario string, step int, label string) {
	if e.steps != nil {
		e.steps.PublishStep(ctx, scenario, step, label)
	}
}
