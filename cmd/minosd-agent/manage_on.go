//go:build manage

package main

import (
	"context"
	"log/slog"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/run"
)

// upgradesKubernetes: the manage build runs upgrade requests of kind
// kubernetes (package upgrade, kube.go).
const upgradesKubernetes = true

// upgradeSteps: the manage build runs upgrade requests in steps (package
// upgrade, steps.go).
const upgradeSteps = true

// buildKind names this build in the start line.
const buildKind = "manage"

// newEngine is the engine as the command runs it: the Talos API through
// the credential the cluster mounts, opened again for every machine step,
// and Events in the agent's namespace, which the manage mode's Role lets
// the agent create. It runs the apply requests the hub offers.
func newEngine(log *slog.Logger) (run.Applier, error) {
	events, err := apply.InClusterEvents()
	if err != nil {
		return nil, err
	}
	clients, err := kube.InCluster()
	if err != nil {
		return nil, err
	}
	requests, err := apply.NewRequests(apply.Config{
		Open: func(ctx context.Context) (apply.Talos, error) {
			return apply.OpenTalos(ctx, observe.MountedTalosConfig, "")
		},
		Events: events,
		// One authenticated request as the agent's account: its own Lease,
		// which its Role lets it read.
		APIAnswers: func(ctx context.Context) error {
			_, err := clients.Leases.Get(ctx, kube.Lease, metav1.GetOptions{})
			return err
		},
		Log:         log,
		MaxMachines: run.MaxMachines,
	})
	if err != nil {
		return nil, err
	}
	return requests, nil
}

// newUpdater is the agent update as the command runs it, in the manage
// mode only: it reads the agent's own image from its Deployment for every
// Hello, and changes it to the image of an update the hub offers, on the
// right the manage mode's Role gives, when the image's signature is this
// project's release of a higher version than this build's. The version is
// the one set at build time (-ldflags); a build without it takes no
// update (ownVersionUnknown).
func newUpdater() (run.Updater, error) {
	return apply.InClusterSelfUpdate(true, version)
}
