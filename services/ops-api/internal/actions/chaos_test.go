package actions_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/services/ops-api/internal/actions"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
	"github.com/day0ops/hail/services/ops-api/internal/kube/kubetest"
	"github.com/day0ops/hail/services/ops-api/internal/marker"
)

// fakeToggle keeps each pod IP's chaos mode in memory.
type fakeToggle struct {
	mu    sync.Mutex
	modes map[string]string
	// refuse lists IPs whose SetMode fails.
	refuse map[string]bool
	// beforeMode, when set, runs at the start of every Mode call.
	beforeMode func()
}

func (f *fakeToggle) Mode(_ context.Context, ip string) (string, error) {
	if f.beforeMode != nil {
		f.beforeMode()
	}
	return f.mode(ip), nil
}

func (f *fakeToggle) SetMode(_ context.Context, ip, mode string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.refuse[ip] {
		return errors.New("refused")
	}
	f.modes[ip] = mode
	return nil
}

func (f *fakeToggle) mode(ip string) string {
	f.mu.Lock()
	defer f.mu.Unlock()
	if m := f.modes[ip]; m != "" {
		return m
	}
	return "off"
}

func matchingPod(name, ip string, ready bool) *unstructured.Unstructured {
	o := pod("app", name, "matching")
	o.SetLabels(map[string]string{"app": "matching", "version": "v1"})
	status := "False"
	if ready {
		status = "True"
	}
	o.Object["status"] = map[string]any{
		"podIP":      ip,
		"conditions": []any{map[string]any{"type": "Ready", "status": status}},
	}
	return o
}

func newChaos(c kube.Client) (*actions.Chaos, *fakeToggle) {
	t := &fakeToggle{modes: map[string]string{}}
	return &actions.Chaos{
		Client:    c,
		Markers:   marker.Store{Client: c, Namespace: "app"},
		Toggle:    t,
		Namespace: "app",
	}, t
}

