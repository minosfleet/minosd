package nodes

import (
	"context"
	"errors"
	"net/netip"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// What runs upgrade requests needs before the agent says that it does: its
// own pod named (the drain never evicts it, and the engine's own machine is
// the one it runs on), and the rights of the manage mode's ClusterRole, as
// the API server answers them now. Without either the agent says nothing
// of upgrade requests, and the hub gives it none.

// The classes of what is missing.
var (
	ErrNoOwnPod    = errors.New("nodes: the agent's container does not name its own pod (MINOSD_POD_NAME, MINOSD_POD_NAMESPACE, MINOSD_POD_UID): a Deployment of an earlier release; switch the manage mode on again")
	ErrNoRight     = errors.New("nodes: the agent's account lacks a right of the manage mode's ClusterRole minosd-agent-manage (nodes list and patch, pods list, pods/eviction create): switch the manage mode on again")
	ErrRightUnread = errors.New("nodes: whether the agent's account has the rights of the manage mode's ClusterRole could not be read")
	ErrOwnAddress  = errors.New("nodes: the address of the node the agent's pod runs on could not be read")
)

// InClusterClient is a client of the Kubernetes API as the pod's service
// account, every request bounded in time.
func InClusterClient() (kubernetes.Interface, error) {
	cfg, err := rest.InClusterConfig()
	if err != nil {
		return nil, errors.New("nodes: this process does not run in a pod with a service account")
	}
	cfg.Timeout = requestTimeout
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, errors.New("nodes: no Kubernetes client can be made from the pod's service account")
	}
	return cs, nil
}

// requestTimeout bounds one request to the API server.
const requestTimeout = 30 * time.Second

// Rights are the rights the drain and the cordon use, cluster-wide, as the
// manage mode's ClusterRole grants them (internal/attach/templates,
// manage.yaml.tmpl); a test holds the two lists equal.
var Rights = []authorizationv1.ResourceAttributes{
	{Verb: "list", Resource: "nodes"},
	{Verb: "patch", Resource: "nodes"},
	{Verb: "list", Resource: "pods"},
	{Verb: "create", Resource: "pods", Subresource: "eviction"},
}

// HoldRights are the rights a held drain uses, cluster-wide, beside Rights:
// reading the disruption budgets that hold a pod, and deleting the pods a
// person picked past them. An agent whose account lacks one ends a held
// drain drainBlocked and says nothing of holds.
var HoldRights = []authorizationv1.ResourceAttributes{
	{Verb: "list", Group: "policy", Resource: "poddisruptionbudgets"},
	{Verb: "delete", Resource: "pods"},
}

// PinnedRights are the rights the reading of pinned pods uses, cluster-wide,
// beside Rights: listing PersistentVolumes and PersistentVolumeClaims. An
// agent whose account lacks one says the reading was refused
// (ErrVolumesForbidden) and drains without naming pinned pods.
var PinnedRights = []authorizationv1.ResourceAttributes{
	{Verb: "list", Resource: "persistentvolumes"},
	{Verb: "list", Resource: "persistentvolumeclaims"},
}

// Allowed asks the API server, by a SelfSubjectAccessReview of each of
// Rights, whether the agent's account has them now: nil when it has every
// one; ErrNoRight when one is denied or the API server refuses the
// question (a settled no); ErrRightUnread when an answer did not come or
// cannot be read (a timeout, a 5xx, the network), which is asked again.
// Every authenticated account may ask this of itself.
func Allowed(ctx context.Context, client kubernetes.Interface) error {
	return AllowedOf(ctx, client, Rights)
}

// AllowedOf is Allowed of the rights named.
func AllowedOf(ctx context.Context, client kubernetes.Interface, rights []authorizationv1.ResourceAttributes) error {
	if client == nil {
		return ErrRightUnread
	}
	for _, r := range rights {
		attrs := r
		review, err := client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx,
			&authorizationv1.SelfSubjectAccessReview{Spec: authorizationv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &attrs}},
			metav1.CreateOptions{})
		switch {
		case err != nil && refusal(err):
			// The API server refused the question: a settled no.
			return ErrNoRight
		case err != nil || review == nil:
			return ErrRightUnread
		case review.Status.Denied || !review.Status.Allowed:
			return ErrNoRight
		}
	}
	return nil
}

// refusal says whether an error of the API server is its refusal of the
// request (a status of the 4xx class but a timeout or too many requests),
// rather than a request that got no answer (5xx, a timeout, the network).
func refusal(err error) bool {
	var st apierrors.APIStatus
	if !errors.As(err, &st) {
		return false
	}
	code := st.Status().Code
	return code >= 400 && code < 500 && code != 408 && code != 429
}

// OwnAddress is the address of the node the agent's pod runs on, as the
// pod's status gives it (status.hostIP): read from the pod found under its
// namespace and name, with its UID.
func OwnAddress(ctx context.Context, client kubernetes.Interface, own Pod) (string, error) {
	if client == nil || own.Namespace == "" || own.Name == "" || own.UID == "" {
		return "", ErrOwnAddress
	}
	list, err := client.CoreV1().Pods(own.Namespace).List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + own.Name})
	if err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			return "", ErrNoRight
		}
		return "", ErrOwnAddress
	}
	for _, p := range list.Items {
		if p.Namespace != own.Namespace || p.Name != own.Name || string(p.UID) != own.UID {
			continue
		}
		a, err := netip.ParseAddr(p.Status.HostIP)
		if err != nil || a.Zone() != "" {
			return "", ErrOwnAddress
		}
		return a.Unmap().String(), nil
	}
	return "", ErrOwnPodNotFound
}
