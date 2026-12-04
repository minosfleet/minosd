// Package nodes is the Kubernetes side of the upgrade engine's machine
// step: it cordons a machine's node, drains it by eviction, uncordons it,
// and reads whether it is Ready. It implements upgrade.Nodes, in the manage
// build of the agent only, on the rights of the manage mode's ClusterRole:
// nodes get, list and patch; pods list; pods/eviction create. Nothing more.
//
// A machine's node is the one Node whose InternalIP addresses hold the
// machine's address (the node IP Talos gives the kubelet): no node, or more
// than one, is a refusal, never a guess.
//
// Cordon and uncordon change one field, spec.unschedulable, as "kubectl
// cordon" does, by a merge patch that carries the resourceVersion the
// decision was read at, so that a node someone else cordoned meanwhile is
// never taken for the run's own. No annotation is written: Talos's own
// cordon marks (talos.dev/cordoned, talos.dev/client-cordoned) are Talos's.
//
// The drain follows "kubectl drain --ignore-daemonsets
// --delete-emptydir-data" without --force: it evicts through the policy/v1
// Eviction API, so every PodDisruptionBudget holds, and never deletes a pod
// itself. It leaves the pods a drain leaves (DaemonSet pods, mirror pods of
// static pods) and the agent's own pod, named by its namespace and name:
// draining the agent's machine ends the agent with the machine's reboot,
// not before. A pod that no controller would make again (no controller and
// not finished) refuses the drain before anything is evicted, as kubectl
// does without --force. A refused eviction (429, a disruption budget) is
// asked again every Retry; a pod already gone counts as gone. When the
// drain does not end in its time, the answer is upgrade.ErrDrainTimeout and
// the node stays cordoned.
//
// No error of this package carries the text of the API server, which can
// quote an object: each names a class.
package nodes

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/netip"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// Pod names one pod: the agent's own.
type Pod struct {
	Namespace, Name string
}

// Config is what New needs.
type Config struct {
	// Client reaches the Kubernetes API as the agent's service account.
	Client kubernetes.Interface
	// Own is the agent's own pod, which the drain never evicts.
	Own Pod
	Log *slog.Logger

	// Seams for tests; zero means the defaults.
	Retry      time.Duration // between two rounds of evictions
	Sleep      func(ctx context.Context, d time.Duration) error
	PatchTries int // a cordon or an uncordon read and patched again on a conflict
}

// The defaults.
const (
	// DefaultRetry is kubectl's own wait between two evictions a budget
	// refused.
	DefaultRetry      = 5 * time.Second
	DefaultPatchTries = 3
)

// Nodes is the implementation of upgrade.Nodes.
type Nodes struct {
	cfg Config
}

var _ upgrade.Nodes = (*Nodes)(nil)

// The classes of this package's errors.
var (
	ErrNoClient         = errors.New("nodes: no Kubernetes client")
	ErrOwnPodUnknown    = errors.New("nodes: the agent's own pod is not named: no drain could be sure to leave it")
	ErrBadAddress       = errors.New("nodes: the machine's address is not an IP address")
	ErrNoNode           = errors.New("nodes: no node of the cluster has the machine's address")
	ErrTwoNodes         = errors.New("nodes: more than one node of the cluster has the machine's address")
	ErrRead             = errors.New("nodes: the Kubernetes API did not answer a read")
	ErrPatch            = errors.New("nodes: the Kubernetes API refused the change of the node")
	ErrChangedMeanwhile = errors.New("nodes: the node kept changing while it was being cordoned or uncordoned")
	ErrNotCordoned      = errors.New("nodes: the node is not cordoned: it is not drained")
	ErrNoTimeout        = errors.New("nodes: a drain without a time bound")
	ErrUnreplicated     = errors.New("nodes: a pod on the node has no controller that would make it again: it is not evicted, and the drain does not go on")
	ErrEvict            = errors.New("nodes: the Kubernetes API refused an eviction for another reason than a disruption budget")
)

