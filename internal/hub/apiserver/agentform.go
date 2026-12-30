package apiserver

import (
	"context"
	"errors"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// agentForm is the form of the cluster's live binding: store.LinkFormDeployment
// or store.LinkFormTalosContainer, "" with none.
func agentForm(ctx context.Context, q store.Queries, clusterID string) (string, error) {
	b, err := q.GetCurrentLinkBinding(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	return b.Form, nil
}

// formMoveDetail is the words of the refusal of a move of form: of an agent
// in a Deployment, or of a cluster with no agent attached, whose form is not
// said.
func formMoveDetail(form string) string {
	if form == "" {
		return upgradetargets.FormMoveNoAgentDetail
	}
	return upgradetargets.FormMoveDetail
}

// containerForm says whether the cluster's live binding is of the agent that
// Talos runs. A cluster with no live binding, or with one of a Kubernetes
// Deployment, is not: an upgrade of Talos to the line of that form or later
// is refused for it (upgradetargets.FormMoves).
func containerForm(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	form, err := agentForm(ctx, q, clusterID)
	return form == store.LinkFormTalosContainer, err
}

// deploymentForm says whether the cluster's live binding is of the agent in
// a Kubernetes Deployment: false with no live binding, which has no agent to
// say anything of.
func deploymentForm(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	form, err := agentForm(ctx, q, clusterID)
	return form == store.LinkFormDeployment, err
}

// formMoveWord is the agent's word for a request refused for its form
// (upgrade.ReasonFormMove), which the hub says of a request it ends for the
// same cause before giving it.
const formMoveWord = "agentFormMove"