// runStep runs a's Do the way the engine does: staged state is written
// with the step.
func runStep(t *testing.T, ch *actions.Chaos, a interface {
	Do(context.Context, string, scenarios.Step) error
}, step int) {
	t.Helper()
	ctx, staged := marker.WithStaging(context.Background())
	if err := a.Do(ctx, "resilience", scenarios.Step{}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	if err := ch.Markers.SetStep(context.Background(), "resilience", step, staged); err != nil {
		t.Fatalf("SetStep: %v", err)
	}
}

func chaosPod(t *testing.T, ch *actions.Chaos) string {
	t.Helper()
	data, err := ch.Markers.Data(context.Background(), "resilience")
	if err != nil {
		t.Fatalf("Data: %v", err)
	}
	return data[actions.ChaosPodKey]
}

func TestChaosOnStoresPodAndChaosOffClears(t *testing.T) {
	fake := kubetest.NewFake()
	fake.Put(matchingPod("matching-v1-b", "10.0.0.2", true))
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", false))
	fake.Put(matchingPod("matching-v1-c", "10.0.0.3", true))
	ch, toggle := newChaos(fake)

	runStep(t, ch, actions.ChaosOn{Chaos: ch}, 1)
	if got := chaosPod(t, ch); got != "matching-v1-b" {
		t.Fatalf("chaosPod = %q, want the first Ready pod matching-v1-b", got)
	}
	if toggle.mode("10.0.0.2") != "mixed" || toggle.mode("10.0.0.3") != "off" || toggle.mode("10.0.0.1") != "off" {
		t.Fatalf("modes = %v, want only matching-v1-b mixed", toggle.modes)
	}

	runStep(t, ch, actions.ChaosOff{Chaos: ch}, 2)
	if got := chaosPod(t, ch); got != "" {
		t.Fatalf("chaosPod after chaos-off = %q, want empty", got)
	}
	if toggle.mode("10.0.0.2") != "off" {
		t.Fatalf("modes = %v, want matching-v1-b off", toggle.modes)
	}
	// With no pod tracked, reconcile leaves chaos off.
	if err := ch.Reconcile(context.Background(), "resilience"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if toggle.mode("10.0.0.2") != "off" {
		t.Fatalf("reconcile re-broke matching-v1-b: %v", toggle.modes)
	}
}

func TestChaosReconcileMovesToLivePod(t *testing.T) {
	ctx := context.Background()
	fake := kubetest.NewFake()
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", true))
	fake.Put(matchingPod("matching-v1-b", "10.0.0.2", true))
	ch, toggle := newChaos(fake)
	runStep(t, ch, actions.ChaosOn{Chaos: ch}, 1)

	// A restarted pod comes back in off mode: reconcile re-breaks it.
	toggle.modes["10.0.0.1"] = "off"
	if err := ch.Reconcile(ctx, "resilience"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if toggle.mode("10.0.0.1") != "mixed" {
		t.Fatalf("modes = %v, want matching-v1-a mixed again", toggle.modes)
	}

	// The stored pod is gone: reconcile moves to the first Ready pod.
	if err := fake.Delete(ctx, kube.Pods, "app", "matching-v1-a"); err != nil {
		t.Fatal(err)
	}
	if err := ch.Reconcile(ctx, "resilience"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := chaosPod(t, ch); got != "matching-v1-b" {
		t.Fatalf("chaosPod = %q, want matching-v1-b", got)
	}
	if toggle.mode("10.0.0.2") != "mixed" {
		t.Fatalf("modes = %v, want matching-v1-b mixed", toggle.modes)
	}
}

func TestChaosUndoClearsEveryPod(t *testing.T) {
	fake := kubetest.NewFake()
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", true))
	fake.Put(matchingPod("matching-v1-b", "10.0.0.2", true))
	ch, toggle := newChaos(fake)
	runStep(t, ch, actions.ChaosOn{Chaos: ch}, 1)
	// A pod no marker tracks, e.g. broken by a reconcile that raced a
	// revert.
	toggle.modes["10.0.0.2"] = "mixed"

	if err := (actions.ChaosOn{Chaos: ch}).Undo(context.Background(), "resilience"); err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if toggle.mode("10.0.0.1") != "off" || toggle.mode("10.0.0.2") != "off" {
		t.Fatalf("modes = %v, want every pod off", toggle.modes)
	}
	if got := chaosPod(t, ch); got != "" {
		t.Fatalf("chaosPod after Undo = %q, want empty so reconcile stops", got)
	}
}

func TestChaosReconcileReleasesPodsWhenMarkerGone(t *testing.T) {
	ctx := context.Background()
	fake := kubetest.NewFake()
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", true))
	ch, toggle := newChaos(fake)
	if err := ch.Markers.SetStep(ctx, "resilience", 1, map[string]string{actions.ChaosPodKey: "matching-v1-gone"}); err != nil {
		t.Fatal(err)
	}
	if err := ch.Reconcile(ctx, "resilience"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if toggle.mode("10.0.0.1") != "mixed" {
		t.Fatalf("modes = %v, want matching-v1-a mixed", toggle.modes)
	}

	if err := ch.Markers.Delete(ctx, "resilience"); err != nil {
		t.Fatal(err)
	}
	if err := ch.Reconcile(ctx, "resilience"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if toggle.mode("10.0.0.1") != "off" {
		t.Fatalf("modes = %v, want the pod reconcile broke set off", toggle.modes)
	}
}

// revertingClient deletes every marker just before the first Update, as a
// revert landing between reconcile's read and its write would.
type revertingClient struct {
	*kubetest.Fake
	once sync.Once
}

func (r *revertingClient) Update(ctx context.Context, obj *unstructured.Unstructured) error {
	r.once.Do(func() {
		_ = r.DeleteByLabel(ctx, kube.ConfigMaps, "app", marker.LabelMarker+"=true")
	})
	return r.Fake.Update(ctx, obj)
}

func TestChaosReconcileReleasesPodOnErrNoMarker(t *testing.T) {
	ctx := context.Background()
	fake := &revertingClient{Fake: kubetest.NewFake()}
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", true))
	ch, toggle := newChaos(fake)
	if err := ch.Markers.SetStep(ctx, "resilience", 1, map[string]string{actions.ChaosPodKey: "matching-v1-gone"}); err != nil {
		t.Fatal(err)
	}
	if err := ch.Reconcile(ctx, "resilience"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if toggle.mode("10.0.0.1") != "off" {
		t.Fatalf("modes = %v, want the moved-to pod set back off", toggle.modes)
	}
	if data, _ := ch.Markers.Data(ctx, "resilience"); data != nil {
		t.Fatalf("reconcile recreated the marker: %v", data)
	}
}

// TestChaosUndoWinsOverConcurrentReconcile runs Undo while a reconcile
// pass is between reading the marker and checking the stored pod's mode:
// once Undo returns, no pod may be left in chaos.
func TestChaosUndoWinsOverConcurrentReconcile(t *testing.T) {
	ctx := context.Background()
	fake := kubetest.NewFake()
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", true))
	fake.Put(matchingPod("matching-v1-b", "10.0.0.2", true))
	ch, toggle := newChaos(fake)
	runStep(t, ch, actions.ChaosOn{Chaos: ch}, 1)

	var once sync.Once
	undone := make(chan error, 1)
	toggle.beforeMode = func() {
		once.Do(func() {
			go func() { undone <- (actions.ChaosOn{Chaos: ch}).Undo(ctx, "resilience") }()
			// Give Undo the chance to finish first if nothing holds it back.
			time.Sleep(100 * time.Millisecond)
		})
	}
	if err := ch.Reconcile(ctx, "resilience"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if err := <-undone; err != nil {
		t.Fatalf("Undo: %v", err)
	}
	if toggle.mode("10.0.0.1") != "off" || toggle.mode("10.0.0.2") != "off" {
		t.Fatalf("modes after Undo = %v, want every pod off", toggle.modes)
	}
}

// conflictingClient fails every conditional update, as a marker that keeps
// changing under the writer would.
type conflictingClient struct{ *kubetest.Fake }

func (conflictingClient) Update(context.Context, *unstructured.Unstructured) error {
	return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, "marker", errors.New("stale"))
}

func TestChaosUndoTurnsPodsOffWhenMarkerUpdateFails(t *testing.T) {
	fake := conflictingClient{kubetest.NewFake()}
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", true))
	ch, toggle := newChaos(fake)
	runStep(t, ch, actions.ChaosOn{Chaos: ch}, 1)

	err := (actions.ChaosOn{Chaos: ch}).Undo(context.Background(), "resilience")
	if !errors.Is(err, marker.ErrConflict) {
		t.Fatalf("Undo: got %v, want ErrConflict", err)
	}
	if toggle.mode("10.0.0.1") != "off" {
		t.Fatalf("modes = %v, want the pod off despite the marker error", toggle.modes)
	}
}

func TestChaosUndoClearsUnreadyPodsAndJoinsRefusals(t *testing.T) {
	fake := kubetest.NewFake()
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", true))
	fake.Put(matchingPod("matching-v1-b", "10.0.0.2", false))
	fake.Put(matchingPod("matching-v1-c", "10.0.0.3", true))
	ch, toggle := newChaos(fake)
	toggle.modes["10.0.0.2"] = "mixed"
	toggle.modes["10.0.0.3"] = "mixed"
	toggle.refuse = map[string]bool{"10.0.0.1": true}

	err := (actions.ChaosOn{Chaos: ch}).Undo(context.Background(), "resilience")
	if err == nil {
		t.Fatal("Undo: want the refused pod's error")
	}
	if toggle.mode("10.0.0.2") != "off" || toggle.mode("10.0.0.3") != "off" {
		t.Fatalf("modes = %v, want the unready and the reachable pod off", toggle.modes)
	}
}

func TestChaosReconcileKeepsUnreadyStoredPod(t *testing.T) {
	ctx := context.Background()
	fake := kubetest.NewFake()
	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", true))
	fake.Put(matchingPod("matching-v1-b", "10.0.0.2", true))
	ch, toggle := newChaos(fake)
	runStep(t, ch, actions.ChaosOn{Chaos: ch}, 1)

	fake.Put(matchingPod("matching-v1-a", "10.0.0.1", false))
	toggle.modes["10.0.0.1"] = "off"
	if err := ch.Reconcile(ctx, "resilience"); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	if got := chaosPod(t, ch); got != "matching-v1-a" {
		t.Fatalf("chaosPod = %q, want it kept on the unready but existing pod", got)
	}
	if toggle.mode("10.0.0.1") != "mixed" || toggle.mode("10.0.0.2") != "off" {
		t.Fatalf("modes = %v, want only matching-v1-a mixed", toggle.modes)
	}
}

func TestHTTPToggleGetsAndSetsMode(t *testing.T) {
	mode := "off"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chaos" {
			http.NotFound(w, r)
			return
		}
		if r.Method == http.MethodPost {
			var b struct{ Mode string }
			_ = json.NewDecoder(r.Body).Decode(&b)
			mode = b.Mode
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"mode": mode})
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	host, port, _ := net.SplitHostPort(u.Host)

	tg := actions.HTTPToggle{HTTP: srv.Client(), Port: port}
	ctx := context.Background()
	if err := tg.SetMode(ctx, host, "mixed"); err != nil {
		t.Fatalf("SetMode: %v", err)
	}
	got, err := tg.Mode(ctx, host)
	if err != nil || got != "mixed" {
		t.Fatalf("Mode = %q, %v, want mixed", got, err)
	}
}
