// Package actions implements the scenario step actions ops-api runs
// beyond applying manifests.
package actions

import (
	"context"

	"github.com/day0ops/hail/deploy/scenarios"
	"github.com/day0ops/hail/services/ops-api/internal/kube"
)

// KillQueryService deletes every query-service pod so the read model
// replays from the event store when its Deployment recreates them (the
// replay scenario).
type KillQueryService struct {
	Client kube.Client
	// Namespace is the app namespace.
	Namespace string
}

// Do deletes the pods labeled app=query-service.
func (k KillQueryService) Do(ctx context.Context, _ string, _ scenarios.Step) error {
	return k.Client.DeleteByLabel(ctx, kube.Pods, k.Namespace, "app=query-service")
}

// Undo does nothing: the Deployment has already replaced the pods.
func (KillQueryService) Undo(context.Context, string) error { return nil }
