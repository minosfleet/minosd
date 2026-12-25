//go:build stand

package attach

// Faults from outside, run by "make stand-faults": the end-to-end stand
// test of stande2e_test.go with three faults between the first view and
// the detach. Each is injected from outside the processes, with the tools
// an operator has, and installs nothing in the cluster:
//
//  1. the agent's pod is deleted with no grace period, when its next report
//     is due: a new pod takes the Lease, reports with the identity the old
//     one kept in the cluster, and spends no join token;
//  2. the hub is stopped for longer than the agent's longest backoff and
//     started again on the same store: the agent comes back by itself, the
//     view is the same or newer, and while the hub is down the cluster
//     answers its owner's talosctl and kubectl as before;
//  3. the hub is frozen with SIGSTOP, then let go with SIGCONT: the agent's
//     connection stays open and nothing answers on it, as when the network
//     between them goes silent; the agent recovers.
//
// At every read: the view never went back. After each fault: the agent
// enrolled once in the whole run, the join token is as the first enrolment left it, the agent's
// pod did not restart (2 and 3), and the cluster is shown connected again
// within the bound the fault states. The detach and the comparison with
// the snapshot before attach then run as in the plain test.
//
// What a cut of the network itself (packets dropped, not a frozen peer)
// would show is not tried here: on a stand of virtual machines it needs a
// rule in the firewall of the machine that runs the stands, which is
// shared with other work.

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/run"
	"github.com/minosfleet/minosd/internal/api/client"
)

const (
	// The time the faults add to the body of a line.
	e2eFaultsTime = 42 * time.Minute

	// The agent's longest wait between tries (defaultBackoffMax in
	// internal/agent/run, not exported) and its report period: attach
	// sets no --snapshot-period, so the agent's default holds.
	faultBackoffMax = 5 * time.Minute
	faultPeriod     = run.DefaultPeriod

	// How long the hub stays down: past the longest backoff, so the agent
	// is waiting its longest when the hub comes back.
	faultHubDown = faultBackoffMax + time.Minute
	// How long before the hub comes back the owner's tools are tried the
	// second time: room for talosctl health to finish.
	faultOwnerRoom = 90 * time.Second
	// How long the hub stays frozen: more than one report period and more
	// than the agent's call timeout (30 s), so at least one report meets a
	// silent hub.
	faultFrozen = 150 * time.Second

	// The bounds of recovery, from the end of a fault to a report the hub
	// took. A new pod takes the Lease when the old one gave it up, or
	// when it went stale, and reports. After an outage the agent tries again within its longest
	// backoff, and then reports at once.
	faultPodBound    = kube.LeaseDuration + 4*time.Minute
	faultOutageBound = faultBackoffMax + faultPeriod + time.Minute
	// A frozen hub: the agent pings its HTTP/2 connection (the health check
	// of linkclient) and should recover within faultOutageBound. The test
	// fails only past this wider bound; a recovery slower than
	// faultOutageBound is logged as a finding without failing.
	faultFrozenBound = 20 * time.Minute

	faultEnrolled = "link: an agent enrolled"

	// How long the agent is kept blind: past the hub's default
	// agent-silence (3 min) by more than a report period, so that a hub
	// that hears nothing from it says disconnected.
	faultBlind = 3*time.Minute + faultPeriod + 30*time.Second
)

// faultView is what the API shows of the cluster that a fault may change.
type faultView struct {
	observedAt, lastSeenAt, attachedAt time.Time
	state                              string
	// readFailure is the reason the agent gave for not reading the
	// cluster; "" when the hub shows none.
	readFailure string
}

func (v faultView) String() string {
	return fmt.Sprintf("observed %s, last seen %s, attached %s, %s", v.observedAt.UTC().Format(time.RFC3339Nano),
		v.lastSeenAt.UTC().Format(time.RFC3339Nano), v.attachedAt.UTC().Format(time.RFC3339Nano), v.state) + readFailureNote(v.readFailure)
}

