// Package nodes is the Kubernetes side of the upgrade engine's machine
// step: it cordons a machine's node, drains it by eviction, uncordons it,
// and reads whether it is Ready. It implements upgrade.Nodes, in the manage
// build of the agent only, on the rights of the manage mode's ClusterRole:
// nodes list and patch; pods list; pods/eviction create. Nothing more.
// Roles is its read of a control plane's role for the gates of both
// engines, the apply engine's included (nodes list only).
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
// itself. The pods it evicts are those of its first listing, by UID: a pod
// that lands on the node later (a replacement that tolerates the cordon) is
// not evicted. It leaves the pods a drain leaves (DaemonSet pods of apps,
// mirror pods of static pods) and the agent's own pod, named by its
// namespace, name and UID from the Downward API and found in the cluster
// before anything is evicted: draining the agent's machine ends the agent
// with the machine's reboot, not before. A pod that no controller would
// make again (no controller and not finished) refuses the drain before
// anything is evicted, as kubectl does without --force. A refused eviction
// (429, a disruption budget) is asked again every Retry; a pod counts as
// gone only when a later listing no longer holds its UID, whatever an
// eviction answered. When the drain does not end in its time while an
// eviction is refused by a budget, the answer is upgrade.ErrDrainTimeout;
// otherwise ErrDrainStalled. A listing that fails is tried again within the
// time.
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
	"regexp"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// Pod names one pod: the agent's own, as the Downward API gives it to the
// pod (metadata.namespace, metadata.name, metadata.uid).
type Pod struct {
	Namespace, Name, UID string
}

// The environment of the manage agent's container that carries its own pod
// (internal/attach/templates/deployment.tmpl, from the Downward API).
const (
	EnvPodName      = "MINOSD_POD_NAME"
	EnvPodNamespace = "MINOSD_POD_NAMESPACE"
	EnvPodUID       = "MINOSD_POD_UID"
)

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
	ErrNodeUID          = errors.New("nodes: the node has no UID of the form Kubernetes gives, or none was named: it is not changed")
	ErrNotCordoned      = errors.New("nodes: the node is not cordoned: it is not drained")
	ErrNoTimeout        = errors.New("nodes: a drain without a time bound")
	ErrUnreplicated     = errors.New("nodes: a pod on the node has no controller that would make it again: it is not evicted, and the drain does not go on")
	ErrEvict            = errors.New("nodes: the Kubernetes API refused an eviction for another reason than a disruption budget")
	ErrOwnPodNotFound   = errors.New("nodes: the agent's own pod is not in the cluster under its name and UID: no drain could be sure to leave it")
	// ErrDrainStalled is a drain that did not end in its time for another
	// reason than a disruption budget: the API did not answer, or pods
	// asked to go did not go. It is not upgrade.ErrDrainTimeout, which says
	// that a budget held the drain.
	ErrDrainStalled = errors.New("nodes: the drain did not end in its time, and no disruption budget held it")
	// ErrForbidden is a listing the API refused for want of the right:
	// no retry gives it.
	ErrForbidden = errors.New("nodes: the Kubernetes API refused the listing of pods: the agent's account lacks the right")
)

