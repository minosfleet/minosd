// Package kube is what the agent does with the Kubernetes API besides its
// digest key: it keeps its key and its certificate for the hub in one
// Secret, holds one Lease so that one pod reports at a time, and, when it
// is told to end, reads its own Deployment to learn whether it is going for
// good (going.go).
//
// The objects are made by the attach manifest. The agent reads them by
// their names, updates the Secret and the Lease, and has no call that
// creates, lists, watches, patches or deletes anything: the three
// interfaces below are all this package reaches of the API, and a test
// holds the requests it makes to them.
//
// No error of this package carries the message of the API server, which can
// quote an object: it names the class of the failure.
package kube

import (
	"context"
	"errors"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// What the attach manifest names. A test holds them against the manifest's
// own constants.
const (
	Namespace       = "minosd-system"
	LinkSecret      = "minosd-agent-link"
	DigestKeySecret = "minosd-agent-digest-key"
	Lease           = "minosd-agent"
	Deployment      = "minosd-agent"
)

// Timeout is the longest one request to the API server may take.
const Timeout = 30 * time.Second

// Secrets is the part of the API the agent uses for a Secret: read one,
// write one that exists. The typed client of client-go for the Secrets of
// one namespace fits it.
type Secrets interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*corev1.Secret, error)
	Update(ctx context.Context, secret *corev1.Secret, opts metav1.UpdateOptions) (*corev1.Secret, error)
}

// Leases is the part of the API the agent uses for its Lease.
type Leases interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*coordinationv1.Lease, error)
	Update(ctx context.Context, lease *coordinationv1.Lease, opts metav1.UpdateOptions) (*coordinationv1.Lease, error)
}

// Deployments is the part of the API the agent uses for its own
// Deployment: read it, nothing else.
type Deployments interface {
	Get(ctx context.Context, name string, opts metav1.GetOptions) (*appsv1.Deployment, error)
}

// Clients are the clients of the agent's namespace that InCluster returns.
type Clients struct {
	Secrets     Secrets
	Leases      Leases
	Deployments Deployments
}

// InCluster returns the clients for the Secrets, the Leases and the
// Deployments of the agent's namespace, with the service account of the pod
// this process runs in. The agent's Roles let that account get and update
// two Secrets and one Lease by name, get its own Deployment by name, and
// nothing else.
func InCluster() (Clients, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return Clients{}, errors.New("kube: this process does not run in a pod with a service account")
	}
	// An API server that does not answer must not hold the agent for ever.
	cfg.Timeout = Timeout
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return Clients{}, errors.New("kube: no Kubernetes client can be made from the pod's service account")
	}
	return Clients{Secrets: cs.CoreV1().Secrets(Namespace), Leases: cs.CoordinationV1().Leases(Namespace),
		Deployments: cs.AppsV1().Deployments(Namespace)}, nil
}

// reason is the class of an API error, never its message.
func reason(err error) string {
	if r := apierrors.ReasonForError(err); r != metav1.StatusReasonUnknown {
		return string(r)
	}
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "the request did not end in time"
	}
	return "the request failed"
}
