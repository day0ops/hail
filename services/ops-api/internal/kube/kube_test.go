package kube

import (
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	fakediscovery "k8s.io/client-go/discovery/fake"
	clienttesting "k8s.io/client-go/testing"
)

var (
	coreV1 = &metav1.APIResourceList{
		GroupVersion: "v1",
		APIResources: []metav1.APIResource{{Name: "configmaps", Kind: "ConfigMap", Namespaced: true}},
	}
	istioV1 = &metav1.APIResourceList{
		GroupVersion: "networking.istio.io/v1",
		APIResources: []metav1.APIResource{{Name: "virtualservices", Kind: "VirtualService", Namespaced: true}},
	}
	virtualService = schema.GroupVersionKind{Group: "networking.istio.io", Version: "v1", Kind: "VirtualService"}
)

func TestResourceForMapsKnownKind(t *testing.T) {
	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{coreV1}}}
	d := newDynamic(nil, disc)
	got, err := d.ResourceFor(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"})
	if err != nil || got != ConfigMaps {
		t.Fatalf("ResourceFor(ConfigMap) = %v, %v; want %v", got, err, ConfigMaps)
	}
}

// A kind installed after the mapper cached discovery resolves on the next
// lookup, through the reset and retry.
func TestResourceForResetsOnNoMatch(t *testing.T) {
	fake := &clienttesting.Fake{Resources: []*metav1.APIResourceList{coreV1}}
	d := newDynamic(nil, &fakediscovery.FakeDiscovery{Fake: fake})
	if _, err := d.ResourceFor(schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}); err != nil {
		t.Fatalf("ResourceFor(ConfigMap): %v", err)
	}

	fake.Resources = append(fake.Resources, istioV1)
	got, err := d.ResourceFor(virtualService)
	if err != nil || got.Resource != "virtualservices" {
		t.Fatalf("ResourceFor(VirtualService) after install = %v, %v", got, err)
	}
}

func TestResourceForMissingKindIsNoMatch(t *testing.T) {
	disc := &fakediscovery.FakeDiscovery{Fake: &clienttesting.Fake{Resources: []*metav1.APIResourceList{coreV1}}}
	d := newDynamic(nil, disc)
	_, err := d.ResourceFor(virtualService)
	if !meta.IsNoMatchError(err) {
		t.Fatalf("ResourceFor(VirtualService) error = %v, want a NoMatch error", err)
	}
}
