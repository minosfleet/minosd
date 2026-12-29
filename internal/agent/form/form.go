// Package form names what the agent takes from where it runs: the way to
// the Talos API, its readers of Kubernetes, the cluster's CA certificates,
// the name of its process, and, once opened, where it keeps its identity
// for the hub and its digest key, and whether it is being removed. The
// rest of the agent reaches its surroundings through these and through
// nothing else.
//
// One form is built: a pod of the agent's Deployment (package pod). Each
// form is held to reads by the observe mode's no-write test: an interface
// here declares no method that changes anything, and the identity's Save
// is called by the link client alone.
package form

import (
	"context"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Form is where the agent runs. Its methods make what they return on each
// call and keep nothing; the agent asks each once, except where a reader
// is made again for every use.
type Form interface {
	// Talos is the talosconfig file the agent's Talos clients are made
	// from.
	Talos() string
	// Workloads is the reader of kube-system's Deployments and DaemonSets,
	// as Tables.
	Workloads() (observe.SystemWorkloads, error)
	// Nodes is the lister of the cluster's Nodes, asked only when Talos
	// discovery does not name every control plane.
	Nodes() (observe.NodeLister, error)
	// ClusterCA is the digest of each of the cluster's CA certificates,
	// none when they cannot be read: the name of the agent's cluster.
	ClusterCA() []string
	// Self names this process to the other processes of the agent, and no
	// two processes the same.
	Self() (string, error)
	// Open is what the agent keeps of its own where it runs.
	Open() (Own, error)
}

// Own is what the agent keeps of its own where it runs, opened once.
type Own interface {
	// Identity is where the agent's key and certificate for the hub are
	// kept.
	Identity() Identity
	// DigestKey gives the cluster's key of the agent's digests.
	DigestKey() observe.KeyStore
	// Going reports whether the agent is being removed for good, not
	// restarted: asked only when the process is told to end.
	Going(ctx context.Context) (bool, error)
}

// Identity keeps the agent's identity for the hub, and says before a join
// token is spent whether it can.
type Identity interface {
	linkclient.IdentityStore
	Writable(ctx context.Context) error
}
