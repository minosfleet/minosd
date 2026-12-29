//go:build manage

package main

import (
	"context"
	"log/slog"
	"os"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/form/pod"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/nodes"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/readyz"
	"github.com/minosfleet/minosd/internal/agent/run"
)

// upgradesKubernetes: the manage build runs upgrade requests of kind
// kubernetes (package upgrade, kube.go).
const upgradesKubernetes = true

// upgradeSteps: the manage build runs upgrade requests in steps (package
// upgrade, steps.go).
const upgradeSteps = true

// buildKind names this build in the start line.
// The manage build runs apply requests through the paths that take the
// request's acknowledged warnings and what it was judged on: a signature that
// drifted would leave the run on the plain path, which takes neither.
var (
	_ run.BatchApplier    = (*apply.Requests)(nil)
	_ run.TakeoverApplier = (*apply.Requests)(nil)
)

const buildKind = "manage"

// newEngine is the engine as the command runs it: the Talos API through
// the credential the form gives, opened again for every machine step,
// Events in the agent's namespace, which the manage mode's Role lets the
// agent create, and the gates' read of a control plane's API server, asked
// at its machine's address (readyz) once its Node is read as a control
// plane's on the rights of the manage mode's ClusterRole. It runs the
// apply requests the hub offers. It is one call, held to that form by
// TestNewEngineIsTheTestedConfig, so that what reaches the engine is what
// engineConfig makes.
func newEngine(log *slog.Logger, namesExtra bool, memory *compare.Memory) (run.Applier, error) {
	return requestsOf(engineConfig(inClusterPod, log, namesExtra, memory))
}

// enginePod is what only a pod gives the engine: the Events recorder, the
// Kubernetes API's answer to the agent's own account, and the Nodes'
// roles.
type enginePod struct {
	events  apply.Events
	answers func(context.Context) error
	roles   apply.Roles
	taints  apply.TaintReader
	// key is the cluster's digest key, the collector's: a machine of a
	// request bound to a config import is checked against its read with it.
	key func(context.Context) (*observe.Key, error)
}

// inClusterPod is the enginePod of the pod this process runs in.
func inClusterPod() (enginePod, error) {
	events, err := apply.InClusterEvents()
	if err != nil {
		return enginePod{}, err
	}
	own, err := here.Open()
	if err != nil {
		return enginePod{}, err
	}
	leases, err := pod.LeasesOf(own)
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
	keys := own.DigestKey()
	return enginePod{events: events, roles: roles, taints: taintsOf(roles), key: keys.Key, answers: func(ctx context.Context) error {
		// One authenticated request as the agent's account: its own Lease,
		// which its Role lets it read.
		_, err := leases.Get(ctx, kube.Lease, metav1.GetOptions{})
		return err
	}}, nil
}

// taintsOf reads a Node's taints through r, as the apply engine takes
// them.
func taintsOf(r *nodes.Roles) apply.TaintReader {
	return func(ctx context.Context, addr string) (map[string][]apply.Taint, error) {
		in, err := r.Taints(ctx, addr)
		if err != nil {
			return nil, err
		}
		out := make(map[string][]apply.Taint, len(in))
		for k, ts := range in {
			for _, t := range ts {
				out[k] = append(out[k], apply.Taint{Value: t.Value, Effect: t.Effect})
			}
		}
		return out, nil
	}
}

// engineConfig is the apply engine's configuration as the command makes
// it: the gates' read of a control plane's API server first, the same as
// the upgrade engine's (apiServerOf), then what only a pod has
// (TestTheEngineAsksTheAPIServersThroughReadyz).
func engineConfig(pod func() (enginePod, error), log *slog.Logger, namesExtra bool, memory *compare.Memory) (apply.Config, error) {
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
			return apply.OpenTalos(ctx, here.Talos(), "", talosEndpoints, mountedNodes())
		},
		Events:     p.events,
		APIAnswers: p.answers,
		// A control plane's API server is asked at its machine's address
		// (readyz, the gates), after its Node is read as a control plane's.
		APIServer:   api,
		Roles:       p.roles,
		Taints:      p.taints,
		Key:         p.key,
		Memory:      memory,
		Dial:        readyz.Dial,
		Log:         log,
		MaxMachines: run.MaxMachines,
		NamesExtra:  namesExtra,
	}, nil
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