// New returns the Nodes of the config. It refuses a config that does not
// name the agent's own pod.
func New(cfg Config) (*Nodes, error) {
	if cfg.Client == nil {
		return nil, ErrNoClient
	}
	if cfg.Own.Namespace == "" || cfg.Own.Name == "" || cfg.Own.UID == "" {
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
	return nodeAt(ctx, n.cfg.Client, m.Address)
}

// nodeAt returns the one node whose InternalIP addresses hold addr.
func nodeAt(ctx context.Context, client kubernetes.Interface, addr string) (*corev1.Node, error) {
	want, err := netip.ParseAddr(addr)
	if err != nil {
		return nil, ErrBadAddress
	}
	want = want.Unmap()
	list, err := client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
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

// nodeUID is the form of the UID Kubernetes gives a Node.
var nodeUID = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// setUnschedulable sets the node's spec.unschedulable to to, unless it is
// so already: was is what it was when the change was decided, uid the UID
// of the Node it read. With want, only a Node of that UID is changed:
// upgrade.ErrNodeReplaced for another, unless the call uncordons and
// that other Node is schedulable already. A Node whose UID is not of the form
// Kubernetes gives is not changed (ErrNodeUID): nothing could tell it
// apart later. The patch carries the resourceVersion and the UID of that
// read: a node changed in between is read again.
func (n *Nodes) setUnschedulable(ctx context.Context, m upgrade.Machine, to bool, want string) (was bool, uid string, err error) {
	for range n.cfg.PatchTries {
		node, err := n.node(ctx, m)
		if err != nil {
			return false, "", err
		}
		uid := string(node.UID)
		switch {
		case !nodeUID.MatchString(uid):
			return false, "", ErrNodeUID
		case want != "" && uid != want && !to && !node.Spec.Unschedulable:
			// A Node registered again and schedulable: nothing to give back.
			return false, uid, nil
		case want != "" && uid != want:
			return false, "", upgrade.ErrNodeReplaced
		}
		if node.Spec.Unschedulable == to {
			return to, uid, nil
		}
		patch, err := unschedulablePatch(node.ResourceVersion, uid, to)
		if err != nil {
			return false, "", ErrPatch
		}
		_, err = n.cfg.Client.CoreV1().Nodes().Patch(ctx, node.Name, types.MergePatchType, patch, metav1.PatchOptions{})
		switch {
		case err == nil:
			return !to, uid, nil
		case apierrors.IsConflict(err):
			continue
		case ctx.Err() != nil:
			return false, "", ctx.Err()
		default:
			return false, "", ErrPatch
		}
	}
	return false, "", ErrChangedMeanwhile
}

// unschedulablePatch is the merge patch of spec.unschedulable, with the
// resourceVersion as its precondition, and the UID of the Node read: the
// API server refuses to change an object's UID, so a patch that reached
// another Node of the same name would be refused too.
func unschedulablePatch(resourceVersion, uid string, to bool) ([]byte, error) {
	if resourceVersion == "" || uid == "" {
		// Without them the patch would change a node read at any time.
		return nil, ErrPatch
	}
	type spec struct {
		Unschedulable bool `json:"unschedulable"`
	}
	type meta struct {
		ResourceVersion string `json:"resourceVersion"`
		UID             string `json:"uid"`
	}
	return json.Marshal(struct {
		Metadata meta `json:"metadata"`
		Spec     spec `json:"spec"`
	}{meta{resourceVersion, uid}, spec{to}})
}

// Cordon marks the machine's node unschedulable; already says that it was
// unschedulable before, and then nothing is changed. uid is the UID of the
// Node it marked or found marked.
func (n *Nodes) Cordon(ctx context.Context, m upgrade.Machine) (already bool, uid string, err error) {
	return n.setUnschedulable(ctx, m, true, "")
}

// Uncordon makes the machine's node schedulable again, only when it is the
// Node of uid: upgrade.ErrNodeReplaced, and nothing changed, for a cordoned
// Node of another UID at the machine's address; nil for a schedulable one. The engine asks it only of a node
// its run cordoned.
func (n *Nodes) Uncordon(ctx context.Context, m upgrade.Machine, uid string) error {
	if uid == "" {
		return ErrNodeUID
	}
	_, _, err := n.setUnschedulable(ctx, m, false, uid)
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

// ControlPlaneRole is the label of a control plane's Node. NodeRestriction
// forbids a kubelet to set a node-role.kubernetes.io label on its own Node.
const ControlPlaneRole = "node-role.kubernetes.io/control-plane"

// ControlPlane says whether the machine's Node carries the label
// ControlPlaneRole, whatever its value. The one Nodes list of node() is
// the read.
func (n *Nodes) ControlPlane(ctx context.Context, m upgrade.Machine) (bool, error) {
	return controlPlaneAt(ctx, n.cfg.Client, m.Address)
}

// controlPlaneAt says whether the Node at addr carries ControlPlaneRole.
func controlPlaneAt(ctx context.Context, client kubernetes.Interface, addr string) (bool, error) {
	node, err := nodeAt(ctx, client, addr)
	if err != nil {
		return false, err
	}
	_, ok := node.Labels[ControlPlaneRole]
	return ok, nil
}

// Roles reads whether a machine's Node is a control plane's, as
// Nodes.ControlPlane does, without the agent's own pod: the apply engine's
// gates ask it before they send the agent's token to a machine's API
// server. It needs the right to list nodes, which the manage mode's
// ClusterRole gives.
type Roles struct {
	client kubernetes.Interface
}

// NewRoles is the Roles of the client.
func NewRoles(client kubernetes.Interface) (*Roles, error) {
	if client == nil {
		return nil, ErrNoClient
	}
	return &Roles{client: client}, nil
}

// ControlPlane says whether the Node whose InternalIP is addr carries the
// label ControlPlaneRole, whatever its value. No such Node, two of them, or
// a list that fails is an error, never a yes.
func (r *Roles) ControlPlane(ctx context.Context, addr string) (bool, error) {
	return controlPlaneAt(ctx, r.client, addr)
}

// Kubelet reads the machine's Node as its kubelet last said it: its
// kubeletVersion, whether its Ready condition is true, and that
// condition's last heartbeat. The one Nodes list of node() is the read.
func (n *Nodes) Kubelet(ctx context.Context, m upgrade.Machine) (upgrade.KubeletState, error) {
	node, err := n.node(ctx, m)
	if err != nil {
		return upgrade.KubeletState{}, err
	}
	k := upgrade.KubeletState{Version: node.Status.NodeInfo.KubeletVersion}
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady {
			k.Ready = c.Status == corev1.ConditionTrue
			k.Heartbeat = c.LastHeartbeatTime.Time
		}
	}
	return k, nil
}

// Alone says whether the machine's node is the cluster's only node that
// is Ready and not cordoned: the only place a drain could send its pods
// back to is the node itself. One list of the Nodes decides it; a node
// with no Ready condition counts as not Ready.
func (n *Nodes) Alone(ctx context.Context, m upgrade.Machine) (bool, error) {
	own, err := n.node(ctx, m)
	if err != nil {
		return false, err
	}
	list, err := n.cfg.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, readError(ctx, err)
	}
	for i := range list.Items {
		o := &list.Items[i]
		if o.Name == own.Name || o.Spec.Unschedulable {
			continue
		}
		for _, c := range o.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				return false, nil
			}
		}
	}
	return true, nil
}