// New returns the Nodes of the config. It refuses a config that does not
// name the agent's own pod.
func New(cfg Config) (*Nodes, error) {
	if cfg.Client == nil {
		return nil, ErrNoClient
	}
	if cfg.Own.Namespace == "" || cfg.Own.Name == "" {
		return nil, ErrOwnPodUnknown
	}
	if cfg.Log == nil {
		cfg.Log = slog.New(slog.DiscardHandler)
	}
	if cfg.Retry <= 0 {
		cfg.Retry = DefaultRetry
	}
	if cfg.PatchTries <= 0 {
		cfg.PatchTries = DefaultPatchTries
	}
	if cfg.Sleep == nil {
		cfg.Sleep = sleep
	}
	return &Nodes{cfg: cfg}, nil
}

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// node returns the one node whose InternalIP addresses hold the machine's
// address.
func (n *Nodes) node(ctx context.Context, m upgrade.Machine) (*corev1.Node, error) {
	want, err := netip.ParseAddr(m.Address)
	if err != nil {
		return nil, ErrBadAddress
	}
	want = want.Unmap()
	list, err := n.cfg.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, readError(ctx, err)
	}
	var found *corev1.Node
	for i := range list.Items {
		for _, a := range list.Items[i].Status.Addresses {
			if a.Type != corev1.NodeInternalIP {
				continue
			}
			if got, err := netip.ParseAddr(a.Address); err == nil && got.Unmap() == want {
				if found != nil && found != &list.Items[i] {
					return nil, ErrTwoNodes
				}
				found = &list.Items[i]
			}
		}
	}
	if found == nil {
		return nil, ErrNoNode
	}
	return found, nil
}

// readError keeps the class of a failed read: the context's own end, or
// ErrRead.
func readError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return ErrRead
}

// setUnschedulable sets the node's spec.unschedulable to to, unless it is
// so already: was is what it was when the change was decided. The patch
// carries the resourceVersion of that read: a node changed in between is
// read again.
func (n *Nodes) setUnschedulable(ctx context.Context, m upgrade.Machine, to bool) (was bool, err error) {
	for range n.cfg.PatchTries {
		node, err := n.node(ctx, m)
		if err != nil {
			return false, err
		}
		if node.Spec.Unschedulable == to {
			return to, nil
		}
		patch, err := unschedulablePatch(node.ResourceVersion, to)
		if err != nil {
			return false, ErrPatch
		}
		_, err = n.cfg.Client.CoreV1().Nodes().Patch(ctx, node.Name, types.MergePatchType, patch, metav1.PatchOptions{})
		switch {
		case err == nil:
			return !to, nil
		case apierrors.IsConflict(err):
			continue
		case ctx.Err() != nil:
			return false, ctx.Err()
		default:
			return false, ErrPatch
		}
	}
	return false, ErrChangedMeanwhile
}

// unschedulablePatch is the merge patch of spec.unschedulable, with the
// resourceVersion as its precondition.
func unschedulablePatch(resourceVersion string, to bool) ([]byte, error) {
	if resourceVersion == "" {
		// Without it the patch would change a node read at any time.
		return nil, ErrPatch
	}
	type spec struct {
		Unschedulable bool `json:"unschedulable"`
	}
	type meta struct {
		ResourceVersion string `json:"resourceVersion"`
	}
	return json.Marshal(struct {
		Metadata meta `json:"metadata"`
		Spec     spec `json:"spec"`
	}{meta{resourceVersion}, spec{to}})
}

// Cordon marks the machine's node unschedulable; already says that it was
// unschedulable before, and then nothing is changed.
func (n *Nodes) Cordon(ctx context.Context, m upgrade.Machine) (already bool, err error) {
	return n.setUnschedulable(ctx, m, true)
}

// Uncordon makes the machine's node schedulable again. The engine asks it
// only of a node its run cordoned.
func (n *Nodes) Uncordon(ctx context.Context, m upgrade.Machine) error {
	_, err := n.setUnschedulable(ctx, m, false)
	return err
}

// Ready says whether the machine's node has the condition Ready True.
func (n *Nodes) Ready(ctx context.Context, m upgrade.Machine) (bool, error) {
	node, err := n.node(ctx, m)
	if err != nil {
		return false, err
	}
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			return c.Status == corev1.ConditionTrue, nil
		}
	}
	return false, nil
}

