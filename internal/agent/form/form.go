// Package form names what the agent takes from where it runs: the way to
// the Talos API, its readers of Kubernetes, the cluster's CA certificates,
// the name of its process, and, once opened, where it keeps its identity
// for the hub and its digest key, and whether it is being removed.
//
// The observe build's command takes these from its form and makes none of
// them itself (TestTheObserveCommandTakesItsSurroundingsFromTheForm). The
// manage build's own clients of Kubernetes (Events, the Nodes, the
// manifests sync, the API servers' read, the agent update, the own pod)
// are not here yet; nor is the Lease, the pod's way to have one process
// report at a time (pod.LeasesOf).
//
// Two forms: a pod of the agent's Deployment (package pod), and a
// container that Talos runs (package talos), whose reads of the machines
// and enrolment are not built yet. The
// forms are held by TestTheFormsMakeNoWriteCall (internal/agent/observe):
// the observe mode's lists, and every name they use of kube and the link
// client on a list of its own; the identity's Save is called by the link
// client alone.
package form

import (
	"context"
	"errors"
	"io/fs"
	"os"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Form is where the agent runs. Its methods make what they return on each
// call and keep nothing.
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

// Own is what the agent keeps of its own where it runs. Each Open gives
// one; its Identity and DigestKey are the same store at every call, which
// remembers what it last read.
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

// The forms, as --form names them.
const (
	// Pod is a pod of the agent's Deployment, on Talos 1.13 and 1.14.
	Pod = "pod"
	// Talos is a container that Talos itself runs on a control plane, on
	// Talos 1.15 and later.
	Talos = "talos"
)

// ServiceAccountToken is where Kubernetes puts a pod's service account
// token. Check asks only whether something is there; nothing reads it.
const ServiceAccountToken = "/var/run/secrets/kubernetes.io/serviceaccount/token"

// lstat is the system's, as Check asks it; a test replaces it.
var lstat = os.Lstat

// Check says whether the agent may run as the form named where it is: a
// pod has its service account token mounted, a container Talos runs has
// none. When it cannot tell, it refuses.
func Check(name string) error {
	_, err := lstat(ServiceAccountToken)
	mounted := err == nil
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return errors.New("form: whether a service account token is mounted cannot be told, so the form " + name + " is not taken")
	}
	switch {
	case name == Pod && !mounted:
		return errors.New("form: --form=pod and no service account token is mounted: this is not a pod of the agent's Deployment")
	case name == Talos && mounted:
		return errors.New("form: --form=talos and a service account token is mounted: this is a pod, not a container that Talos runs")
	case name != Pod && name != Talos:
		return errors.New("form: --form must be pod or talos")
	}
	return nil
}