func readFailureNote(r string) string {
	if r == "" {
		return ""
	}
	return ", cannot read: " + r
}

func viewOf(c *client.Cluster) faultView {
	var v faultView
	if c.Observed != nil {
		v.observedAt = c.Observed.ObservedAt
	}
	if c.Attachment.LastSeenAt != nil {
		v.lastSeenAt = *c.Attachment.LastSeenAt
	}
	if c.Attachment.AttachedAt != nil {
		v.attachedAt = *c.Attachment.AttachedAt
	}
	if c.Attachment.ReadFailure != nil {
		v.readFailure = string(c.Attachment.ReadFailure.Reason)
	}
	v.state = string(c.Attachment.State)
	return v
}

// wentBack says how cur is older than prev, the newest view seen before
// it: the view of a cluster never goes back, and the first enrolment is
// never moved.
func wentBack(prev, cur faultView) (wrong []string) {
	if cur.observedAt.IsZero() {
		wrong = append(wrong, "the cluster has no observed view any more")
	} else if cur.observedAt.Before(prev.observedAt) {
		wrong = append(wrong, fmt.Sprintf("the view went back: observed at %s after %s", cur.observedAt.UTC().Format(time.RFC3339Nano), prev.observedAt.UTC().Format(time.RFC3339Nano)))
	}
	if cur.lastSeenAt.Before(prev.lastSeenAt) {
		wrong = append(wrong, fmt.Sprintf("the agent was last seen at %s after %s", cur.lastSeenAt.UTC().Format(time.RFC3339Nano), prev.lastSeenAt.UTC().Format(time.RFC3339Nano)))
	}
	if !cur.attachedAt.Equal(prev.attachedAt) {
		wrong = append(wrong, fmt.Sprintf("the time of the first enrolment moved from %s to %s", prev.attachedAt.UTC().Format(time.RFC3339Nano), cur.attachedAt.UTC().Format(time.RFC3339Nano)))
	}
	return wrong
}

// newer returns the later of two views, field by field.
func newer(a, b faultView) faultView {
	if b.observedAt.After(a.observedAt) {
		a.observedAt = b.observedAt
	}
	if b.lastSeenAt.After(a.lastSeenAt) {
		a.lastSeenAt = b.lastSeenAt
	}
	return a
}

// enrolments counts the enrolments the hub logged.
func enrolments(log []byte) int {
	n := 0
	for _, l := range bytes.Split(log, []byte("\n")) {
		if bytes.Contains(l, []byte(faultEnrolled)) {
			n++
		}
	}
	return n
}

// faultPod is one pod of the agent.
type faultPod struct {
	name, node, phase string
	restarts          int
}

// faultRun is what the faults act on and read.
type faultRun struct {
	t         *testing.T
	a         *Access
	facts     *Facts
	hub       *e2eHub
	clusterID string
	joinID    string
	agentLog  func() string
	pods      func() string

	seen  faultView // the newest view seen so far
	join  client.JoinToken
	nodes []string // the machines an agent's pod ran on
}

func (f *faultRun) logf(format string, args ...any) {
	f.t.Helper()
	f.t.Logf("%s "+format, append([]any{time.Now().UTC().Format("15:04:05.000")}, args...)...)
}

// read reads the cluster and holds it against the newest view seen. ok is
// false when the hub answered with another status than 200; a hub that
// cannot be reached at all fails the test (e2eHub.call), so read is called
// only while the hub runs.
func (f *faultRun) read() (v faultView, ok bool) {
	f.t.Helper()
	var c client.Cluster
	if code := f.hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+f.clusterID, nil, nil, &c); code != http.StatusOK {
		return v, false
	}
	v = viewOf(&c)
	if f.seen == (faultView{}) {
		// The first read: the view the faults start from.
		f.seen = v
		return v, true
	}
	for _, w := range wentBack(f.seen, v) {
		f.t.Errorf("%s (%s)", w, v)
	}
	f.seen = newer(f.seen, v)
	return v, true
}

