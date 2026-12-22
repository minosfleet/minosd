// Package nodes is the Kubernetes side of the upgrade engine's machine
// step: it cordons a machine's node, drains it by eviction, uncordons it,
// and reads whether it is Ready. It implements upgrade.Nodes, in the manage
// build of the agent only, on the rights of the manage mode's ClusterRole:
// nodes list and patch; pods list; pods/eviction create; pods delete, of
// pods a caller picked; poddisruptionbudgets list. Nothing more.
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
// Eviction API, so every PodDisruptionBudget holds, and deletes a pod
// itself only when a caller picked it (by namespace, name and UID) after a
// drain of that node was held: then past its budgets, with its own grace
// period and a precondition on its UID. The pods it evicts are those of its first listing, by UID: a pod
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
// eviction is refused by a budget, the answer is a *upgrade.DrainHeld (an
// upgrade.ErrDrainTimeout) that names the pods, read again from the
// budgets; a pod two budgets select (the Eviction API's 500) counts as
// refused by a budget;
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
	"slices"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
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
	// ErrBudgetsForbidden is a listing of pods or disruption budgets the
	// API refused for want of the right (a manage mode switched on by an
	// earlier release: minosctl manage on again).
	ErrBudgetsForbidden = errors.New("nodes: the Kubernetes API refused the listing of disruption budgets or pods: the agent's account lacks the right")
	// ErrDeleteForbidden: the API refused to delete a picked pod for want
	// of the right.
	ErrDeleteForbidden = errors.New("nodes: the Kubernetes API refused to delete a picked pod: the agent's account lacks the right")
	ErrDelete          = errors.New("nodes: the Kubernetes API refused to delete a picked pod")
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

// Taints are the taints of the Node whose InternalIP is addr, by key, as
// the apply engine reads them back after a change of a taint
// (its Config.Taints). No such Node, two of them, or a list that fails is
// an error.
func (r *Roles) Taints(ctx context.Context, addr string) (map[string][]Taint, error) {
	node, err := nodeAt(ctx, r.client, addr)
	if err != nil {
		return nil, err
	}
	out := map[string][]Taint{}
	for _, t := range node.Spec.Taints {
		out[t.Key] = append(out[t.Key], Taint{Value: t.Value, Effect: string(t.Effect)})
	}
	return out, nil
}

// Taint is a taint of a Node: its value and effect.
type Taint struct{ Value, Effect string }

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
func (n *Nodes) Drain(ctx context.Context, m upgrade.Machine, timeout time.Duration, w upgrade.DrainWait) error {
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
	d := &drain{n: n, node: node.Name, asked: map[types.UID]answer{}, deleted: w.Deleted, evicted: map[types.UID]*corev1.Pod{}}
	for round := 1; ; round++ {
		// Read again each round: a caller may pick while the drain waits.
		d.picks = map[types.UID]upgrade.PodPick{}
		if w.Picks != nil {
			for _, p := range w.Picks() {
				d.picks[types.UID(p.UID)] = p
			}
		}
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
			d.say(dctx, w.Held)
		}
		if serr := n.cfg.Sleep(dctx, n.cfg.Retry); serr != nil || dctx.Err() != nil {
			switch {
			case ctx.Err() != nil:
				return ctx.Err()
			case d.blocked() > 0:
				return d.held(ctx)
			}
			return ErrDrainStalled
		}
	}
}

