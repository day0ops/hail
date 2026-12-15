package actions

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"slices"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
	"github.com/day0ops/hail/services/ops-api/internal/marker"
)

// Chaos modes ops-api sets on matching's admin toggle.
const (
	modeMixed = "mixed"
	modeOff   = "off"
)

// ChaosPodKey holds the pod chaos-on broke in the scenario's marker.
const ChaosPodKey = "chaosPod"

// reconcileInterval is how often Chaos.Run re-checks the broken pod.
const reconcileInterval = 10 * time.Second

// chaosSelector picks the pods chaos breaks: matching v1, the version the
// matching Service selects.
const chaosSelector = "app=matching,version=v1"

// Toggle reads and sets the chaos mode on one matching pod's admin port.
type Toggle interface {
	Mode(ctx context.Context, podIP string) (string, error)
	SetMode(ctx context.Context, podIP, mode string) error
}

// HTTPToggle is a Toggle over matching's admin API, GET and POST /chaos on
// the pod IP.
type HTTPToggle struct {
	HTTP *http.Client
	// Port is the admin port, "9090" in the chart.
	Port string
}

type chaosBody struct {
	Mode string `json:"mode"`
}

func (t HTTPToggle) url(podIP string) string {
	return "http://" + net.JoinHostPort(podIP, t.Port) + "/chaos"
}

// Mode implements Toggle.
func (t HTTPToggle) Mode(ctx context.Context, podIP string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, t.url(podIP), nil)
	if err != nil {
		return "", err
	}
	resp, err := t.HTTP.Do(req)
	if err != nil {
		return "", fmt.Errorf("chaos: get mode on %s: %w", podIP, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("chaos: get mode on %s: status %d", podIP, resp.StatusCode)
	}
	var b chaosBody
	if err := json.NewDecoder(resp.Body).Decode(&b); err != nil {
		return "", fmt.Errorf("chaos: decode mode from %s: %w", podIP, err)
	}
	return b.Mode, nil
}

// SetMode implements Toggle.
func (t HTTPToggle) SetMode(ctx context.Context, podIP, mode string) error {
	body, err := json.Marshal(chaosBody{Mode: mode})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.url(podIP), bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := t.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("chaos: set %s on %s: %w", mode, podIP, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("chaos: set %s on %s: status %d", mode, podIP, resp.StatusCode)
	}
	return nil
}

// Chaos breaks one matching v1 replica for the resilience scenario and
// keeps it broken: chaos-on sets mixed mode on the first Ready pod by name
// and records it in the marker, and Run puts it back if the pod is reset or
// replaced. Share one *Chaos between ChaosOn, ChaosOff and Run.
type Chaos struct {
	Client  kube.Client
	Markers marker.Store
	Toggle  Toggle
	// Namespace is the app namespace.
	Namespace string

	// mu serializes the actions and reconcile passes, so a pass that read
	// the marker before a revert cannot re-break a pod the revert cleared.
	mu sync.Mutex
	// toggled holds the pod IPs Run set mixed on, keyed by pod name, so
	// it can clear them if the scenario reverts under it.
	toggled map[string]string
}

type chaosPod struct {
	name, ip string
	ready    bool
}

// pods returns the existing matching v1 pods with an IP, by name. ready is
// false for a pod that is not Ready or is terminating.
func (c *Chaos) pods(ctx context.Context) ([]chaosPod, error) {
	items, err := c.Client.List(ctx, kube.Pods, c.Namespace, chaosSelector)
	if err != nil {
		return nil, err
	}
	var out []chaosPod
	for _, it := range items {
		ip, _, _ := unstructured.NestedString(it.Object, "status", "podIP")
		if ip == "" {
			continue
		}
		ready := it.GetDeletionTimestamp() == nil && podReady(it)
		out = append(out, chaosPod{name: it.GetName(), ip: ip, ready: ready})
	}
	slices.SortFunc(out, func(a, b chaosPod) int { return cmp.Compare(a.name, b.name) })
	return out, nil
}

func podReady(p unstructured.Unstructured) bool {
	conds, _, _ := unstructured.NestedSlice(p.Object, "status", "conditions")
	for _, c := range conds {
		m, ok := c.(map[string]any)
		if ok && m["type"] == "Ready" {
			return m["status"] == "True"
		}
	}
	return false
}

// firstReady returns the first Ready pod by name.
func firstReady(pods []chaosPod) (chaosPod, bool) {
	i := slices.IndexFunc(pods, func(p chaosPod) bool { return p.ready })
	if i < 0 {
		return chaosPod{}, false
	}
	return pods[i], true
}

// on breaks the first Ready pod and returns its name.
func (c *Chaos) on(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	pods, err := c.pods(ctx)
	if err != nil {
		return "", err
	}
	p, ok := firstReady(pods)
	if !ok {
		return "", errors.New("chaos: no Ready matching-v1 pod")
	}
	if err := c.Toggle.SetMode(ctx, p.ip, modeMixed); err != nil {
		return "", err
	}
	return p.name, nil
}

