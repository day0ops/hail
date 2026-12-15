// Package marker reads and writes the per-scenario marker ConfigMap: the
// scenario's current step plus any state its actions keep (spec 7.1), so
// action-only steps survive an ops-api restart.
//
// Only the engine creates a marker, and it writes the step together with
// the action state staged during that step (Stage), so a marker never
// exists without a step. Writers outside a step, such as a reconcile loop,
// use Update, which never recreates a marker that revert deleted.
package marker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"strconv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
)

// LabelMarker tells a marker apart from the ConfigMaps a scenario's
// manifests create.
const LabelMarker = "hail.demo/marker"

// StepKey holds the current step in a marker's data. Only the engine
// writes it.
const StepKey = "step"

// StepUnknown is the step Steps reports for a marker without a valid step:
// the scenario is active in an unknown state and needs a revert.
const StepUnknown = -1

// Errors returned by Update and Stage.
var (
	ErrNoMarker   = errors.New("marker: scenario has no marker")
	ErrConflict   = errors.New("marker: marker changed since it was read")
	ErrNotStaging = errors.New("marker: no step in progress to stage state for")
	ErrReserved   = errors.New("marker: key is reserved for the engine")
)

// Store keeps markers in one namespace.
type Store struct {
	Client    kube.Client
	Namespace string
}

func selector(scenario string) string {
	return fmt.Sprintf("%s=%s,%s=true", scenarios.LabelScenario, scenario, LabelMarker)
}

// Steps returns the current step of every scenario that has a marker, or
// StepUnknown for a marker without a positive integer step.
func (s Store) Steps(ctx context.Context) (map[string]int, error) {
	items, err := s.Client.List(ctx, kube.ConfigMaps, s.Namespace, LabelMarker+"=true")
	if err != nil {
		return nil, err
	}
	steps := map[string]int{}
	for _, it := range items {
		name := it.GetLabels()[scenarios.LabelScenario]
		if name == "" {
			continue
		}
		raw, _, _ := unstructured.NestedString(it.Object, "data", StepKey)
		n, err := strconv.Atoi(raw)
		if err != nil || n < 1 {
			n = StepUnknown
		}
		steps[name] = n
	}
	return steps, nil
}

func (s Store) get(ctx context.Context, scenario string) (*unstructured.Unstructured, map[string]string, error) {
	items, err := s.Client.List(ctx, kube.ConfigMaps, s.Namespace, selector(scenario))
	if err != nil || len(items) == 0 {
		return nil, nil, err
	}
	data, _, err := unstructured.NestedStringMap(items[0].Object, "data")
	if err != nil {
		return nil, nil, fmt.Errorf("marker: %s data: %w", scenario, err)
	}
	if data == nil {
		data = map[string]string{}
	}
	return &items[0], data, nil
}

// Data returns scenario's marker data, or nil when it has no marker.
func (s Store) Data(ctx context.Context, scenario string) (map[string]string, error) {
	_, data, err := s.get(ctx, scenario)
	return data, err
}

// SetStep records step as scenario's current step in one write, together
// with staged action state, creating the marker if needed and keeping the
// other keys. Only the engine calls it, under its lock.
func (s Store) SetStep(ctx context.Context, scenario string, step int, staged map[string]string) error {
	data, err := s.Data(ctx, scenario)
	if err != nil {
		return err
	}
	if data == nil {
		data = map[string]string{}
	}
	maps.Copy(data, staged)
	data[StepKey] = strconv.Itoa(step)
	d := make(map[string]any, len(data))
	for k, v := range data {
		d[k] = v
	}
	return s.Client.Apply(ctx, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1",
		"kind":       "ConfigMap",
		"metadata": map[string]any{
			"name":      scenarios.MarkerName(scenario),
			"namespace": s.Namespace,
			"labels": map[string]any{
				scenarios.LabelScenario: scenario,
				LabelMarker:             "true",
			},
		},
		"data": d,
	}})
}

// Update changes an existing marker's data with fn, conditional on the
// marker not having changed since it was read. It returns ErrNoMarker when
// the marker is absent or was deleted meanwhile (a revert), and ErrConflict
// when another write got there first. fn must not change StepKey.
func (s Store) Update(ctx context.Context, scenario string, fn func(data map[string]string)) error {
	obj, data, err := s.get(ctx, scenario)
	if err != nil {
		return err
	}
	if obj == nil {
		return ErrNoMarker
	}
	step, hasStep := data[StepKey]
	fn(data)
	delete(data, StepKey)
	if hasStep {
		data[StepKey] = step
	}
	if err := unstructured.SetNestedStringMap(obj.Object, data, "data"); err != nil {
		return fmt.Errorf("marker: %s data: %w", scenario, err)
	}
	err = s.Client.Update(ctx, obj)
	switch {
	case apierrors.IsNotFound(err):
		return ErrNoMarker
	case apierrors.IsConflict(err):
		return ErrConflict
	}
	return err
}

// Delete removes scenario's marker.
func (s Store) Delete(ctx context.Context, scenario string) error {
	return s.Client.DeleteByLabel(ctx, kube.ConfigMaps, s.Namespace, selector(scenario))
}

type stagingKey struct{}

// WithStaging returns a context an action's Do can Stage state into, and
// the map the staged values land in. The engine writes them with the step.
func WithStaging(ctx context.Context) (context.Context, map[string]string) {
	staged := map[string]string{}
	return context.WithValue(ctx, stagingKey{}, staged), staged
}

// Stage records action state for the step in progress. It fails outside a
// step (ErrNotStaging) and for StepKey (ErrReserved).
func Stage(ctx context.Context, key, value string) error {
	staged, ok := ctx.Value(stagingKey{}).(map[string]string)
	if !ok {
		return ErrNotStaging
	}
	if key == StepKey {
		return ErrReserved
	}
	staged[key] = value
	return nil
}
