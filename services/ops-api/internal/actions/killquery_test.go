package actions_test

import (
	"context"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/services/ops-api/internal/actions"
	"github.com/day0ops/hail/services/ops-api/internal/kube/kubetest"
)

func pod(ns, name, app string) *unstructured.Unstructured {
	o := &unstructured.Unstructured{}
	o.SetAPIVersion("v1")
	o.SetKind("Pod")
	o.SetNamespace(ns)
	o.SetName(name)
	o.SetLabels(map[string]string{"app": app})
	return o
}

func TestKillQueryServiceDeletesOnlyQueryPodsInAppNamespace(t *testing.T) {
	fake := kubetest.NewFake()
	fake.Put(pod("app", "query-service-a", "query-service"))
	fake.Put(pod("app", "query-service-b", "query-service"))
	fake.Put(pod("app", "trip-service-a", "trip-service"))
	fake.Put(pod("other", "query-service-c", "query-service"))

	a := actions.KillQueryService{Client: fake, Namespace: "app"}
	if err := a.Do(context.Background(), "replay", scenarios.Step{}); err != nil {
		t.Fatalf("Do: %v", err)
	}
	var left []string
	for _, o := range fake.All("") {
		left = append(left, o.GetNamespace()+"/"+o.GetName())
	}
	if len(left) != 2 || left[0] != "app/trip-service-a" || left[1] != "other/query-service-c" {
		t.Fatalf("remaining pods: got %v", left)
	}
	if err := a.Undo(context.Background(), "replay"); err != nil {
		t.Fatalf("Undo: %v", err)
	}
}