// clear stops tracking scenario's pod, then sets off on every existing pod,
// even when the marker update failed: the marker records which pod is
// broken, but a pod can be left in chaos that no marker tracks.
func (c *Chaos) clear(ctx context.Context, scenario string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	var errs []error
	var err error
	for range 3 {
		err = c.Markers.Update(ctx, scenario, func(d map[string]string) { delete(d, ChaosPodKey) })
		if !errors.Is(err, marker.ErrConflict) {
			break
		}
	}
	if err != nil && !errors.Is(err, marker.ErrNoMarker) {
		errs = append(errs, err)
	}
	pods, err := c.pods(ctx)
	if err != nil {
		return errors.Join(append(errs, err)...)
	}
	for _, p := range pods {
		errs = append(errs, c.Toggle.SetMode(ctx, p.ip, modeOff))
	}
	return errors.Join(errs...)
}

// ChaosOn is the chaos-on action.
type ChaosOn struct{ *Chaos }

// Do sets mixed mode on the first Ready matching v1 pod by name and stages
// it as the scenario's chaosPod.
func (a ChaosOn) Do(ctx context.Context, _ string, _ scenarios.Step) error {
	name, err := a.on(ctx)
	if err != nil {
		return err
	}
	return marker.Stage(ctx, ChaosPodKey, name)
}

// Undo sets off on every matching v1 pod.
func (a ChaosOn) Undo(ctx context.Context, scenario string) error {
	return a.clear(ctx, scenario)
}

// ChaosOff is the chaos-off action, the step form of chaos-on's Undo.
type ChaosOff struct{ *Chaos }

// Do sets off on every matching v1 pod and stops Run tracking the
// scenario's pod.
func (a ChaosOff) Do(ctx context.Context, scenario string, _ scenarios.Step) error {
	if err := marker.Stage(ctx, ChaosPodKey, ""); err != nil {
		return err
	}
	return a.clear(ctx, scenario)
}

// Undo does nothing: chaos is already off.
func (ChaosOff) Undo(context.Context, string) error { return nil }

// Run reconciles each scenario every reconcileInterval until ctx is
// done.
func (c *Chaos) Run(ctx context.Context, scenarioNames []string) {
	t := time.NewTicker(reconcileInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		for _, s := range scenarioNames {
			if err := c.Reconcile(ctx, s); err != nil {
				log.Printf("ops-api: chaos reconcile %s: %v", s, err)
			}
		}
	}
}

// Reconcile keeps scenario's chaosPod in mixed mode: it re-sets the mode
// when the pod reports another, and breaks the first Ready pod instead once
// the stored one no longer exists, recording it with a conditional marker
// update. Without a marker or a chaosPod, it sets off on every pod it broke.
func (c *Chaos) Reconcile(ctx context.Context, scenario string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	data, err := c.Markers.Data(ctx, scenario)
	if err != nil {
		return err
	}
	stored := data[ChaosPodKey]
	if stored == "" {
		return c.releaseToggled(ctx)
	}
	pods, err := c.pods(ctx)
	if err != nil {
		return err
	}
	if i := slices.IndexFunc(pods, func(p chaosPod) bool { return p.name == stored }); i >= 0 {
		p := pods[i]
		mode, err := c.Toggle.Mode(ctx, p.ip)
		if err != nil || mode == modeMixed {
			return err
		}
		return c.setMixed(ctx, p)
	}
	p, ok := firstReady(pods)
	if !ok {
		return errors.New("chaos: no Ready matching-v1 pod to move to")
	}
	if err := c.setMixed(ctx, p); err != nil {
		return err
	}
	err = c.Markers.Update(ctx, scenario, func(d map[string]string) { d[ChaosPodKey] = p.name })
	if errors.Is(err, marker.ErrNoMarker) {
		return c.releaseToggled(ctx)
	}
	return err
}

// setMixed breaks p and remembers it. c.mu must be held.
func (c *Chaos) setMixed(ctx context.Context, p chaosPod) error {
	if c.toggled == nil {
		c.toggled = map[string]string{}
	}
	c.toggled[p.name] = p.ip
	return c.Toggle.SetMode(ctx, p.ip, modeMixed)
}

// releaseToggled sets off on every pod Run broke that still exists, keeping
// those that refused for the next pass. c.mu must be held.
func (c *Chaos) releaseToggled(ctx context.Context) error {
	if len(c.toggled) == 0 {
		return nil
	}
	pods, err := c.pods(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for name, ip := range c.toggled {
		if !slices.ContainsFunc(pods, func(p chaosPod) bool { return p.name == name && p.ip == ip }) {
			delete(c.toggled, name)
			continue
		}
		if err := c.Toggle.SetMode(ctx, ip, modeOff); err != nil {
			errs = append(errs, err)
			continue
		}
		delete(c.toggled, name)
	}
	return errors.Join(errs...)
}
