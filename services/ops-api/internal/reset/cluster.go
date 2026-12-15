package reset

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/services/ops-api/internal/kube"
)

// RestartedAtAnnotation is the pod template annotation Restart stamps, as
// kubectl rollout restart does with its own.
const RestartedAtAnnotation = "hail.demo/restartedAt"

// JetStream purges streams through a JetStream context.
type JetStream struct {
	JS jetstream.JetStream
}

// Purge implements Streams.
func (j JetStream) Purge(ctx context.Context, stream string) error {
	s, err := j.JS.Stream(ctx, stream)
	if err != nil {
		return fmt.Errorf("purge %s: %w", stream, err)
	}
	if err := s.Purge(ctx); err != nil {
		return fmt.Errorf("purge %s: %w", stream, err)
	}
	return nil
}

// KubeDeployments implements Deployments with merge patches: Scale on the
// scale subresource and Restart on the Deployment itself, matching the
// chart's ops-api Role.
type KubeDeployments struct {
	Client    kube.Client
	Namespace string
	// Poll is how often WaitAvailable checks; it defaults to 500 ms.
	Poll time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

// Replicas implements Deployments. An unset spec.replicas is 1, the API
// server's default.
func (d KubeDeployments) Replicas(ctx context.Context, name string) (int, error) {
	obj, err := d.Client.Get(ctx, kube.Deployments, d.Namespace, name)
	if err != nil {
		return 0, err
	}
	n, found, err := unstructured.NestedInt64(obj.Object, "spec", "replicas")
	if err != nil {
		return 0, fmt.Errorf("deployment %s: %w", name, err)
	}
	if !found {
		return 1, nil
	}
	return int(n), nil
}

// Scale implements Deployments.
func (d KubeDeployments) Scale(ctx context.Context, name string, replicas int) error {
	return d.patch(ctx, name, map[string]any{"spec": map[string]any{"replicas": replicas}}, "scale")
}

// Restart implements Deployments.
func (d KubeDeployments) Restart(ctx context.Context, name string) error {
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	return d.patch(ctx, name, map[string]any{"spec": map[string]any{"template": map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{
			RestartedAtAnnotation: now().UTC().Format(time.RFC3339Nano),
		}},
	}}})
}

func (d KubeDeployments) patch(ctx context.Context, name string, p map[string]any, subresources ...string) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return d.Client.MergePatch(ctx, kube.Deployments, d.Namespace, name, b, subresources...)
}

// WaitAvailable implements Deployments.
func (d KubeDeployments) WaitAvailable(ctx context.Context, names ...string) error {
	poll := d.Poll
	if poll <= 0 {
		poll = 500 * time.Millisecond
	}
	t := time.NewTicker(poll)
	defer t.Stop()
	pending := names
	for {
		var still []string
		for _, n := range pending {
			obj, err := d.Client.Get(ctx, kube.Deployments, d.Namespace, n)
			if err != nil {
				return err
			}
			if !rolledOut(obj) {
				still = append(still, n)
			}
		}
		if len(still) == 0 {
			return nil
		}
		pending = still
		select {
		case <-ctx.Done():
			return fmt.Errorf("waiting for %v: %w", pending, ctx.Err())
		case <-t.C:
		}
	}
}

// rolledOut is kubectl rollout status's test: the controller has seen the
// latest spec, every replica runs it, no old replica is left, and all are
// available.
func rolledOut(d *unstructured.Unstructured) bool {
	generation := d.GetGeneration()
	observed, _, _ := unstructured.NestedInt64(d.Object, "status", "observedGeneration")
	want, found, _ := unstructured.NestedInt64(d.Object, "spec", "replicas")
	if !found {
		want = 1
	}
	replicas, _, _ := unstructured.NestedInt64(d.Object, "status", "replicas")
	updated, _, _ := unstructured.NestedInt64(d.Object, "status", "updatedReplicas")
	available, _, _ := unstructured.NestedInt64(d.Object, "status", "availableReplicas")
	return observed >= generation && updated == want && replicas == want && available == want
}
