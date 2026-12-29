// Package pod is the agent's form in a pod of its Deployment: the Talos
// credential the cluster mounts and renews, the pod's service account for
// Kubernetes, the CA certificates in the pod's file, and, in the agent's
// namespace, its Secret for the hub, its digest key Secret, its Lease and
// its Deployment, each by the name the attach manifest gives it.
//
// It calls no API itself: it puts together what packages kube, observe
// and clusterca make, as the command did before it.
package pod

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"os"

	"github.com/minosfleet/minosd/internal/agent/form"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/clusterca"
)

// Form is the pod. It holds nothing.
type Form struct{}

var _ form.Form = Form{}

// Talos is the credential the cluster mounts into the pod and renews.
func (Form) Talos() string { return observe.MountedTalosConfig }

// Workloads reads kube-system's workloads with the pod's service account.
func (Form) Workloads() (observe.SystemWorkloads, error) { return observe.InClusterSystemWorkloads() }

// Nodes lists the Nodes with the pod's service account.
func (Form) Nodes() (observe.NodeLister, error) { return observe.InClusterNodes() }

// ClusterCA is the digests of the CA certificates in the pod's file.
func (Form) ClusterCA() []string { return clusterca.OfPod() }

// hostname and random are the system's, as Self reads them.
var (
	hostname = os.Hostname
	random   = rand.Read
)

// Self is the pod's name and a random part.
func (Form) Self() (string, error) {
	host, err := hostname()
	if err != nil || host == "" {
		host = "minosd-agent"
	}
	var b [8]byte
	if _, err := random(b[:]); err != nil {
		return "", errors.New("no random bytes from the system")
	}
	return host + "_" + hex.EncodeToString(b[:]), nil
}

// Open makes the clients of the agent's namespace with the pod's service
// account, and the two stores on them, new on each call.
func (Form) Open() (form.Own, error) {
	clients, err := kube.InCluster()
	if err != nil {
		return nil, err
	}
	return ownOn(clients), nil
}

// ownOn is the Own of clients.
func ownOn(clients kube.Clients) *Own {
	return &Own{clients: clients,
		identity: &kube.IdentityStore{Client: clients.Secrets, Name: kube.LinkSecret},
		key:      &observe.SecretKeyStore{Client: clients.Secrets, Name: kube.DigestKeySecret}}
}

// Own is the agent's namespace, as the pod's service account reaches it.
type Own struct {
	clients  kube.Clients
	identity *kube.IdentityStore
	key      *observe.SecretKeyStore
}

// Identity is the agent's Secret for the hub: the one store of this Own.
func (o *Own) Identity() form.Identity { return o.identity }

// DigestKey is the agent's digest key Secret: the one store of this Own.
func (o *Own) DigestKey() observe.KeyStore { return o.key }

// Going reads the agent's own Deployment.
func (o *Own) Going(ctx context.Context) (bool, error) {
	return kube.Going(ctx, o.clients.Deployments)
}

// ErrNoLease is LeasesOf's answer for what another form opened.
var ErrNoLease = errors.New("pod: the agent's Lease is kept only by a pod of its Deployment")

// LeasesOf is the client of the agent's Lease of what Form.Open made: the
// pod's way to have one process report at a time. Another form has
// none, and is refused.
func LeasesOf(own form.Own) (kube.Leases, error) {
	o, ok := own.(*Own)
	if !ok || o == nil || o.clients.Leases == nil {
		return nil, ErrNoLease
	}
	return o.clients.Leases, nil
}
