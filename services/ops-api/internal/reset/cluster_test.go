package reset_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/services/ops-api/internal/kube"
	"github.com/day0ops/hail/services/ops-api/internal/kube/kubetest"
	"github.com/day0ops/hail/services/ops-api/internal/reset"
)

func deployment(name string, replicas int64) *unstructured.Unstructured {
	d := &unstructured.Unstructured{}
	d.SetAPIVersion("apps/v1")
	d.SetKind("Deployment")
	d.SetNamespace("app")
	d.SetName(name)
	d.SetGeneration(1)
	_ = unstructured.SetNestedField(d.Object, replicas, "spec", "replicas")
	_ = unstructured.SetNestedField(d.Object, map[string]any{"app": name}, "spec", "template", "metadata", "labels")
	return d
}

// setStatus reports d as rolled out at its generation with n replicas.
func setStatus(t *testing.T, fake *kubetest.Fake, name string, observed, replicas, updated, available int64) {
	t.Helper()
	d, err := fake.Get(context.Background(), kube.Deployments, "app", name)
	if err != nil {
		t.Fatal(err)
	}
	d.Object["status"] = map[string]any{
		"observedGeneration": observed,
		"replicas":           replicas,
		"updatedReplicas":    updated,
		"availableReplicas":  available,
	}
	fake.Put(d)
}

func TestScaleAndRestartPatchDeployment(t *testing.T) {
	fake := kubetest.NewFake()
	fake.Put(deployment("driver-simulator", 2))
	fake.Put(deployment("dispatch", 1))
	at := time.Date(2026, 12, 16, 9, 30, 0, 0, time.UTC)
	d := reset.KubeDeployments{Client: fake, Namespace: "app", Now: func() time.Time { return at }}
	ctx := context.Background()

	if n, err := d.Replicas(ctx, "driver-simulator"); err != nil || n != 2 {
		t.Fatalf("Replicas = %d, %v; want 2", n, err)
	}
	if err := d.Scale(ctx, "driver-simulator", 0); err != nil {
		t.Fatalf("Scale: %v", err)
	}
	if err := d.Restart(ctx, "dispatch"); err != nil {
		t.Fatalf("Restart: %v", err)
	}
	if n, err := d.Replicas(ctx, "driver-simulator"); err != nil || n != 0 {
		t.Errorf("replicas after Scale = %d, %v; want 0", n, err)
	}
	got, err := fake.Get(ctx, kube.Deployments, "app", "dispatch")
	if err != nil {
		t.Fatal(err)
	}
	ann, _, _ := unstructured.NestedStringMap(got.Object, "spec", "template", "metadata", "annotations")
	if ann[reset.RestartedAtAnnotation] != "2026-12-16T09:30:00Z" {
		t.Errorf("template annotations = %v", ann)
	}
	if lbl, _, _ := unstructured.NestedStringMap(got.Object, "spec", "template", "metadata", "labels"); lbl["app"] != "dispatch" {
		t.Errorf("patch dropped template labels: %v", lbl)
	}
	if err := d.Scale(ctx, "missing", 1); err == nil {
		t.Error("Scale of a missing Deployment: want an error")
	}
	if _, err := d.Replicas(ctx, "missing"); err == nil {
		t.Error("Replicas of a missing Deployment: want an error")
	}
	// Scale goes through the scale subresource, Restart through the
	// Deployment: the Role grants template patches on fewer Deployments.
	if !slices.Equal(fake.Subresources, []string{"driver-simulator/scale"}) {
		t.Errorf("subresource patches = %v, want [driver-simulator/scale]", fake.Subresources)
	}
}

func TestWaitAvailableWaitsForRollout(t *testing.T) {
	fake := kubetest.NewFake()
	fake.Put(deployment("a", 2))
	fake.Put(deployment("b", 1))
	d := reset.KubeDeployments{Client: fake, Namespace: "app", Poll: 5 * time.Millisecond}
	// a: old generation observed; b: rolled out.
	setStatus(t, fake, "a", 0, 2, 2, 2)
	setStatus(t, fake, "b", 1, 1, 1, 1)

	done := make(chan error, 1)
	go func() { done <- d.WaitAvailable(context.Background(), "a", "b") }()
	for _, st := range [][4]int64{
		{1, 3, 1, 2}, // surge: an old replica still runs
		{1, 2, 2, 1}, // not all available
	} {
		setStatus(t, fake, "a", st[0], st[1], st[2], st[3])
		select {
		case err := <-done:
			t.Fatalf("WaitAvailable returned at status %v: %v", st, err)
		case <-time.After(30 * time.Millisecond):
		}
	}
	setStatus(t, fake, "a", 1, 2, 2, 2)
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("WaitAvailable: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("WaitAvailable did not return once rolled out")
	}
}

func TestWaitAvailableStopsAtDeadline(t *testing.T) {
	fake := kubetest.NewFake()
	fake.Put(deployment("a", 1))
	d := reset.KubeDeployments{Client: fake, Namespace: "app", Poll: 5 * time.Millisecond}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	if err := d.WaitAvailable(ctx, "a"); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("WaitAvailable = %v, want DeadlineExceeded", err)
	}
}
