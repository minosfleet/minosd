//go:build stand

package attach

// The agent's two pods on a stand (stande2e_test.go): where attach's
// Deployment places them, the hand-over from the pod that holds the Lease
// to the next one, and (with MINOSD_E2E_DRAIN=1, make stand-e2e-drain) the
// owner's own `talosctl reboot --drain` of a worker, which nothing of the
// agent may hold up.

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The bounds of the two-pod phase.
const (
	// twoPodsPlaced is how long the two pods may take to run after a
	// rollout or a delete.
	twoPodsPlaced = 4 * time.Minute
	// handOvers is how many hand-overs are measured at least, and
	// handOversPerMachine how many of them at least begin on each machine;
	// handOversMax bounds the tries to get there.
	handOvers           = 5
	handOversPerMachine = 2
	handOversMax        = 10
	// drainBound is the longest the owner's reboot of a worker with
	// talosctl's drain may take: well below talosctl's own drain timeout
	// of five minutes, which a budget that held the drain would reach.
	drainBound = 3 * time.Minute
	// drainReport is how long after that reboot the hub must show a report
	// again.
	drainReport = 2 * time.Minute
	// e2eDrainTime is what the drain adds to a line's body.
	e2eDrainTime = 10 * time.Minute
)

// twoPodsRun is what the phase needs of the end-to-end run.
type twoPodsRun struct {
	t         *testing.T
	a         *Access
	hub       *e2eHub
	clusterID string
	facts     *Facts
	cleanup   *e2eCleanup
	pods      func() string
	agentLog  func() string
	// show holds a text against the run's keys and tokens before it is
	// printed.
	show func(what, text string) string
}

// twoPod is one pod of the agent as kubectl lists it.
type twoPod struct {
	name, node, address, phase string
	ready, going               bool
}

// list reads the agent's pods.
func (r *twoPodsRun) list() []twoPod {
	r.t.Helper()
	out := mustKubectl(r.t, r.a, nil, "get", "pods", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName,
		"-o", `jsonpath={range .items[*]}{.metadata.name}|{.spec.nodeName}|{.status.hostIP}|{.status.phase}|{.status.conditions[?(@.type=="Ready")].status}|{.metadata.deletionTimestamp}{"\n"}{end}`)
	var pods []twoPod
	for _, l := range outLines(out) {
		f := strings.Split(strings.TrimSpace(l), "|")
		if len(f) != 6 {
			continue
		}
		pods = append(pods, twoPod{name: f[0], node: f[1], address: f[2], phase: f[3], ready: f[4] == "True", going: f[5] != ""})
	}
	return pods
}

// running waits until exactly two pods of the agent run, Ready and not
// being deleted, and returns them.
func (r *twoPodsRun) running(what string) []twoPod {
	r.t.Helper()
	for deadline := time.Now().Add(twoPodsPlaced); ; time.Sleep(2 * time.Second) {
		var up, live []twoPod
		all := r.list()
		for _, p := range all {
			// A pod that ended (its machine rebooted under it: an upgrade
			// earlier in the run) stays listed as Succeeded or Failed and
			// runs nothing.
			if p.phase != "Succeeded" && p.phase != "Failed" {
				live = append(live, p)
			}
			if p.phase == "Running" && p.ready && !p.going {
				up = append(up, p)
			}
		}
		if len(up) == 2 && len(live) == 2 {
			return up
		}
		if time.Now().After(deadline) {
			r.t.Fatalf("%s: the agent does not run as two pods %s after: %+v.\nThe pods and events:\n%s", what, twoPodsPlaced, all, r.pods())
		}
	}
}

// holder is the pod that holds the agent's Lease: its identity is the pod's
// host name, which is the pod's name, and a random suffix.
func (r *twoPodsRun) holder() string {
	r.t.Helper()
	id := strings.TrimSpace(string(mustKubectl(r.t, r.a, nil, "get", "leases.coordination.k8s.io", AgentName, "--namespace", Namespace,
		"-o", "jsonpath={.spec.holderIdentity}")))
	name, _, _ := strings.Cut(id, "_")
	return name
}

// readCluster reads the cluster through the API.
func (r *twoPodsRun) readCluster(what string) client.Cluster {
	r.t.Helper()
	var c client.Cluster
	if code := r.hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+r.clusterID, nil, nil, &c); code != http.StatusOK {
		r.t.Fatalf("reading the cluster %s: %d", what, code)
	}
	return c
}