func (f *faultRun) mustRead() faultView {
	f.t.Helper()
	v, ok := f.read()
	if !ok {
		f.t.Fatalf("the hub does not answer a read of the cluster:\n%s", f.hub.logTail())
	}
	return v
}

// agentPods lists the agent's pods that are not being deleted.
func (f *faultRun) agentPods() []faultPod {
	f.t.Helper()
	out := mustKubectl(f.t, f.a, nil, "get", "pods", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName,
		"-o", `jsonpath={range .items[*]}{.metadata.name}|{.status.hostIP}|{.status.phase}|{.status.containerStatuses[0].restartCount}|{.metadata.deletionTimestamp}{"\n"}{end}`)
	var pods []faultPod
	for _, l := range outLines(out) {
		field := strings.Split(strings.TrimSpace(l), "|")
		if len(field) != 5 || field[4] != "" {
			continue
		}
		p := faultPod{name: field[0], node: field[1], phase: field[2]}
		fmt.Sscan(field[3], &p.restarts)
		pods = append(pods, p)
	}
	return pods
}

// holderPod returns the running pod of the agent that holds its Lease, of
// the two it runs as, or fails.
func (f *faultRun) holderPod() faultPod {
	f.t.Helper()
	pods := f.agentPods()
	running := 0
	for _, p := range pods {
		if p.phase == "Running" {
			running++
		}
		if !contains(f.nodes, p.node) {
			f.nodes = append(f.nodes, p.node)
		}
	}
	if len(pods) != 2 || running != 2 {
		f.t.Fatalf("the agent should run as two pods, and runs as %+v:\n%s", pods, f.pods())
	}
	holder := strings.TrimSpace(string(mustKubectl(f.t, f.a, nil, "get", "lease", AgentName, "--namespace", Namespace, "-o", "jsonpath={.spec.holderIdentity}")))
	for _, p := range pods {
		if strings.HasPrefix(holder, p.name+"_") {
			return p
		}
	}
	f.t.Fatalf("the Lease is held by %q, none of the agent's pods %+v:\n%s", holder, pods, f.pods())
	return faultPod{}
}

// checkIdentity holds the hub's log and the join token against the first
// enrolment: one enrolment in the run, and the token as it left it.
func (f *faultRun) checkIdentity(fault string) {
	f.t.Helper()
	log, err := os.ReadFile(f.hub.logFile)
	if err != nil {
		f.t.Errorf("%s: the hub's log cannot be read: %v", fault, err)
	} else if n := enrolments(log); n != 1 {
		f.t.Errorf("%s: the hub logged %d enrolments in this run; the agent must enrol once and keep its identity", fault, n)
	}
	var j client.JoinToken
	if code := f.hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+f.clusterID+"/join-tokens/"+f.joinID, nil, nil, &j); code != http.StatusOK {
		f.t.Errorf("%s: reading the join token: %d", fault, code)
		return
	}
	if j.State != f.join.State || (j.UsedAt == nil) != (f.join.UsedAt == nil) || (j.UsedAt != nil && !j.UsedAt.Equal(*f.join.UsedAt)) {
		f.t.Errorf("%s: the join token changed: %s used %v, after the enrolment %s used %v", fault, j.State, j.UsedAt, f.join.State, f.join.UsedAt)
	}
}

