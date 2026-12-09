//go:build manage

package main

import (
	"context"
	"log/slog"
	"net"
	"os"
	"strconv"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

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
// apply requests the hub offers. It is one call, held to that form by
// TestNewEngineIsTheTestedConfig, so that what reaches the engine is what
// engineConfig makes.
func newEngine(log *slog.Logger) (run.Applier, error) {
	return requestsOf(engineConfig(inClusterPod, log))
}

// enginePod is what only a pod gives the engine: the Events recorder, the
// Kubernetes API's answer to the agent's own account, and the Nodes'
// roles.
type enginePod struct {
	events  apply.Events
	answers func(context.Context) error
	roles   apply.Roles
}

// inClusterPod is the enginePod of the pod this process runs in.
func inClusterPod() (enginePod, error) {
	events, err := apply.InClusterEvents()
	if err != nil {
		return enginePod{}, err
	}
	clients, err := kube.InCluster()
	if err != nil {
		return enginePod{}, err
	}
	client, err := nodes.InClusterClient()
	if err != nil {
		return enginePod{}, err
	}
	roles, err := nodes.NewRoles(client)
	if err != nil {
		return enginePod{}, err
	}
	return enginePod{events: events, roles: roles, answers: func(ctx context.Context) error {
		// One authenticated request as the agent's account: its own Lease,
		// which its Role lets it read.
		_, err := clients.Leases.Get(ctx, kube.Lease, metav1.GetOptions{})
		return err
	}}, nil
}

// engineConfig is the apply engine's configuration as the command makes
// it: the gates' read of a control plane's API server first, the same as
// the upgrade engine's (apiServerOf), then what only a pod has
// (TestTheEngineAsksTheAPIServersThroughReadyz).
func engineConfig(pod func() (enginePod, error), log *slog.Logger) (apply.Config, error) {
	api, err := apiServerOf()
	if err != nil {
		return apply.Config{}, err
	}
	p, err := pod()
	if err != nil {
		return apply.Config{}, err
	}
	return apply.Config{
		Open: func(ctx context.Context) (apply.Talos, error) {
			return apply.OpenTalos(ctx, observe.MountedTalosConfig, "", talosEndpoints)
		},
		Events:     p.events,
		APIAnswers: p.answers,
		// A control plane's API server is asked at its machine's address
		// (readyz, the gates), after its Node is read as a control plane's.
		APIServer:   api,
		Roles:       p.roles,
		Dial:        dialAndClose,
		Log:         log,
		MaxMachines: run.MaxMachines,
	}, nil
}

// dialAndClose opens a TCP connection to a machine's port and closes it at
// once: nothing is written to it (the engine's gate of a new connection).
func dialAndClose(ctx context.Context, addr string, port int) error {
	var d net.Dialer
	c, err := d.DialContext(ctx, "tcp", net.JoinHostPort(addr, strconv.Itoa(port)))
	if err != nil {
		return err
	}
	return c.Close()
}

// requestsOf is the engine of cfg, or err.
func requestsOf(cfg apply.Config, err error) (run.Applier, error) {
	if err != nil {
		return nil, err
	}
	requests, err := apply.NewRequests(cfg)
	if err != nil {
		return nil, err
	}
	return requests, nil
}

// newUpdater is the agent update as the command runs it, in the manage
// mode only: it reads the image of the agent's own pod for every Hello
// (named by the Downward API, listed on the right the manage mode's
// ClusterRole gives), and changes the image of its Deployment to the image
// of an update the hub offers, on the right the manage mode's Role gives,
// when the image's signature is this project's release of a higher version
// than this build's. The version is the one set at build time (-ldflags); a
// build without it takes no update (ownVersionUnknown).
func newUpdater() (run.Updater, error) {
	p, err := podFromEnv(os.Getenv)
	return apply.InClusterSelfUpdate(true, version, apply.OwnPod{Namespace: p.Namespace, Name: p.Name, UID: p.UID}, err)
}