// say gives held the pods budgets refuse now, read from the budgets as
// the bound reads them, when that set of pods changed since it last said
// one (nil once none is refused). A reading that fails says nothing, and the
// next reading waits sayBackoff rounds.
func (d *drain) say(ctx context.Context, held func([]upgrade.Hold)) {
	if held == nil {
		return
	}
	var refused []*corev1.Pod
	var uids []string
	for uid, p := range d.want {
		if d.asked[uid] == budget {
			refused = append(refused, p)
			uids = append(uids, string(uid))
		}
	}
	sort.Strings(uids)
	key := strings.Join(uids, ",")
	if key == d.said {
		return
	}
	if d.skip > 0 {
		// A reading failed lately: the next ones wait a few rounds.
		d.skip--
		return
	}
	if len(refused) == 0 {
		d.said = ""
		held(nil)
		return
	}
	rctx, cancel := context.WithTimeout(ctx, holdsReadTimeout)
	defer cancel()
	holds, err := d.n.holdsOf(rctx, refused, true)
	if err != nil {
		d.n.cfg.Log.Warn("nodes: the budgets that hold the drain could not be read", "error", err.Error())
		d.skip = sayBackoff
		return
	}
	d.said = key
	held(holds)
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
	// picks are the pods a caller picked to delete past their budgets, by
	// UID, as the round that runs read them.
	picks map[types.UID]upgrade.PodPick
	// deleted is told each picked pod whose deletion the API accepted; nil
	// for nobody.
	deleted func(upgrade.PodPick)
	// evicted are the pods whose eviction (or picked deletion) the API
	// accepted, as the drain last listed them, also once they are gone.
	evicted map[types.UID]*corev1.Pod
	// said is the pods last given to the drain's held, by sorted UID;
	// skip the rounds left before a reading is tried again after one
	// failed.
	said string
	skip int
}

// sayBackoff is how many rounds a drain waits to read the budgets again
// after a reading failed.
const sayBackoff = 6

// held names the pods budgets still refused at the drain's bound: read
// again from the budgets, in a short read of its own (the drain's time is
// over); and the pods the drain evicted whose volume only this node can
// mount, in another (waiting for the node, they may be what the budgets
// count). A reading that fails names none.
func (d *drain) held(ctx context.Context) error {
	var refused []*corev1.Pod
	for uid, p := range d.want {
		if d.asked[uid] == budget {
			refused = append(refused, p)
		}
	}
	h := &upgrade.DrainHeld{}
	if ctx.Err() != nil {
		return h
	}
	rctx, cancel := context.WithTimeout(ctx, holdsReadTimeout)
	defer cancel()
	if holds, err := d.n.holdsOf(rctx, refused, true); err != nil {
		d.n.cfg.Log.Warn("nodes: the budgets that held the drain could not be read", "error", err.Error())
	} else {
		h.Holds = holds
	}
	if len(d.evicted) == 0 || ctx.Err() != nil {
		return h
	}
	evicted := make([]*corev1.Pod, 0, len(d.evicted))
	for _, p := range d.evicted {
		evicted = append(evicted, p)
	}
	pctx, pcancel := context.WithTimeout(ctx, holdsReadTimeout)
	defer pcancel()
	pins, err := d.n.pinsOf(pctx, evicted)
	if err != nil {
		d.n.cfg.Log.Warn("nodes: the volumes of the pods the drain evicted could not be read", "error", err.Error())
		return h
	}
	if len(pins) > upgrade.MaxHolds {
		pins = pins[:upgrade.MaxHolds]
	}
	h.Waiting = pins
	return h
}