// Drain evicts the pods of the machine's node, a round every Retry, until
// none of those the drain takes is left, for at most timeout. The node must
// be cordoned already.
func (n *Nodes) Drain(ctx context.Context, m upgrade.Machine, timeout time.Duration) error {
	if timeout <= 0 {
		return ErrNoTimeout
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	end := func(err error) error {
		switch {
		case ctx.Err() != nil:
			return ctx.Err()
		case dctx.Err() != nil:
			return upgrade.ErrDrainTimeout
		}
		return err
	}
	node, err := n.node(dctx, m)
	if err != nil {
		return end(err)
	}
	if !node.Spec.Unschedulable {
		return ErrNotCordoned
	}
	for round := 1; ; round++ {
		left, blocked, err := n.round(dctx, node.Name)
		if err != nil {
			return end(err)
		}
		if left == 0 {
			n.cfg.Log.Info("nodes: the node is drained", "rounds", round)
			return nil
		}
		n.cfg.Log.Info("nodes: pods still on the node", "left", left, "refusedByABudget", blocked, "round", round)
		if err := n.cfg.Sleep(dctx, n.cfg.Retry); err != nil {
			return end(err)
		}
	}
}

// round lists the node's pods, evicts those the drain takes that are not
// being deleted yet, and returns how many it takes are still on the node
// (being deleted, or just asked to go) and how many evictions a budget
// refused.
func (n *Nodes) round(ctx context.Context, node string) (left, blocked int, err error) {
	list, err := n.cfg.Client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + node})
	if err != nil {
		return 0, 0, readError(ctx, err)
	}
	var take []*corev1.Pod
	for i := range list.Items {
		p := &list.Items[i]
		// The field selector is the server's; the node is checked again
		// here all the same.
		if p.Spec.NodeName != node {
			continue
		}
		switch n.kind(p) {
		case leave:
			continue
		case unreplicated:
			return 0, 0, ErrUnreplicated
		}
		take = append(take, p)
	}
	for _, p := range take {
		left++
		if p.DeletionTimestamp != nil {
			continue
		}
		switch err := n.evict(ctx, p); {
		case err == nil:
		case errors.Is(err, errBudget):
			blocked++
		case errors.Is(err, errGone):
			left--
		default:
			return 0, 0, err
		}
	}
	return left, blocked, nil
}

type podKind int

const (
	evictable podKind = iota
	leave
	unreplicated
)

// mirrorAnnotation marks the mirror pod of a static pod: the kubelet's, not
// the API's, and not evicted.
const mirrorAnnotation = "kubernetes.io/config.mirror"

// kind says what the drain does with a pod.
func (n *Nodes) kind(p *corev1.Pod) podKind {
	// The agent's own pod, by its namespace and name only: a label could
	// be on any pod.
	if p.Namespace == n.cfg.Own.Namespace && p.Name == n.cfg.Own.Name {
		return leave
	}
	if _, ok := p.Annotations[mirrorAnnotation]; ok {
		return leave
	}
	c := metav1.GetControllerOf(p)
	if c != nil && c.Kind == "DaemonSet" && groupOf(c.APIVersion) == "apps" {
		return leave
	}
	// A finished pod is evicted whatever made it: nothing of it runs.
	if p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed {
		return evictable
	}
	if c == nil {
		return unreplicated
	}
	return evictable
}

func groupOf(apiVersion string) string {
	for i := 0; i < len(apiVersion); i++ {
		if apiVersion[i] == '/' {
			return apiVersion[:i]
		}
	}
	return ""
}

var (
	errBudget = errors.New("nodes: an eviction a disruption budget refused")
	errGone   = errors.New("nodes: the pod is gone")
)

// evict asks the API to evict the pod, by its UID: a pod made again under
// the same name is not the one listed, and is not evicted by this request.
func (n *Nodes) evict(ctx context.Context, p *corev1.Pod) error {
	uid := p.UID
	err := n.cfg.Client.PolicyV1().Evictions(p.Namespace).Evict(ctx, &policyv1.Eviction{
		ObjectMeta:    metav1.ObjectMeta{Namespace: p.Namespace, Name: p.Name},
		DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
	})
	switch {
	case err == nil:
		return nil
	case apierrors.IsTooManyRequests(err):
		return errBudget
	case apierrors.IsNotFound(err), apierrors.IsConflict(err):
		// Gone, or the name now belongs to another pod: the one listed is
		// gone.
		return errGone
	case apierrors.IsForbidden(err) && apierrors.HasStatusCause(err, corev1.NamespaceTerminatingCause):
		// Its namespace is being deleted: the pod goes with it.
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	}
	return ErrEvict
}
