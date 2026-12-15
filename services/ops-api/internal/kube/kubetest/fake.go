// Package kubetest provides an in-memory kube.Client for tests.
package kubetest

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Fake stores objects in memory, keyed by resource, namespace and name, and
// bumps a resourceVersion on every write. ResourceFor maps a kind to its
// lowercased plural with an "s" suffix.
type Fake struct {
	// ApplyDelay, when set, sleeps inside every Apply to widen race
	// windows.
	ApplyDelay time.Duration
	// Missing lists kinds ResourceFor reports as not installed.
	Missing []string

	mu      sync.Mutex
	version int
	objects map[string]*unstructured.Unstructured
}

// NewFake returns an empty Fake.
func NewFake() *Fake {
	return &Fake{objects: map[string]*unstructured.Unstructured{}}
}

func key(gvr schema.GroupVersionResource, ns, name string) string {
	return gvr.String() + "|" + ns + "|" + name
}

// ResourceFor implements kube.Client.
func (f *Fake) ResourceFor(gvk schema.GroupVersionKind) (schema.GroupVersionResource, error) {
	if gvk.Kind == "" {
		return schema.GroupVersionResource{}, fmt.Errorf("kubetest: no kind in %s", gvk)
	}
	for _, k := range f.Missing {
		if k == gvk.Kind {
			return schema.GroupVersionResource{}, &meta.NoKindMatchError{GroupKind: gvk.GroupKind(), SearchedVersions: []string{gvk.Version}}
		}
	}
	return gvk.GroupVersion().WithResource(strings.ToLower(gvk.Kind) + "s"), nil
}

// store writes a copy of obj with the next resourceVersion. f.mu must be
// held.
func (f *Fake) store(k string, obj *unstructured.Unstructured) {
	f.version++
	c := obj.DeepCopy()
	c.SetResourceVersion(strconv.Itoa(f.version))
	f.objects[k] = c
}

// Apply implements kube.Client by storing a copy of obj.
func (f *Fake) Apply(_ context.Context, obj *unstructured.Unstructured) error {
	gvr, err := f.ResourceFor(obj.GroupVersionKind())
	if err != nil {
		return err
	}
	if f.ApplyDelay > 0 {
		time.Sleep(f.ApplyDelay)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.store(key(gvr, obj.GetNamespace(), obj.GetName()), obj)
	return nil
}

// Update implements kube.Client.
func (f *Fake) Update(_ context.Context, obj *unstructured.Unstructured) error {
	gvr, err := f.ResourceFor(obj.GroupVersionKind())
	if err != nil {
		return err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	k := key(gvr, obj.GetNamespace(), obj.GetName())
	cur, ok := f.objects[k]
	gr := gvr.GroupResource()
	switch {
	case !ok:
		return apierrors.NewNotFound(gr, obj.GetName())
	case cur.GetResourceVersion() != obj.GetResourceVersion():
		return apierrors.NewConflict(gr, obj.GetName(), fmt.Errorf("resourceVersion %s is stale", obj.GetResourceVersion()))
	}
	f.store(k, obj)
	return nil
}

// Delete implements kube.Client.
func (f *Fake) Delete(_ context.Context, gvr schema.GroupVersionResource, ns, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	delete(f.objects, key(gvr, ns, name))
	return nil
}

// DeleteByLabel implements kube.Client.
func (f *Fake) DeleteByLabel(ctx context.Context, gvr schema.GroupVersionResource, ns, selector string) error {
	items, err := f.List(ctx, gvr, ns, selector)
	if err != nil {
		return err
	}
	for _, it := range items {
		_ = f.Delete(ctx, gvr, ns, it.GetName())
	}
	return nil
}

// List implements kube.Client, returning copies sorted by name.
func (f *Fake) List(_ context.Context, gvr schema.GroupVersionResource, ns, selector string) ([]unstructured.Unstructured, error) {
	sel, err := labels.Parse(selector)
	if err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	prefix := key(gvr, ns, "")
	var out []unstructured.Unstructured
	for k, o := range f.objects {
		if strings.HasPrefix(k, prefix) && sel.Matches(labels.Set(o.GetLabels())) {
			out = append(out, *o.DeepCopy())
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].GetName() < out[j].GetName() })
	return out, nil
}

// Put stores obj directly, as if applied by hand with kubectl.
func (f *Fake) Put(obj *unstructured.Unstructured) {
	if err := f.Apply(context.Background(), obj); err != nil {
		panic(err)
	}
}

// All returns every stored object whose labels match selector, sorted by
// kind, namespace and name.
func (f *Fake) All(selector string) []*unstructured.Unstructured {
	sel, err := labels.Parse(selector)
	if err != nil {
		panic(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []*unstructured.Unstructured
	for _, o := range f.objects {
		if sel.Matches(labels.Set(o.GetLabels())) {
			out = append(out, o.DeepCopy())
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.GetKind()+a.GetNamespace()+a.GetName() < b.GetKind()+b.GetNamespace()+b.GetName()
	})
	return out
}
