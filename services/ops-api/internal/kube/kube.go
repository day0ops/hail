// Package kube is ops-api's view of the Kubernetes API: server-side apply
// and label-scoped list and delete over any kind, through a dynamic client.
package kube

import (
	"context"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/discovery/cached/memory"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/restmapper"
)

// FieldManager owns every field ops-api applies.
const FieldManager = "hail-ops-api"

// Resources ops-api addresses directly rather than through a manifest.
var (
	ConfigMaps  = schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}
	Pods        = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	Deployments = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	Gateways    = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}
)

// Client is the subset of the Kubernetes API the scenario engine and its
// actions use. Deletes ignore objects that are already gone.
type Client interface {
	// Apply server-side applies obj with force, as FieldManager. It
	// creates obj when absent.
	Apply(ctx context.Context, obj *unstructured.Unstructured) error
	// Update replaces an existing obj, conditional on its resourceVersion.
	// It returns a NotFound error when obj is gone and a Conflict error
	// when it changed since it was read; it never creates.
	Update(ctx context.Context, obj *unstructured.Unstructured) error
	// Get returns one object by name.
	Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error)
	// MergePatch applies a JSON merge patch (RFC 7386) to one object, or
	// to its subresource when one is named (e.g. "scale").
	MergePatch(ctx context.Context, gvr schema.GroupVersionResource, ns, name string, patch []byte, subresources ...string) error
	// Delete deletes one object by name.
	Delete(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) error
	// DeleteByLabel deletes every object of gvr in ns matching selector.
	DeleteByLabel(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) error
	// List returns the objects of gvr in ns matching selector.
	List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) ([]unstructured.Unstructured, error)
	// ResourceFor maps a kind to its resource.
	ResourceFor(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error)
}

// Dynamic is a Client over a client-go dynamic client.
type Dynamic struct {
	dyn    dynamic.Interface
	mapper *restmapper.DeferredDiscoveryRESTMapper
}

// NewInCluster builds a Dynamic from the pod's service account.
func NewInCluster() (*Dynamic, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, fmt.Errorf("kube: in-cluster config: %w", err)
	}
	// client-go's default 5 QPS throttles a revert-all sweep (a list per
	// kind and namespace for every scenario) to well over 10 s.
	cfg.QPS = 50
	cfg.Burst = 100
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("kube: dynamic client: %w", err)
	}
	disc, err := discovery.NewDiscoveryClientForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("kube: discovery client: %w", err)
	}
	return newDynamic(dyn, disc), nil
}

func newDynamic(dyn dynamic.Interface, disc discovery.DiscoveryInterface) *Dynamic {
	return &Dynamic{
		dyn:    dyn,
		mapper: restmapper.NewDeferredDiscoveryRESTMapper(memory.NewMemCacheClient(disc)),
	}
}

// ResourceFor maps gvk through discovery. A miss resets the cache and
// retries once, so CRDs installed after startup resolve.
func (d *Dynamic) ResourceFor(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
	m, err := d.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	if meta.IsNoMatchError(err) {
		d.mapper.Reset()
		m, err = d.mapper.RESTMapping(gvk.GroupKind(), gvk.Version)
	}
	if err != nil {
		return schema.GroupVersionResource{}, fmt.Errorf("kube: map %s: %w", gvk, err)
	}
	return m.Resource, nil
}

// Apply implements Client.
func (d *Dynamic) Apply(ctx context.Context, obj *unstructured.Unstructured) error {
	gvr, err := d.ResourceFor(obj.GroupVersionKind())
	if err != nil {
		return err
	}
	_, err = d.dyn.Resource(gvr).Namespace(obj.GetNamespace()).Apply(ctx, obj.GetName(), obj,
		metav1.ApplyOptions{FieldManager: FieldManager, Force: true})
	if err != nil {
		return fmt.Errorf("kube: apply %s %s/%s: %w", obj.GetKind(), obj.GetNamespace(), obj.GetName(), err)
	}
	return nil
}

// Update implements Client.
func (d *Dynamic) Update(ctx context.Context, obj *unstructured.Unstructured) error {
	gvr, err := d.ResourceFor(obj.GroupVersionKind())
	if err != nil {
		return err
	}
	_, err = d.dyn.Resource(gvr).Namespace(obj.GetNamespace()).Update(ctx, obj,
		metav1.UpdateOptions{FieldManager: FieldManager})
	if err != nil {
		return fmt.Errorf("kube: update %s %s/%s: %w", obj.GetKind(), obj.GetNamespace(), obj.GetName(), err)
	}
	return nil
}

// Get implements Client.
func (d *Dynamic) Get(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) (*unstructured.Unstructured, error) {
	obj, err := d.dyn.Resource(gvr).Namespace(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("kube: get %s %s/%s: %w", gvr.Resource, ns, name, err)
	}
	return obj, nil
}

// MergePatch implements Client.
func (d *Dynamic) MergePatch(ctx context.Context, gvr schema.GroupVersionResource, ns, name string, patch []byte, subresources ...string) error {
	_, err := d.dyn.Resource(gvr).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch,
		metav1.PatchOptions{FieldManager: FieldManager}, subresources...)
	if err != nil {
		return fmt.Errorf("kube: patch %s %s/%s: %w", gvr.Resource, ns, name, err)
	}
	return nil
}

// Delete implements Client.
func (d *Dynamic) Delete(ctx context.Context, gvr schema.GroupVersionResource, ns, name string) error {
	err := d.dyn.Resource(gvr).Namespace(ns).Delete(ctx, name, metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("kube: delete %s %s/%s: %w", gvr.Resource, ns, name, err)
	}
	return nil
}

// DeleteByLabel implements Client. It lists then deletes one by one, so it
// needs only the list and delete verbs.
func (d *Dynamic) DeleteByLabel(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) error {
	items, err := d.List(ctx, gvr, ns, selector)
	if err != nil {
		return err
	}
	for _, it := range items {
		if err := d.Delete(ctx, gvr, ns, it.GetName()); err != nil {
			return err
		}
	}
	return nil
}

// List implements Client.
func (d *Dynamic) List(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) ([]unstructured.Unstructured, error) {
	l, err := d.dyn.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("kube: list %s in %s (%s): %w", gvr.Resource, ns, selector, err)
	}
	return l.Items, nil
}