// Drain evicts the pods of the machine's node that its first listing
// holds, for at most timeout, and waits until a listing no longer holds
// them. The node must be cordoned already, and the agent's own pod must be
// found under its name and UID.
func (n *Nodes) Drain(ctx context.Context, m upgrade.Machine, timeout time.Duration) error {
	if timeout <= 0 {
		return ErrNoTimeout
	}
	dctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	node, err := n.node(dctx, m)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if dctx.Err() != nil {
			return ErrDrainStalled
		}
		return err
	}
	if !node.Spec.Unschedulable {
		return ErrNotCordoned
	}
	d := &drain{n: n, node: node.Name, asked: map[types.UID]answer{}}
	for round := 1; ; round++ {
		done, err := d.round(dctx)
		switch {
		case err != nil && !errors.Is(err, errListFailed):
			return err
		case done:
			n.cfg.Log.Info("nodes: the node is drained", "rounds", round)
			return nil
		}
		if err == nil {
			n.cfg.Log.Info("nodes: pods still on the node", "left", len(d.want), "refusedByABudget", d.blocked(), "round", round)
		}
		if serr := n.cfg.Sleep(dctx, n.cfg.Retry); serr != nil || dctx.Err() != nil {
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case d.blocked() > 0:
				return upgrade.ErrDrainTimeout
			}
			return ErrDrainStalled
		}
	}
}

// answer is what the last eviction of a pod was answered.
type answer int

const (
	notAsked answer = iota
	accepted        // the API took it; the pod is waited for
	budget          // a disruption budget refused it (429): asked again
	again           // 404 or 409: asked again until a listing says the pod is gone
	cutOff          // the drain's time ended the request: no answer
)

// drain is one Drain's state: the pods it takes, by UID, from its first
// listing, and what each was last answered.
type drain struct {
	n     *Nodes
	node  string
	want  map[types.UID]*corev1.Pod
	asked map[types.UID]answer
}

var errListFailed = errors.New("nodes: a listing of the node's pods failed")

func (d *drain) blocked() int {
	k := 0
	for uid := range d.want {
		if d.asked[uid] == budget {
			k++
		}
	}
	return k
}

