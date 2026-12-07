//go:build manage

package main

import (
	"context"
	"log/slog"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/minosfleet/minosd/internal/agent/apigate"
	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/nodes"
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
// Events in the agent's namespace, which the manage mode's Role lets the
// agent create, and the gates' read of a control plane's API server, asked
// at its machine's address (readyz) once its Node is read as a control
// plane's on the rights of the manage mode's ClusterRole. It runs the
// apply requests the hub offers.
func newEngine(log *slog.Logger) (run.Applier, error) {
	// The gates' read of a control plane's API server, first, the same as
	// the upgrade engine's: a test holds the command to it.
	api, err := apiServerOf()
	if err != nil {
		return nil, err
	}
	events, err := apply.InClusterEvents()
	if err != nil {
		return nil, err
	}
	clients, err := kube.InCluster()
	if err != nil {
		return nil, err
	}
	client, err := nodes.InClusterClient()
	if err != nil {
		return nil, err
	}
	roles, err := nodes.NewRoles(client)
	if err != nil {
		return nil, err
	}
	requests, err := apply.NewRequests(engineConfig(events, func(ctx context.Context) error {
		// One authenticated request as the agent's account: its own Lease,
		// which its Role lets it read.
		_, err := clients.Leases.Get(ctx, kube.Lease, metav1.GetOptions{})
		return err
	}, api, roles, log))
	if err != nil {
		return nil, err
	}
	return requests, nil
}

// engineConfig is the apply engine's configuration as the command makes
// it, from what only a pod has: the Events, the Kubernetes API's answer,
// the read of a control plane's API server and the Nodes' roles
// (TestTheEngineAsksTheAPIServersThroughReadyz).
func engineConfig(events apply.Events, answers func(context.Context) error, api apigate.Reader, roles apply.Roles, log *slog.Logger) apply.Config {
	return apply.Config{
		Open: func(ctx context.Context) (apply.Talos, error) {
			return apply.OpenTalos(ctx, observe.MountedTalosConfig, "")
		},
		Events:     events,
		APIAnswers: answers,
		// A control plane's API server is asked at its machine's address
		// (readyz, the gates), after its Node is read as a control plane's.
		APIServer:   api,
		Roles:       roles,
		Log:         log,
		MaxMachines: run.MaxMachines,
	}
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