// twoPodsPlacedApart holds the Deployment as the API server keeps it (two
// replicas, a rolling update that starts the new pod first) and the two
// pods on different machines. Called right after attach, when both were
// placed together.
func twoPodsPlacedApart(t *testing.T, r *twoPodsRun) {
	r.t = t
	out := string(mustKubectl(t, r.a, nil, "get", "deployments.apps", AgentName, "--namespace", Namespace,
		"-o", `jsonpath={.spec.replicas}|{.spec.strategy.type}|{.spec.strategy.rollingUpdate.maxUnavailable}|{.spec.strategy.rollingUpdate.maxSurge}`))
	if out != "2|RollingUpdate|0|1" {
		t.Errorf("the agent's Deployment in the cluster: replicas|strategy|maxUnavailable|maxSurge = %s, want 2|RollingUpdate|0|1", out)
	}
	pods := r.running("after attach")
	if pods[0].node == pods[1].node {
		t.Errorf("both pods of the agent run on %s after attach: the scheduler did not place them apart.\nThe pods and events:\n%s", pods[0].node, r.pods())
		return
	}
	cp := map[string]bool{}
	for _, n := range r.facts.controlPlaneNodes() {
		cp[n.Address] = true
	}
	where := func(p twoPod) string {
		if cp[p.address] {
			return p.node + " (control plane)"
		}
		return p.node
	}
	t.Logf("the agent's two pods run on different machines: %s on %s, %s on %s", pods[0].name, where(pods[0]), pods[1].name, where(pods[1]))
}

// handOver is one measured hand-over.
type handOver struct {
	from, fromNode, to, toNode string
	standby                    bool
	lease, reported            time.Duration
}

// twoPodsHandOvers deletes the pod that holds the Lease, gracefully, as a
// drain or a rollout does, until handOvers hand-overs are measured and at
// least handOversPerMachine of them began on each machine. After the first,
// the machine of the pod that is deleted is cordoned for the moment of the
// delete, so that its replacement goes to the other machine and the next
// holder most often runs there: the hand-overs then begin on alternate
// machines. Each must show the next pod's report at the hub within
// handOverBound, after the hub took the old pod's hand-over, and the hub
// must never show the cluster detached (a restart says no goodbye).
func twoPodsHandOvers(t *testing.T, r *twoPodsRun) {
	r.t = t
	ctx := context.Background()
	cordoned := ""
	uncordon := func() {
		if cordoned == "" {
			return
		}
		if _, err := r.a.kubectl(ctx, nil, "uncordon", cordoned); err != nil {
			t.Errorf("THE NODE %s MAY STILL BE CORDONED: %v", cordoned, err)
			return
		}
		cordoned = ""
	}
	r.cleanup.add(uncordon)
	defer uncordon()

	var done []handOver
	per := map[string]int{}
	enough := func() bool {
		if len(done) < handOvers {
			return false
		}
		// On every machine the agent's pods ran on, and on two at least:
		// the agent places its two pods apart, on control planes first, so
		// on a larger cluster some machines never run one.
		if len(per) < 2 {
			return false
		}
		for _, n := range per {
			if n < handOversPerMachine {
				return false
			}
		}
		return true
	}
	for i := 0; i < handOversMax && !enough(); i++ {
		pods := r.running(fmt.Sprintf("before hand-over %d", i+1))
		old := r.holder()
		var oldPod, standby twoPod
		for _, p := range pods {
			if p.name == old {
				oldPod = p
			} else {
				standby = p
			}
		}
		if oldPod.name == "" {
			t.Fatalf("hand-over %d: the Lease is held by %q, which is none of the agent's running pods %+v", i+1, old, pods)
		}
		if i > 0 {
			mustKubectl(t, r.a, nil, "cordon", oldPod.node)
			cordoned = oldPod.node
		}
		before := r.readCluster("before the hand-over")
		restarted := time.Now()
		mustKubectl(t, r.a, nil, "delete", "pod", oldPod.name, "--namespace", Namespace, "--wait=true", "--timeout=120s")
		h := handOver{from: oldPod.name, fromNode: oldPod.node}
		var reported time.Time
		for deadline := restarted.Add(5 * time.Minute); ; time.Sleep(time.Second) {
			if h.to == "" {
				if now := r.holder(); now != "" && now != old {
					h.to, h.lease = now, time.Since(restarted)
					h.standby = now == standby.name
				}
			}
			c := r.readCluster("after the delete of the holder")
			if c.Attachment.State == client.AttachmentStateDetached {
				t.Fatalf("hand-over %d: the hub shows the cluster detached after a restart of the agent's pod: the agent said goodbye while its Deployment stays", i+1)
			}
			if c.Attachment.State == client.AttachmentStateConnected && c.Attachment.LastSeenAt != nil && c.Attachment.LastSeenAt.After(restarted) &&
				(before.Attachment.LastSeenAt == nil || c.Attachment.LastSeenAt.After(*before.Attachment.LastSeenAt)) && h.to != "" {
				reported = *c.Attachment.LastSeenAt
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("hand-over %d: no report of the next agent pod within 5 minutes of the delete of %s.\nThe pods and events:\n%s\nThe agent's log:\n%s\nThe hub's log:\n%s",
					i+1, oldPod.name, r.pods(), r.agentLog(), r.hub.logTail())
			}
		}
		h.reported = reported.Sub(restarted)
		uncordon()
		// The report is the new pod's: the hub took the old pod's
		// hand-over after the delete began and granted the next session
		// before the report.
		handedOver, granted := r.hub.handOverAfter(restarted)
		switch {
		case handedOver.IsZero():
			t.Errorf("hand-over %d: the hub's log has no hand-over after the delete of %s began: the old pod did not end its session", i+1, oldPod.name)
		case granted.IsZero():
			t.Errorf("hand-over %d: the hub's log has no session granted after the hand-over of %s", i+1, oldPod.name)
		case reported.Before(granted):
			t.Errorf("hand-over %d: the report the test read (%s) came before the next session was granted (%s): it is not the new pod's", i+1, reported.Format(time.RFC3339Nano), granted.Format(time.RFC3339Nano))
		}
		for _, p := range r.list() {
			if p.name == h.to {
				h.toNode = p.node
			}
		}
		took := "a new pod"
		if h.standby {
			took = "the standby"
		}
		t.Logf("hand-over %d: %s on %s deleted; %s %s on %s held the Lease %s and the hub showed its report %s after the delete (bound %s)",
			i+1, h.from, h.fromNode, took, h.to, h.toNode, h.lease.Round(100*time.Millisecond), h.reported.Round(100*time.Millisecond), handOverBound)
		if h.reported > handOverBound {
			t.Errorf("hand-over %d: the next agent pod reported %s after the delete of %s began, above %s.\nThe agent's log:\n%s\nThe hub's log:\n%s",
				i+1, h.reported.Round(100*time.Millisecond), oldPod.name, handOverBound, r.agentLog(), r.hub.logTail())
		}
		done = append(done, h)
		per[h.fromNode]++
	}
	var worst time.Duration
	standbys := 0
	for _, h := range done {
		worst = max(worst, h.reported)
		if h.standby {
			standbys++
		}
	}
	t.Logf("hand-overs: %d, by machine %v; the standby took over %d times, a new pod %d; the slowest report %s after its delete", len(done), per, standbys, len(done)-standbys, worst.Round(100*time.Millisecond))
	if !enough() {
		t.Errorf("%d hand-overs in %d tries, by machine %v: want %d, at least %d beginning on each of two machines or more the agent ran on", len(done), handOversMax, per, handOvers, handOversPerMachine)
	}
	r.running("after the hand-overs")
}