// waitReport waits until the hub took a report later than after and shows
// the cluster connected, polling every two seconds while the hub runs. It
// fails the test bound after from, with what explains it, and returns the
// view and the time since from.
func (f *faultRun) waitReport(fault string, after, from time.Time, bound time.Duration) (faultView, time.Duration) {
	f.t.Helper()
	deadline := from.Add(bound)
	for {
		if v, ok := f.read(); ok && v.lastSeenAt.After(after) && v.state == string(client.AttachmentStateConnected) {
			return v, time.Since(from)
		}
		if time.Now().After(deadline) {
			v, _ := f.read()
			f.t.Fatalf("%s: no report reached the hub within %s of the end of the fault (%s).\nThe pods and events:\n%s\nThe agent's log:\n%s\nThe hub's log:\n%s",
				fault, bound, v, f.pods(), f.agentLog(), f.hub.logTail())
		}
		time.Sleep(2 * time.Second)
	}
}

// sleepUntil waits until when, reading the view every 20 seconds while the
// hub answers.
func (f *faultRun) sleepUntil(when time.Time, hubUp bool) {
	for time.Now().Before(when) {
		d := time.Until(when)
		if d > 20*time.Second {
			d = 20 * time.Second
		}
		time.Sleep(d)
		if hubUp {
			f.read()
		}
	}
}