// round lists the node's pods: the first time it decides the pods the
// drain takes and checks the agent's own pod; then it forgets the pods a
// listing no longer holds, and asks again for those whose eviction was not
// accepted. done is true when none of the pods it takes is left.
func (d *drain) round(ctx context.Context) (done bool, err error) {
	n := d.n
	list, err := n.cfg.Client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + d.node})
	if err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			return false, ErrForbidden
		}
		return false, errListFailed
	}
	if d.want == nil {
		if err := n.ownPodIsKnown(ctx); err != nil {
			return false, err
		}
		want := map[types.UID]*corev1.Pod{}
		for i := range list.Items {
			p := &list.Items[i]
			// The field selector is the server's; the node is checked again
			// here all the same.
			if p.Spec.NodeName != d.node {
				continue
			}
			switch n.kind(p) {
			case leave:
				continue
			case unreplicated:
				return false, ErrUnreplicated
			}
			want[p.UID] = p
		}
		d.want = want
	} else {
		there := map[types.UID]*corev1.Pod{}
		for i := range list.Items {
			if p := &list.Items[i]; p.Spec.NodeName == d.node {
				there[p.UID] = p
			}
		}
		for uid := range d.want {
			if p, ok := there[uid]; ok {
				d.want[uid] = p
			} else {
				delete(d.want, uid)
			}
		}
	}
	for uid, p := range d.want {
		if p.DeletionTimestamp != nil || d.asked[uid] == accepted {
			continue
		}
		a, err := n.evict(ctx, p)
		if err != nil {
			return false, err
		}
		if a == cutOff {
			// Cut off by the drain's time: the pod keeps its earlier
			// answer (a budget's refusal stays one).
			continue
		}
		d.asked[uid] = a
	}
	return len(d.want) == 0, nil
}

// ownPodIsKnown finds the agent's own pod under its namespace and name,
// with its UID: a name or a UID that is not the pod's would let the drain
// evict the agent.
func (n *Nodes) ownPodIsKnown(ctx context.Context) error {
	list, err := n.cfg.Client.CoreV1().Pods(n.cfg.Own.Namespace).List(ctx, metav1.ListOptions{FieldSelector: "metadata.name=" + n.cfg.Own.Name})
	if err != nil {
		if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
			return ErrForbidden
		}
		return errListFailed
	}
	for _, p := range list.Items {
		if p.Namespace == n.cfg.Own.Namespace && p.Name == n.cfg.Own.Name && string(p.UID) == n.cfg.Own.UID {
			return nil
		}
	}
	return ErrOwnPodNotFound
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
	// The agent's own pod, by its namespace, name and UID: a label could
	// be on any pod.
	if p.Namespace == n.cfg.Own.Namespace && p.Name == n.cfg.Own.Name && string(p.UID) == n.cfg.Own.UID {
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

// evict asks the API to evict the pod, by its UID: a pod made again under
// the same name is not the one listed, and is not evicted by this request.
// Its answer never says that the pod is gone: only a later listing does.
func (n *Nodes) evict(ctx context.Context, p *corev1.Pod) (answer, error) {
	uid := p.UID
	err := n.cfg.Client.PolicyV1().Evictions(p.Namespace).Evict(ctx, &policyv1.Eviction{
		ObjectMeta:    metav1.ObjectMeta{Namespace: p.Namespace, Name: p.Name},
		DeleteOptions: &metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}},
	})
	switch {
	case err == nil:
		return accepted, nil
	case apierrors.IsTooManyRequests(err):
		return budget, nil
	case apierrors.IsNotFound(err), apierrors.IsConflict(err):
		// Gone, or another pod under its name, or a conflict of the
		// budget's own status: asked again until a listing says.
		return again, nil
	case apierrors.IsForbidden(err) && apierrors.HasStatusCause(err, corev1.NamespaceTerminatingCause):
		// Its namespace is being deleted: the pod goes with it.
		return accepted, nil
	case ctx.Err() != nil:
		// The drain's time: no answer, the pod keeps its earlier one.
		return cutOff, nil
	case apierrors.IsInternalError(err), apierrors.IsServerTimeout(err), apierrors.IsTimeout(err), apierrors.IsServiceUnavailable(err):
		// An API server in trouble: asked again within the time.
		return again, nil
	}
	return notAsked, ErrEvict
}