// finished says that a pod ended (Succeeded or Failed): nothing makes it
// again after its eviction, so it waits for no node.
func finished(p *corev1.Pod) bool {
	return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed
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
		if pick, ok := d.picks[uid]; ok && pick.Namespace == p.Namespace && pick.Name == p.Name {
			a, err := n.deletePicked(ctx, p)
			if err != nil {
				return false, err
			}
			if a != cutOff {
				d.asked[uid] = a
			}
			if a == accepted && d.deleted != nil {
				d.deleted(pick)
			}
			if a == accepted && !finished(p) {
				d.evicted[uid] = p
			}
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
		if a == accepted && !finished(p) {
			d.evicted[uid] = p
		}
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
	case apierrors.IsTooManyRequests(err), twoBudgets(err):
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

// holdsReadTimeout bounds the reading of the budgets after a drain's time
// ended.
const holdsReadTimeout = 10 * time.Second

// twoBudgets is the Eviction API's answer to a pod more than one budget
// selects: a 500 whose message says so, which kubectl does not retry. It
// is a budget's refusal, not a fault of the API: asked again as one.
func twoBudgets(err error) bool {
	var st apierrors.APIStatus
	if !errors.As(err, &st) {
		return false
	}
	s := st.Status()
	return s.Code == 500 && strings.Contains(s.Message, "more than one PodDisruptionBudget")
}

// deletePicked deletes a pod a caller picked, past its budgets, by its UID,
// with its own grace period. Like an eviction's, its answer never says
// that the pod is gone: only a later listing does.
func (n *Nodes) deletePicked(ctx context.Context, p *corev1.Pod) (answer, error) {
	uid := p.UID
	err := n.cfg.Client.CoreV1().Pods(p.Namespace).Delete(ctx, p.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	switch {
	case err == nil:
		n.cfg.Log.Warn("nodes: a pod a caller picked was deleted past its disruption budgets", "namespace", p.Namespace, "pod", p.Name, "uid", string(uid))
		return accepted, nil
	case apierrors.IsNotFound(err), apierrors.IsConflict(err):
		// Gone, or another pod under its name: not deleted; a listing says.
		return again, nil
	case ctx.Err() != nil:
		return cutOff, nil
	case apierrors.IsInternalError(err), apierrors.IsServerTimeout(err), apierrors.IsTimeout(err), apierrors.IsServiceUnavailable(err), apierrors.IsTooManyRequests(err):
		return again, nil
	case apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err):
		return notAsked, ErrDeleteForbidden
	}
	return notAsked, ErrDelete
}

// Holds reads the pods of the machine's node a drain would evict whose
// eviction disruption budgets would refuse now.
func (n *Nodes) Holds(ctx context.Context, m upgrade.Machine) ([]upgrade.Hold, error) {
	node, err := n.node(ctx, m)
	if err != nil {
		return nil, err
	}
	list, err := n.cfg.Client.CoreV1().Pods(metav1.NamespaceAll).List(ctx, metav1.ListOptions{FieldSelector: "spec.nodeName=" + node.Name})
	if err != nil {
		return nil, listError(ctx, err)
	}
	var pods []*corev1.Pod
	for i := range list.Items {
		p := &list.Items[i]
		if p.Spec.NodeName != node.Name || n.kind(p) != evictable {
			continue
		}
		pods = append(pods, p)
	}
	return n.holdsOf(ctx, pods, false)
}

// holdsOf reads the budgets of every namespace once and says which of pods
// they hold, as the Eviction API decides (pkg/registry/core/pod/storage/
// eviction.go): a pod Pending, Succeeded, Failed or being deleted is never
// held; more than one budget always holds; a budget not yet observed at its
// generation holds; a pod not Ready passes under AlwaysAllow, and under
// IfHealthyBudget when the budget has its desired healthy pods; otherwise a
// budget that allows no disruption holds. refused says the API refused
// these pods already: one whose budgets now let it go is still named, as
// held when refused (the budget's status may lag the refusal).
func (n *Nodes) holdsOf(ctx context.Context, pods []*corev1.Pod, refused bool) ([]upgrade.Hold, error) {
	if len(pods) == 0 {
		return nil, nil
	}
	pdbs, err := n.cfg.Client.PolicyV1().PodDisruptionBudgets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, listError(ctx, err)
	}
	out := judge(pdbs.Items, pods, refused)
	if len(out) > upgrade.MaxHolds {
		out = out[:upgrade.MaxHolds]
	}
	return out, nil
}

// judge is holdsOf on budgets already read.
func judge(pdbs []policyv1.PodDisruptionBudget, pods []*corev1.Pod, refused bool) []upgrade.Hold {
	var out []upgrade.Hold
	for _, p := range pods {
		if !refused && ignoresBudgets(p) {
			continue
		}
		var match []*policyv1.PodDisruptionBudget
		for i := range pdbs {
			b := &pdbs[i]
			if b.Namespace != p.Namespace || b.Spec.Selector == nil {
				continue
			}
			sel, err := metav1.LabelSelectorAsSelector(b.Spec.Selector)
			if err != nil || !sel.Matches(labels.Set(p.Labels)) {
				continue
			}
			match = append(match, b)
		}
		if len(match) == 0 {
			continue
		}
		h := upgrade.Hold{Namespace: p.Namespace, Name: p.Name, UID: string(p.UID)}
		h.ControllerKind, h.ControllerName = controllerOf(p)
		for i, b := range match {
			if i == 8 {
				break
			}
			h.Budgets = append(h.Budgets, b.Name)
		}
		sort.Strings(h.Budgets)
		if len(match) > 1 {
			h.Always = true
			out = append(out, h)
			continue
		}
		b := match[0]
		st := b.Status
		h.Allowed, h.CurrentHealthy, h.DesiredHealthy, h.Expected = st.DisruptionsAllowed, st.CurrentHealthy, st.DesiredHealthy, st.ExpectedPods
		h.Always = st.ExpectedPods > 0 && st.DesiredHealthy >= st.ExpectedPods
		held := refused
		switch {
		case held:
		case st.ObservedGeneration < b.Generation:
			held = true
		case !podReady(p) && (b.Spec.UnhealthyPodEvictionPolicy != nil && *b.Spec.UnhealthyPodEvictionPolicy == policyv1.AlwaysAllow):
		case !podReady(p) && st.CurrentHealthy >= st.DesiredHealthy && st.DesiredHealthy > 0:
		default:
			held = st.DisruptionsAllowed <= 0
		}
		if held {
			out = append(out, h)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Namespace != out[j].Namespace {
			return out[i].Namespace < out[j].Namespace
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// maxHoldPods is the most pods ClusterHolds reads, over every namespace
// it lists: past it the reading fails (ErrTooManyPods).
const maxHoldPods = 20_000

// holdPage is how many pods one list call of ClusterHolds asks for.
const holdPage = 500

// ErrTooManyPods: the namespaces a budget may hold in had more pods than
// one reading takes.
var ErrTooManyPods = errors.New("nodes: too many pods under disruption budgets to read at once")

// HeldNode is a node with the pods disruption budgets hold on it, by every
// InternalIP of the node (a snapshot names its machine by one of them),
// sorted; none when the node has none.
type HeldNode struct {
	Addresses []string
	Holds     []upgrade.Hold
}

// ClusterHolds reads the pods disruption budgets hold now on every node, as
// Holds reads one node, before any drain, sorted by node name; every hold of
// a node, uncut. Only the pods of namespaces where a budget may hold one are
// listed, in pages, and only what judging them needs is kept: a budget that
// allows no disruption or was not observed at its generation, or two
// budgets that may select one pod.
func (n *Nodes) ClusterHolds(ctx context.Context) ([]HeldNode, error) {
	pdbs, err := n.cfg.Client.PolicyV1().PodDisruptionBudgets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, listError(ctx, err)
	}
	count := map[string]int{}
	may := map[string]bool{}
	for i := range pdbs.Items {
		b := &pdbs.Items[i]
		count[b.Namespace]++
		if b.Status.DisruptionsAllowed <= 0 || b.Status.ObservedGeneration < b.Generation || count[b.Namespace] > 1 {
			may[b.Namespace] = true
		}
	}
	if len(may) == 0 {
		return nil, nil
	}
	nss := make([]string, 0, len(may))
	for ns := range may {
		nss = append(nss, ns)
	}
	sort.Strings(nss)
	byNode := map[string][]*corev1.Pod{}
	read := 0
	for _, ns := range nss {
		next := ""
		for {
			list, err := n.cfg.Client.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{Limit: holdPage, Continue: next})
			if err != nil {
				return nil, listError(ctx, err)
			}
			if read += len(list.Items); read > maxHoldPods {
				return nil, ErrTooManyPods
			}
			for i := range list.Items {
				p := &list.Items[i]
				if p.Spec.NodeName == "" || n.kind(p) != evictable {
					continue
				}
				byNode[p.Spec.NodeName] = append(byNode[p.Spec.NodeName], slim(p))
			}
			if next = list.Continue; next == "" {
				break
			}
		}
	}
	held := map[string][]upgrade.Hold{}
	for name, pods := range byNode {
		if hs := judge(pdbs.Items, pods, false); len(hs) > 0 {
			held[name] = hs
		}
	}
	if len(held) == 0 {
		return nil, nil
	}
	nodes, err := n.cfg.Client.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, readError(ctx, err)
	}
	addrs := map[string][]string{}
	for i := range nodes.Items {
		for _, a := range nodes.Items[i].Status.Addresses {
			if a.Type != corev1.NodeInternalIP {
				continue
			}
			if got, err := netip.ParseAddr(a.Address); err == nil && got.Zone() == "" {
				addrs[nodes.Items[i].Name] = append(addrs[nodes.Items[i].Name], got.Unmap().String())
			}
		}
	}
	names := make([]string, 0, len(held))
	for name := range held {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]HeldNode, 0, len(names))
	for _, name := range names {
		a := addrs[name]
		sort.Strings(a)
		out = append(out, HeldNode{Addresses: slices.Compact(a), Holds: held[name]})
	}
	return out, nil
}

// slim is what judging a pod reads of it, so that a reading of many pods
// does not keep their specs: names, labels, owners, the mirror mark, its
// phase and conditions, its node and whether it is being deleted.
func slim(p *corev1.Pod) *corev1.Pod {
	out := &corev1.Pod{}
	out.Namespace, out.Name, out.UID, out.Labels, out.OwnerReferences = p.Namespace, p.Name, p.UID, p.Labels, p.OwnerReferences
	out.DeletionTimestamp = p.DeletionTimestamp
	if v, ok := p.Annotations[mirrorAnnotation]; ok {
		out.Annotations = map[string]string{mirrorAnnotation: v}
	}
	out.Spec.NodeName = p.Spec.NodeName
	out.Status.Phase, out.Status.Conditions = p.Status.Phase, p.Status.Conditions
	return out
}

// ignoresBudgets: the Eviction API deletes such a pod whatever its budgets
// say (canIgnorePDB).
func ignoresBudgets(p *corev1.Pod) bool {
	switch p.Status.Phase {
	case corev1.PodPending, corev1.PodSucceeded, corev1.PodFailed:
		return true
	}
	return p.DeletionTimestamp != nil
}

// controllerOf names the pod's controller by its owner reference; a
// ReplicaSet whose name is a Deployment's (the name, a dash and the pod's
// pod-template-hash) is named as that Deployment, without reading it.
func controllerOf(p *corev1.Pod) (kind, name string) {
	c := metav1.GetControllerOf(p)
	if c == nil {
		return "", ""
	}
	if c.Kind == "ReplicaSet" && groupOf(c.APIVersion) == "apps" {
		if h := p.Labels["pod-template-hash"]; h != "" && strings.HasSuffix(c.Name, "-"+h) && len(c.Name) > len(h)+1 {
			return "Deployment", strings.TrimSuffix(c.Name, "-"+h)
		}
	}
	return c.Kind, c.Name
}

// listError classes a listing the API refused.
func listError(ctx context.Context, err error) error {
	if apierrors.IsForbidden(err) || apierrors.IsUnauthorized(err) {
		return ErrBudgetsForbidden
	}
	return readError(ctx, err)
}