// standFaults runs the three faults on an attached cluster whose view the
// hub shows. It returns the machines the agent's pods ran on.
func standFaults(t *testing.T, f *faultRun) []string {
	f.t = t
	ctx := context.Background()
	f.mustRead()
	if code := f.hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+f.clusterID+"/join-tokens/"+f.joinID, nil, nil, &f.join); code != http.StatusOK || f.join.UsedAt == nil {
		t.Fatalf("the join token after the enrolment: %d, used %v", code, f.join.UsedAt)
	}
	f.checkIdentity("before the faults")

	// 1. The agent's pod is deleted with no grace period when its next
	// report is due. The kubelet still sends SIGTERM and allows a short
	// grace, so the old pod may give the Lease up before it ends (seen on
	// the stand: the new pod held it 2 s after the delete); a pod that dies
	// without that is not what this fault shows.
	{
		const fault = "FAULT 1 (agent pod deleted)"
		old := f.holderPod()
		v := f.mustRead()
		if due := v.lastSeenAt.Add(faultPeriod); time.Until(due) > 0 && time.Until(due) <= faultPeriod {
			time.Sleep(time.Until(due))
		}
		start := time.Now()
		f.logf("%s starts: pod %s on %s, the hub saw the agent last at %s", fault, old.name, old.node, v.lastSeenAt.UTC().Format(time.RFC3339))
		mustKubectl(t, f.a, nil, "delete", "pod", old.name, "--namespace", Namespace, "--grace-period=0", "--force", "--wait=false")
		// The next holder is the standby or a new pod; the agent runs as
		// two pods again. Only a report later than the moment another pod
		// holds the Lease is its own; the old pod's due report may have
		// reached the hub after the delete.
		var fresh faultPod
		var held time.Time
		for deadline := start.Add(faultPodBound); ; time.Sleep(2 * time.Second) {
			pods := f.agentPods()
			if len(pods) == 2 && pods[0].phase == "Running" && pods[1].phase == "Running" && pods[0].name != old.name && pods[1].name != old.name {
				if p := f.holderPod(); p.name != old.name {
					fresh, held = p, time.Now()
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the agent does not run as two new pods with another holder within %s:\n%s", fault, faultPodBound, f.pods())
			}
		}
		f.logf("%s ends: pod %s on %s holds the Lease, %s after the delete", fault, fresh.name, fresh.node, held.Sub(start).Round(time.Second))
		v, took := f.waitReport(fault, held, start, faultPodBound)
		f.checkIdentity(fault)
		f.logf("%s: the hub took a report of the new pod %s after the delete, %s after it held the Lease (bound %s): %s",
			fault, took.Round(time.Second), time.Since(held).Round(time.Second), faultPodBound, v)
	}

	// 2. The hub is stopped past the agent's longest backoff and started
	// again on the same store and addresses.
	{
		const fault = "FAULT 2 (hub stopped)"
		pod := f.holderPod()
		before := f.mustRead()
		start := time.Now()
		f.logf("%s starts: SIGTERM to the hub, down for %s", fault, faultHubDown)
		f.hub.stop()
		// The owner's cluster does not notice: Talos's own health check and
		// kubectl, with the owner's files only. Once at the start of the
		// outage and once near its end, when the agent has been failing for
		// minutes.
		owner := func(when string) {
			began := time.Now()
			if err := health(f.a, f.facts, false); err != nil {
				t.Errorf("%s: talosctl health %s: %v", fault, when, err)
			}
			took := time.Since(began)
			if _, err := f.a.kubectl(ctx, nil, "get", "nodes"); err != nil {
				t.Errorf("%s: kubectl get nodes %s: %v", fault, when, err)
			}
			f.logf("%s: talosctl health (%s) and kubectl get nodes answered %s", fault, took.Round(time.Millisecond), when)
		}
		owner("as the hub went down")
		f.sleepUntil(start.Add(faultHubDown-faultOwnerRoom), false)
		owner(fmt.Sprintf("after %s with the hub down", time.Since(start).Round(time.Second)))
		f.sleepUntil(start.Add(faultHubDown), false)
		if err := f.hub.launch(); err != nil {
			t.Fatalf("%s: %v", fault, err)
		}
		f.hub.waitReady()
		up := time.Now()
		f.logf("%s ends: the hub is ready again on the same store, %s after it was stopped", fault, up.Sub(start).Round(time.Second))
		// What the hub shows right after its start is what it showed before
		// it stopped, or newer: it was kept in its store.
		if at := f.mustRead(); at.observedAt.Before(before.observedAt) {
			t.Errorf("%s: after the restart the view is older than before the stop", fault)
		}
		v, took := f.waitReport(fault, up, up, faultOutageBound)
		if again := f.holderPod(); again.name != pod.name || again.restarts != pod.restarts {
			t.Errorf("%s: the agent's pod that holds the Lease changed while the hub was down: %+v, before %+v", fault, again, pod)
		}
		f.checkIdentity(fault)
		f.logf("%s: the agent reported %s after the hub was ready (bound %s): %s", fault, took.Round(time.Second), faultOutageBound, v)
	}

	// 3. The hub is frozen: its connections stay open, and nothing answers.
	{
		const fault = "FAULT 3 (hub frozen)"
		pod := f.holderPod()
		f.mustRead()
		start := time.Now()
		f.logf("%s starts: SIGSTOP to the hub for %s", fault, faultFrozen)
		if err := f.hub.signal(syscall.SIGSTOP); err != nil {
			t.Fatalf("%s: %v", fault, err)
		}
		time.Sleep(faultFrozen)
		if err := f.hub.signal(syscall.SIGCONT); err != nil {
			t.Fatalf("%s: SIGCONT: %v", fault, err)
		}
		resumed := time.Now()
		f.logf("%s ends: SIGCONT to the hub, %s after SIGSTOP", fault, resumed.Sub(start).Round(time.Second))
		// Requests that waited in the kernel while the hub was frozen are
		// answered within milliseconds of SIGCONT and move "last seen"
		// without telling whether the agent still lives. A report later
		// than one period after the hub was let go was sent after it.
		v, took := f.waitReport(fault, resumed.Add(faultPeriod), resumed, faultFrozenBound)
		if took > faultOutageBound {
			f.logf("FINDING %s: the agent took %s to recover from a frozen hub, more than the %s it takes after an outage", fault, took.Round(time.Second), faultOutageBound)
		}
		if again := f.holderPod(); again.name != pod.name || again.restarts != pod.restarts {
			t.Errorf("%s: the agent's pod that holds the Lease changed while the hub was frozen: %+v, before %+v", fault, again, pod)
		}
		f.checkIdentity(fault)
		f.logf("%s: a report sent after the hub was let go (later than one period, %s, after it) reached it %s after SIGCONT (bound %s): %s",
			fault, faultPeriod, took.Round(time.Second), faultFrozenBound, v)
	}

	// 4. The agent is blinded: a Talos ingress rule on every machine lets
	// only the stand's host reach the Talos API, so every read of
	// the agent's pod fails (a hand trial saw a pod's reads fail within
	// about 20 s) while its link to the hub stays up. The hub must not take
	// the connected agent for an offline one.
	{
		const fault = "FAULT 4 (agent blinded)"
		first, err := netip.ParseAddr(f.facts.Nodes[0].Address)
		if err != nil {
			t.Fatalf("%s: %v", fault, err)
		}
		// Only the stand's host, the bridge's first address, may reach
		// apid: the test patches and unpatches from there. Not the nodes'
		// subnet: a pod's traffic to another node leaves masqueraded as its
		// own node's address, which such a rule lets through, so the agent
		// would be blind only when its pod runs on the one control plane.
		subnet := netip.PrefixFrom(netip.PrefixFrom(first, 24).Masked().Addr().Next(), 32)
		rule := []byte(fmt.Sprintf("apiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: minosd-fault-blind\nportSelector:\n  ports: [50000]\n  protocol: tcp\ningress:\n  - subnet: %s\n", subnet))
		unrule := []byte("apiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: minosd-fault-blind\n$patch: delete\n")
		// Each machine is asked by its own address: through the talosconfig's
		// endpoint a control plane passes the call on, and the rule lets no
		// control plane in to a worker.
		direct := *f.a
		direct.Runner = ownEndpoint{f.a.Runner}
		removed := false
		remove := func() {
			if removed {
				return
			}
			removed = true
			for _, n := range f.facts.Nodes {
				if err := patchMachine(&direct, n.Address, unrule); err != nil {
					t.Errorf("%s: the rule cannot be taken off %s: %v", fault, n.Address, err)
				}
			}
		}
		defer remove()
		start := time.Now()
		f.logf("%s starts: apid reachable only from %s, for %s", fault, subnet, faultBlind)
		for _, n := range f.facts.Nodes {
			if err := patchMachine(&direct, n.Address, rule); err != nil {
				t.Fatalf("%s: the rule on %s: %v", fault, n.Address, err)
			}
		}
		time.Sleep(faultBlind)
		v := f.mustRead()
		f.logf("%s: %s after the rule the API shows %s", fault, time.Since(start).Round(time.Second), v)
		// The agent says why at once and then once a period, so the
		// cluster is connected; Talos's apid unreachable leaves the agent
		// no machine to list, or no reader at all.
		if v.state != string(client.AttachmentStateConnected) || (v.readFailure != "noMachinesListed" && v.readFailure != "talosUnreachable") {
			t.Errorf("%s: the hub does not show the cluster connected and unable to read: %s\nThe agent's log:\n%s", fault, v, f.agentLog())
		}
		remove()
		ended := time.Now()
		f.logf("%s ends: the rule taken off, %s after it was set", fault, ended.Sub(start).Round(time.Second))
		v, took := f.waitReport(fault, ended, ended, faultOutageBound)
		f.checkIdentity(fault)
		f.logf("%s: a report reached the hub %s after the rule was taken off (bound %s): %s", fault, took.Round(time.Second), faultOutageBound, v)
		if v.readFailure != "" {
			t.Errorf("%s: a report reached the hub and it still shows the agent unable to read: %s", fault, v)
		}
	}
	return f.nodes
}

// ownEndpoint asks a machine through its own apid, whatever endpoint the
// talosconfig names.
type ownEndpoint struct{ Runner }

func (o ownEndpoint) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if i := slices.Index(args, "--nodes"); i >= 0 && i+1 < len(args) {
		args = slices.Insert(slices.Clone(args), i, "--endpoints", args[i+1])
	}
	return o.Runner.Run(ctx, bin, args, stdin)
}
