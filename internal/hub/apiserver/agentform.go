package apiserver

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/store"
)

// containerForm says whether the cluster's live bindings are of the agent
// that Talos runs. A cluster with no live binding, or with one of a
// Kubernetes Deployment, is not: an upgrade of Talos to the line of that form
// or later is refused for it (upgradetargets.FormMoves).
func containerForm(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	b, err := q.GetCurrentLinkBinding(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return b.Form == store.LinkFormTalosContainer, nil
}

// deploymentForm says whether the cluster's live binding is of the agent in
// a Kubernetes Deployment: false with no live binding, which has no agent to
// say anything of.
func deploymentForm(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	b, err := q.GetCurrentLinkBinding(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return b.Form == store.LinkFormDeployment, nil
}