// twoPodsDrain reboots a worker that runs a pod of the agent with the
// owner's own `talosctl reboot --drain`: nothing of the agent may hold the
// drain (no disruption budget), the reboot ends within drainBound, and the
// hub keeps showing the cluster connected and shows a report after it.
func twoPodsDrain(t *testing.T, r *twoPodsRun) {
	r.t = t
	worker := r.podOnAWorker()
	if worker.Name == "" {
		return
	}
	holder := r.holder()
	t.Logf("the drain: talosctl reboot --drain of %s; the Lease is held by %s", worker.Name, holder)
	args := []string{"--talosconfig", r.a.Talosconfig}
	if r.a.TalosContext != "" {
		args = append(args, "--context", r.a.TalosContext)
	}
	args = append(args, "--nodes", worker.Address, "reboot", "--drain", "--progress", "plain")
	ctx, cancel := context.WithTimeout(context.Background(), drainBound+time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, r.a.talosctlBin(), args...)
	cmd.Env = toolEnv()
	cmd.WaitDelay = killWait
	var out strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &out
	started := time.Now()
	if err := cmd.Start(); err != nil {
		t.Fatalf("talosctl reboot --drain: %v", err)
	}
	// The hub's view while the machine reboots: never detached, never
	// silent long enough to be shown stale.
	ended := make(chan error, 1)
	go func() { ended <- cmd.Wait() }()
	states := map[string]int{}
	var err error
	for waiting := true; waiting; {
		select {
		case err = <-ended:
			waiting = false
		case <-time.After(2 * time.Second):
			states[string(r.readCluster("during the drain").Attachment.State)]++
		}
	}
	took := time.Since(started)
	printed := r.show("what talosctl reboot --drain printed", out.String())
	if err != nil || took > drainBound {
		t.Errorf("talosctl reboot --drain of %s: %v after %s (bound %s); it printed:\n%s", worker.Name, err, took.Round(time.Second), drainBound, printed)
	} else {
		t.Logf("talosctl reboot --drain of %s ended after %s (bound %s)", worker.Name, took.Round(time.Second), drainBound)
	}
	for s := range states {
		if s != string(client.AttachmentStateConnected) {
			t.Errorf("during the drain the hub showed the cluster %s (%d reads of %v)", s, states[s], states)
		}
	}
	rebooted := time.Now()
	for deadline := rebooted.Add(drainReport); ; time.Sleep(2 * time.Second) {
		c := r.readCluster("after the drain")
		if c.Attachment.State == client.AttachmentStateConnected && c.Attachment.LastSeenAt != nil && c.Attachment.LastSeenAt.After(rebooted) {
			t.Logf("after the drain the hub shows a report %s after the reboot ended; the Lease is held by %s", c.Attachment.LastSeenAt.Sub(rebooted).Round(time.Second), r.holder())
			break
		}
		if time.Now().After(deadline) {
			t.Errorf("no report of the agent within %s of the end of the drain.\nThe pods and events:\n%s\nThe agent's log:\n%s\nThe hub's log:\n%s",
				drainReport, r.pods(), r.agentLog(), r.hub.logTail())
			break
		}
	}
	// talosctl's drain cordons the node and gives it back once it is Ready.
	nodes := string(mustKubectl(t, r.a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.name}={.spec.unschedulable}/{range .status.conditions[?(@.type=="Ready")]}{.status}{end} {end}`))
	for _, n := range strings.Fields(nodes) {
		name, rest, _ := strings.Cut(n, "=")
		uns, ready, _ := strings.Cut(rest, "/")
		if uns == "true" || ready != "True" {
			t.Errorf("after the drain the node %s is cordoned %q, Ready %q", name, uns, ready)
		}
	}
	r.running("after the drain")
}

// podOnAWorker returns a worker that runs a pod of the agent, preferably
// the one that holds the Lease. When no worker runs one (the hand-overs
// can leave both pods on a control plane, and nothing spreads them again),
// it cordons every other machine and deletes the holder, so that its
// replacement goes to a worker, and gives the machines back. The observe
// mode tolerates no cordon, so the cordon steers it.
func (r *twoPodsRun) podOnAWorker() Node {
	t := r.t
	ctx := context.Background()
	var workers []Node
	for _, n := range r.facts.Nodes {
		if !n.ControlPlane {
			workers = append(workers, n)
		}
	}
	if len(workers) == 0 {
		t.Errorf("the stand has no worker: the drain is tried on none")
		return Node{}
	}
	on := func(pods []twoPod) Node {
		holder := r.holder()
		var any Node
		for _, n := range workers {
			for _, p := range pods {
				if p.address == n.Address {
					if p.name == holder {
						return n
					}
					any = n
				}
			}
		}
		return any
	}
	pods := r.running("before the drain")
	if w := on(pods); w.Name != "" {
		return w
	}
	var cordoned []string
	uncordon := func() {
		for _, n := range cordoned {
			if _, err := r.a.kubectl(ctx, nil, "uncordon", n); err != nil {
				t.Errorf("THE NODE %s MAY STILL BE CORDONED: %v", n, err)
			}
		}
		cordoned = nil
	}
	r.cleanup.add(uncordon)
	defer uncordon()
	for _, n := range r.facts.Nodes {
		if n.ControlPlane {
			mustKubectl(t, r.a, nil, "cordon", n.Name)
			cordoned = append(cordoned, n.Name)
		}
	}
	holder := r.holder()
	t.Logf("before the drain both pods of the agent run on control planes (%+v): deleting the holder %s with the control planes cordoned", pods, holder)
	mustKubectl(t, r.a, nil, "delete", "pod", holder, "--namespace", Namespace, "--wait=true", "--timeout=120s")
	pods = r.running("after moving a pod to a worker")
	uncordon()
	if w := on(pods); w.Name != "" {
		return w
	}
	t.Errorf("no worker runs a pod of the agent after the holder was deleted with the control planes cordoned (%+v): the drain is tried on none", pods)
	return Node{}
}

// drainRun says whether the run reboots a worker with talosctl's drain.
func drainRun() bool { return os.Getenv("MINOSD_E2E_DRAIN") == "1" }
