//go:build stand

package attach

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/api/client"
)

// Upgrade requests through the API (make stand-e2e-upgrade): after the
// first view, the owner switches the agent to the manage mode with
// manage.yaml, sets the cluster's setting apply to onRequest, and asks for
// three upgrade requests of every machine, with the drain on:
//
//  1. To the first version (MINOSD_E2E_UPGRADE_FIRST): called off while the
//     control plane is installing. The request ends canceled, the control
//     plane still runs its version, and no node stays cordoned.
//  2. To the first version again, with a disruption budget that holds a pod
//     on the worker: while the control plane is installing, the agent's pod
//     is deleted with no grace period; the next pod takes the run over and
//     upgrades the control plane; the worker's drain is held by the budget
//     (drainBlocked), its node is given back, the request fails
//     drainBlocked.
//  3. To the second version (MINOSD_E2E_UPGRADE_SECOND), the budget gone:
//     the control plane first, then the worker, whichever node the agent's
//     active pod is on (at its own machine it hands the run to the
//     standby): the worker's rebooting is reported and taken before it reboots, its
//     reboot ends the agent's pod, and the next pod takes the run over and
//     ends it done. Every machine runs the version in full, every node is
//     Ready and schedulable.
//
// The phase needs every machine below the first version; a worker the
// stand left on a later version is rolled back first, with talosctl
// rollback (the stand's own machine, made for this). Then the agent goes
// back to the observe mode. Nothing of a configuration is printed.

// e2eUpgradeTime is what the phase adds to the body of a line.
const e2eUpgradeTime = 70 * time.Minute

// e2eUpgradeNS is the namespace of the phase's pod and its budget.
const e2eUpgradeNS = "minosd-e2e-upgrade"

type e2eUpgradeRun struct {
	a         *Access
	hub       *e2eHub
	clusterID string
	out       string
	cleanup   *e2eCleanup
	pods      func() string
	agentLog  func() string
}

func e2eUpgrade(t *testing.T, r *e2eUpgradeRun) {
	t.Helper()
	ctx := context.Background()
	a, hub := r.a, r.hub
	base := "/api/v1alpha1/clusters/" + r.clusterID
	first, second := os.Getenv("MINOSD_E2E_UPGRADE_FIRST"), os.Getenv("MINOSD_E2E_UPGRADE_SECOND")
	if first == "" || second == "" {
		t.Fatal("the upgrade phase needs MINOSD_E2E_UPGRADE_FIRST and MINOSD_E2E_UPGRADE_SECOND")
	}
	// facts reads the machines, each with the version it runs as Talos
	// says it now.
	facts := func() *Facts {
		t.Helper()
		plan, err := a.BuildPlan(ctx)
		if err != nil {
			t.Fatalf("reading the machines: %v", err)
		}
		var all []string
		for _, n := range plan.Facts.Nodes {
			all = append(all, n.Address)
		}
		out, err := a.talosctl(ctx, all, "get", "version", "-o", "json")
		if err != nil {
			t.Fatalf("reading the machines' versions: %v", err)
		}
		versions, err := decodeResources(out)
		if err != nil {
			t.Fatalf("reading the machines' versions: %v", err)
		}
		for i := range plan.Facts.Nodes {
			plan.Facts.Nodes[i].Talos = ""
			for _, r := range versions {
				if r.Node == plan.Facts.Nodes[i].Address {
					plan.Facts.Nodes[i].Talos = r.Spec.Version
				}
			}
		}
		return plan.Facts
	}
	f := facts()
	var cp, worker Node
	for _, n := range f.Nodes {
		if n.ControlPlane && cp.Address == "" {
			cp = n
		}
		if !n.ControlPlane && worker.Address == "" {
			worker = n
		}
	}
	if cp.Address == "" || worker.Address == "" || len(f.Nodes) != 2 {
		t.Fatalf("the upgrade phase needs one control plane and one worker; the stand has %d machines", len(f.Nodes))
	}
	t.Logf("the upgrade phase begins: control plane %s on %s, worker %s on %s; first %s, second %s", cp.Address, cp.Talos, worker.Address, worker.Talos, first, second)

	// A machine left on the first version or later is rolled back to its
	// earlier slot, the worker first, once: what it booted before may be
	// the first version itself (the stand keeps whatever the last run left
	// in that slot). The steps on the first version run only when every
	// machine is below it after that; the last step needs every machine
	// below the second.
	for _, n := range []Node{worker, cp} {
		if n.Talos == "" {
			t.Fatalf("the version of %s was not read", n.Address)
		}
		// Below the second version is enough: a rollback of such a machine
		// may boot a newer slot an earlier run installed and did not boot.
		if below(n.Talos, first) || (below(n.Talos, second) && os.Getenv("MINOSD_E2E_UPGRADE_ROLLBACK") != "all") {
			continue
		}
		was := n.Talos
		t.Logf("%s runs %s, not below %s: talosctl rollback", n.Address, n.Talos, first)
		if out, err := a.talosctl(ctx, []string{n.Address}, "rollback"); err != nil {
			t.Fatalf("talosctl rollback of %s: %v: %s", n.Address, err, out)
		}
		for deadline := time.Now().Add(15 * time.Minute); ; time.Sleep(15 * time.Second) {
			if plan, err := a.BuildPlan(ctx); err == nil && health(a, plan.Facts, false) == nil {
				f = facts()
				if v := talosOf(f, n.Address); v != "" && v != was && below(v, second) {
					t.Logf("%s runs %s after its rollback, and the cluster is healthy", n.Address, v)
					break
				}
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s does not run a version below %s 15 minutes after its rollback", n.Address, second)
			}
		}
	}
	f = facts()
	for _, n := range f.Nodes {
		if n.Address == cp.Address {
			cp = n
		}
		if n.Address == worker.Address {
			worker = n
		}
	}

	observeAgain := func() error {
		if _, err := a.kubectl(ctx, nil, "--namespace", Namespace, "delete", "rolebinding,role", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		if _, err := a.kubectl(ctx, nil, "delete", "clusterrolebinding,clusterrole", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		_, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "-f", filepath.Join(r.out, FileAgent))
		return err
	}
	removeBudget := func() {
		if _, err := a.kubectl(ctx, nil, "delete", "namespace", e2eUpgradeNS, "--ignore-not-found", "--wait=true", "--timeout=180s"); err != nil {
			t.Errorf("THE NAMESPACE %s WAS NOT REMOVED: %v", e2eUpgradeNS, err)
		}
	}
	done := false
	r.cleanup.add(func() {
		if done {
			return
		}
		t.Log("cleaning up the upgrade phase: the budget's namespace, the agent back to observe, every node schedulable")
		removeBudget()
		if err := observeAgain(); err != nil {
			t.Errorf("THE AGENT MAY STILL BE IN THE MANAGE MODE: %v", err)
		}
		for _, n := range f.Nodes {
			if _, err := a.kubectl(ctx, nil, "uncordon", n.Name); err != nil {
				t.Errorf("THE NODE %s MAY STAY CORDONED: %v", n.Name, err)
			}
		}
	})

	// The owner's switch, in the cluster, and the setting.
	switched := time.Now()
	if _, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "-f", filepath.Join(r.out, FileManage)); err != nil {
		t.Fatalf("applying %s: %v", FileManage, err)
	}
	readCluster := func() client.Cluster {
		t.Helper()
		var c client.Cluster
		if code := hub.call(http.MethodGet, base, nil, nil, &c); code != http.StatusOK {
			t.Fatalf("reading the cluster: %d", code)
		}
		return c
	}
	for deadline := time.Now().Add(5 * time.Minute); readCluster().Attachment.Mode != client.Manage; time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("the hub does not show the manage mode 5 minutes after manage.yaml.\nThe pods:\n%s\nThe agent's log:\n%s", r.pods(), r.agentLog())
		}
	}
	t.Logf("the hub shows the manage mode %s after manage.yaml was applied", time.Since(switched).Round(time.Second))
	if c := readCluster(); c.Apply == nil || *c.Apply != client.OnRequest {
		var replaced client.Cluster
		if code := hub.callWith(http.MethodPut, base, client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptrTo(client.OnRequest)},
			&replaced, "If-Match", `"`+c.Etag+`"`); code != http.StatusOK {
			t.Fatalf("setting apply to onRequest: %d", code)
		}
	}

	// create asks for an upgrade of every machine; the agent must have said
	// in its session that it runs them (the hub refuses with
	// agentCannotUpgrade until it has).
	create := func(what, to string, timeout int32) client.UpgradeRequest {
		t.Helper()
		body := client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: to, Drain: ptrTo(true), DrainTimeoutSeconds: ptrTo(timeout)}
		for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
			var raw json.RawMessage
			code := hub.callWith(http.MethodPost, base+"/upgrade-requests", body, &raw)
			if code/100 == 2 {
				var ur client.UpgradeRequest
				if err := json.Unmarshal(raw, &ur); err != nil {
					t.Fatalf("%s: the answer cannot be read", what)
				}
				t.Logf("%s: request %s to %s made", what, ur.Id, to)
				return ur
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the request is refused with %d after 5 minutes: %s\nThe agent's log:\n%s\nThe hub's log:\n%s", what, code, raw, r.agentLog(), hub.logTail())
			}
		}
	}
	read := func(id string) client.UpgradeRequest {
		t.Helper()
		var ur client.UpgradeRequest
		if code := hub.call(http.MethodGet, base+"/upgrade-requests/"+id, nil, nil, &ur); code != http.StatusOK {
			t.Fatalf("reading the request: %d", code)
		}
		return ur
	}
	machine := func(ur client.UpgradeRequest, addr string) *client.MachineUpgradeProgress {
		for i := range ur.Machines {
			if ur.Machines[i].Machine == addr {
				return &ur.Machines[i]
			}
		}
		return nil
	}
	describe := func(ur client.UpgradeRequest) string {
		var ms []string
		for _, m := range ur.Machines {
			reason, from := "", ""
			if m.Reason != nil {
				reason = " " + *m.Reason
			}
			if m.FromVersion != nil {
				from = " from " + *m.FromVersion
			}
			ms = append(ms, fmt.Sprintf("%s (control plane %v) %s%s%s", m.Machine, m.ControlPlane, m.State, reason, from))
		}
		why := ""
		if ur.Reason != nil {
			why = " " + string(*ur.Reason)
		}
		return fmt.Sprintf("%s%s; %s", ur.State, why, strings.Join(ms, "; "))
	}
	// watch follows the request to its end, says each change, and calls
	// on with each reading until it returns true once.
	watch := func(what, id string, limit time.Duration, on func(client.UpgradeRequest) bool) client.UpgradeRequest {
		t.Helper()
		began, last, fired := time.Now(), "", false
		// Read every second: a control plane whose installer is pulled
		// already passes from installing to rebooting within seconds.
		for deadline := began.Add(limit); ; time.Sleep(time.Second) {
			ur := read(id)
			if d := describe(ur); d != last {
				t.Logf("%s, +%s: %s", what, time.Since(began).Round(time.Second), d)
				last = d
			}
			if on != nil && !fired {
				fired = on(ur)
			}
			switch ur.State {
			case client.UpgradeDone, client.UpgradeFailed, client.UpgradeCanceled:
				return ur
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: the request is %s after %s.\nThe pods:\n%s\nThe agent's log:\n%s\nThe hub's log:\n%s", what, ur.State, limit, r.pods(), r.agentLog(), hub.logTail())
			}
		}
	}
	schedulable := func(what string) {
		t.Helper()
		out := mustKubectl(t, a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.name}={.spec.unschedulable}/{range .status.conditions[?(@.type=="Ready")]}{.status}{end} {end}`)
		for _, n := range strings.Fields(string(out)) {
			name, rest, _ := strings.Cut(n, "=")
			uns, ready, _ := strings.Cut(rest, "/")
			if uns == "true" {
				t.Errorf("%s: the node %s is cordoned", what, name)
			}
			if ready != "True" {
				t.Errorf("%s: the node %s is not Ready (%s)", what, name, ready)
			}
		}
		t.Logf("%s: nodes %s", what, strings.TrimSpace(string(out)))
	}
	// agentPod is the pod of the agent that holds its Lease, of the two it
	// runs as, and the address of its machine; empty when none is read.
	agentPod := func() (name, node string) {
		holder := strings.TrimSpace(string(mustKubectl(t, a, nil, "get", "leases.coordination.k8s.io", AgentName, "--namespace", Namespace,
			"-o", "jsonpath={.spec.holderIdentity}")))
		out := mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName,
			"-o", `jsonpath={range .items[*]}{.metadata.name} {.status.hostIP}{"\n"}{end}`)
		for _, l := range outLines(out) {
			if f := strings.Fields(l); len(f) == 2 && holder != "" && strings.HasPrefix(holder, f[0]+"_") {
				return f[0], f[1]
			}
		}
		return "", ""
	}

	killed := ""
	firstSteps := below(cp.Talos, first) && below(worker.Talos, first)
	if !firstSteps {
		t.Logf("the steps on %s are left out: the control plane runs %s and the worker %s after the rollbacks", first, cp.Talos, worker.Talos)
	}
	if firstSteps {
		// 1. A stop mid-run.
		ur := create("a stop mid-run", first, 600)
		ur = watch("a stop mid-run", ur.Id, 20*time.Minute, func(ur client.UpgradeRequest) bool {
			if m := machine(ur, cp.Address); m != nil && (m.State == client.MachineUpgradeInstalling || m.State == client.MachineUpgradeInstalled) {
				if code := hub.call(http.MethodPost, base+"/upgrade-requests/"+ur.Id+"/cancel", nil, nil, nil); code/100 != 2 {
					t.Errorf("a stop mid-run: the cancel: %d", code)
				}
				t.Logf("a stop mid-run: canceled while the control plane was %s", m.State)
				return true
			}
			return false
		})
		if ur.State != client.UpgradeCanceled {
			t.Errorf("a stop mid-run: the request ended %s, want canceled", describe(ur))
		}
		if v := talosOf(facts(), cp.Address); v != cp.Talos {
			t.Errorf("a stop mid-run: the control plane runs %s, want %s (not rebooted)", v, cp.Talos)
		}
		schedulable("after the stop")

		// 2. A budget that holds the worker's drain, and the agent's pod
		// deleted while the control plane is installed: the session that
		// takes the run over pauses on the worker with the budget's pod
		// named, the resume picks it, and the worker ends done.
		budget := fmt.Sprintf(`apiVersion: v1
kind: Namespace
metadata:
  name: %[1]s
---
apiVersion: apps/v1
kind: Deployment
metadata:
  name: minosd-e2e-held
  namespace: %[1]s
spec:
  replicas: 1
  selector:
    matchLabels: {app: minosd-e2e-held}
  template:
    metadata:
      labels: {app: minosd-e2e-held}
    spec:
      nodeSelector: {kubernetes.io/hostname: %[2]s}
      securityContext: {runAsNonRoot: true, runAsUser: 65532, seccompProfile: {type: RuntimeDefault}}
      containers:
        - name: pause
          image: registry.k8s.io/pause:3.10
          securityContext: {allowPrivilegeEscalation: false, capabilities: {drop: [ALL]}}
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata:
  name: minosd-e2e-held
  namespace: %[1]s
spec:
  minAvailable: 1
  selector:
    matchLabels: {app: minosd-e2e-held}
`, e2eUpgradeNS, worker.Name)
		mustKubectl(t, a, []byte(budget), "apply", "-f", "-")
		mustKubectl(t, a, nil, "--namespace", e2eUpgradeNS, "rollout", "status", "deployment/minosd-e2e-held", "--timeout=300s")
		ur = create("a held drain and a takeover", first, 60)
		var picked string
		ur = watch("a held drain and a takeover", ur.Id, 45*time.Minute, func(ur client.UpgradeRequest) bool {
			if m := machine(ur, cp.Address); killed == "" && m != nil && (m.State == client.MachineUpgradeInstalling || m.State == client.MachineUpgradeInstalled ||
				m.State == client.MachineUpgradeDraining || m.State == client.MachineUpgradeCordoned) {
				pod, node := agentPod()
				if pod == "" {
					return false
				}
				if _, err := a.kubectl(ctx, nil, "--namespace", Namespace, "delete", "pod", pod, "--grace-period=0", "--force"); err != nil {
					t.Errorf("deleting the agent's pod: %v", err)
				}
				killed = pod
				t.Logf("a held drain and a takeover: the agent's pod %s on %s deleted with no grace period while the control plane was %s", pod, node, m.State)
				return false
			}
			// The held drain pauses the request on the worker with the
			// budget's pod named; the resume picks it.
			if ur.State != client.UpgradePaused || ur.PausedFor == nil || *ur.PausedFor != client.UpgradePausedForDrainHeld {
				return false
			}
			m := machine(ur, worker.Address)
			if m == nil || m.Holds == nil || len(*m.Holds) != 1 || !strings.HasPrefix((*m.Holds)[0].Pod, "minosd-e2e-held-") || (*m.Holds)[0].Namespace != e2eUpgradeNS {
				t.Errorf("a held drain and a takeover: paused with the holds %s, want the pod of minosd-e2e-held on the worker", describe(ur))
				return true
			}
			h := (*m.Holds)[0]
			if cp := machine(ur, cp.Address); cp == nil || cp.State != client.MachineUpgradeDone {
				t.Errorf("a held drain and a takeover: paused on the worker before the control plane was done: %s", describe(ur))
			}
			body := client.UpgradeResume{DeletePods: &[]client.PodPick{{Namespace: h.Namespace, Pod: h.Pod, PodUid: h.PodUid}}}
			var raw json.RawMessage
			if code := hub.callWith(http.MethodPost, base+"/upgrade-requests/"+ur.Id+"/resume", body, &raw); code != http.StatusOK {
				t.Errorf("a held drain and a takeover: the resume that picks %s/%s: %d %s", h.Namespace, h.Pod, code, raw)
			}
			picked = h.PodUid
			t.Logf("a held drain and a takeover: paused on the worker for %s/%s; resumed with it picked", h.Namespace, h.Pod)
			return true
		})
		if killed == "" {
			t.Error("a held drain and a takeover: the agent's pod was never deleted mid-run")
		}
		if picked == "" {
			t.Errorf("a held drain and a takeover: never paused on the held drain: %s", describe(ur))
		}
		if ur.State != client.UpgradeDone {
			t.Errorf("a held drain and a takeover: %s, want done", describe(ur))
		}
		if m := machine(ur, cp.Address); m == nil || m.State != client.MachineUpgradeDone {
			t.Errorf("a held drain and a takeover: the control plane did not end done after the takeover")
		}
		if m := machine(ur, worker.Address); m == nil || m.State != client.MachineUpgradeDone {
			t.Errorf("a held drain and a takeover: the worker did not end done after the pick")
		}
		if ur.PodDeletions == nil || len(*ur.PodDeletions) != 1 || (*ur.PodDeletions)[0].PodUid != picked {
			t.Errorf("a held drain and a takeover: the request's pod deletions do not name the pick")
		}
		uids := string(mustKubectl(t, a, nil, "--namespace", e2eUpgradeNS, "get", "pods", "-o", "jsonpath={.items[*].metadata.uid}"))
		if picked != "" && strings.Contains(uids, picked) {
			t.Errorf("a held drain and a takeover: the picked pod %s is still there", picked)
		}
		f = facts()
		if v := talosOf(f, cp.Address); v != first {
			t.Errorf("a held drain and a takeover: the control plane runs %s, want %s", v, first)
		}
		if v := talosOf(f, worker.Address); v != first {
			t.Errorf("a held drain and a takeover: the worker runs %s, want %s", v, first)
		}
		schedulable("after the held drain (the worker given back)")
		if strings.Contains(r.agentLog(), "takeover") {
			t.Log("the agent's log names the takeover")
		}
		removeBudget()
	}

	// 3. Every machine to the second version: the control plane, then the
	// worker. When the control plane is
	// installed, the agent's pod is deleted with no grace period (unless
	// step 2 did it): the next pod takes the run over. The worker's reboot
	// ends the agent's pod; the next one comes back to the cordoned worker
	// (the manage Deployment tolerates a cordon), takes the run over and
	// gives the node back.
	// The Lease's holder is moved to the control plane first, so that the
	// run comes to its own machine first and hands the run to the standby
	// on the worker (a graceful delete hands the Lease over).
	onCP := false
	for i := 0; i < 4 && !onCP; i++ {
		pod, node := agentPod()
		if node == cp.Address {
			t.Logf("every machine: the agent's holder %s runs on the control plane", pod)
			onCP = true
			break
		}
		if pod != "" {
			mustKubectl(t, a, nil, "--namespace", Namespace, "delete", "pod", pod)
			t.Logf("every machine: the agent's holder %s on %s deleted, so that the holder runs on the control plane", pod, node)
		}
		for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(5 * time.Second) {
			if p, _ := agentPod(); p != "" && p != pod {
				break
			}
		}
	}
	if !onCP {
		t.Fatal("every machine: the agent's holder could not be moved to the control plane")
	}
	// A standby must be Ready on the worker before the request: a pod
	// replaced while the holder moved may have been placed beside it.
	standbyOnWorker := func() (ok bool, seen string) {
		holder, _ := agentPod()
		out := mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName,
			"-o", `jsonpath={range .items[*]}{.metadata.name} {.status.hostIP} {.status.conditions[?(@.type=="Ready")].status} {.metadata.deletionTimestamp}{"\n"}{end}`)
		seen = strings.Join(outLines(out), "; ")
		for _, l := range outLines(out) {
			if f := strings.Fields(l); len(f) == 3 && f[0] != holder && f[1] == worker.Address && f[2] == "True" {
				return true, seen
			}
		}
		return false, seen
	}
	for end := time.Now().Add(6 * time.Minute); ; time.Sleep(5 * time.Second) {
		ok, seen := standbyOnWorker()
		if ok {
			t.Logf("every machine: a standby is Ready on the worker: %s", seen)
			break
		}
		if time.Now().After(end) {
			t.Fatalf("every machine: no standby Ready on the worker: %s", seen)
		}
		// A standby beside the holder is moved: the anti-affinity places
		// its replacement on the worker.
		holder, _ := agentPod()
		for _, l := range outLines([]byte(strings.ReplaceAll(seen, "; ", "\n"))) {
			if f := strings.Fields(l); len(f) == 3 && f[0] != holder && f[1] == cp.Address && f[2] == "True" {
				mustKubectl(t, a, nil, "--namespace", Namespace, "delete", "pod", f[0])
				t.Logf("every machine: the standby %s beside the holder on the control plane deleted", f[0])
			}
		}
	}
	ur := create("every machine", second, 600)
	kill := func(ur client.UpgradeRequest) bool {
		if killed != "" || os.Getenv("MINOSD_E2E_UPGRADE_KILL") == "0" {
			return true
		}
		if m := machine(ur, cp.Address); m != nil && (m.State == client.MachineUpgradeInstalling || m.State == client.MachineUpgradeInstalled ||
			m.State == client.MachineUpgradeDraining || m.State == client.MachineUpgradeCordoned) {
			pod, node := agentPod()
			if pod == "" {
				return false
			}
			if _, err := a.kubectl(ctx, nil, "--namespace", Namespace, "delete", "pod", pod, "--grace-period=0", "--force"); err != nil {
				t.Errorf("deleting the agent's pod: %v", err)
			}
			killed = pod
			t.Logf("every machine: the agent's pod %s on %s deleted with no grace period while the control plane was %s", pod, node, m.State)
			return true
		}
		return false
	}
	// Each machine's begin, with the node the Lease's holder ran on then:
	// read before the kill, so a holder replaced by it is not counted.
	var begins []upgradeBegin
	seen := map[string]bool{}
	record := func(ur client.UpgradeRequest) {
		var pending []string
		for _, m := range ur.Machines {
			if m.State == client.MachineUpgradePending {
				pending = append(pending, m.Machine)
			}
		}
		for _, m := range ur.Machines {
			switch m.State {
			case client.MachineUpgradePending, client.MachineUpgradeNotChosen, client.MachineUpgradeAlreadyAt, client.MachineUpgradeChecking:
				continue
			}
			if seen[m.Machine] {
				continue
			}
			seen[m.Machine] = true
			_, holder := agentPod()
			begins = append(begins, upgradeBegin{machine: m.Machine, holder: holder, pending: pending})
			t.Logf("every machine: %s began (%s) with the agent's holder on %q and %v pending", m.Machine, m.State, holder, pending)
		}
	}
	ur = watch("every machine", ur.Id, 60*time.Minute, func(ur client.UpgradeRequest) bool {
		record(ur)
		kill(ur)
		return false
	})
	if killed == "" && os.Getenv("MINOSD_E2E_UPGRADE_KILL") != "0" {
		t.Error("the agent's pod was never deleted while the control plane was installed")
	}
	if ur.State != client.UpgradeDone {
		t.Errorf("every machine: %s, want done", describe(ur))
	}
	// No machine begins on the holder's node while another is pending,
	// judged at each begin against the node the holder ran on then: the run
	// is handed to the standby first, or, with none ready, the holder's own
	// machine is put off to the end.
	if len(ur.Machines) != 2 || len(begins) != 2 {
		t.Errorf("every machine: %d machines, %d begins seen: %s", len(ur.Machines), len(begins), describe(ur))
	}
	if err := ownMachineLast(begins); err != nil {
		t.Errorf("every machine: %v", err)
	}
	// With two pods the order is the natural one, the control plane first,
	// though the holder ran on it when the request was made: with the check
	// above (no begin on the holder's node while another is pending) this
	// holds only when the run was handed to the standby on the worker.
	if len(begins) > 0 && begins[0].machine != cp.Address {
		t.Errorf("every machine: %s began first, want the control plane %s", begins[0].machine, cp.Address)
	}
	if strings.Contains(r.agentLog(), "handing the upgrade request over") {
		t.Log("the agent's log names a hand-over at its own machine")
	}
	for _, m := range ur.Machines {
		if m.State != client.MachineUpgradeDone || m.InstalledDigest == nil || !strings.HasPrefix(*m.InstalledDigest, "sha256:") ||
			m.FromVersion == nil || !below(*m.FromVersion, second) {
			t.Errorf("every machine: %s ended %s without its installed digest", m.Machine, m.State)
		}
	}
	f = facts()
	for _, n := range f.Nodes {
		if n.Talos != second {
			t.Errorf("every machine: %s runs %s, want %s", n.Address, n.Talos, second)
		}
	}
	if err := health(a, f, false); err != nil {
		t.Errorf("talosctl health after the upgrade: %v", err)
	}
	schedulable("after every machine")

	if err := observeAgain(); err != nil {
		t.Errorf("THE AGENT MAY STILL BE IN THE MANAGE MODE: %v", err)
	}
	done = true
}

// talosOf is the version the machine of the address runs.
func talosOf(f *Facts, addr string) string {
	for _, n := range f.Nodes {
		if n.Address == addr {
			return n.Talos
		}
	}
	return ""
}

// below says whether the Talos version v is older than w, by semantic
// versioning (v1.14.10 is newer than v1.14.9); an unreadable one is not.
func below(v, w string) bool {
	return semver.IsValid(v) && semver.IsValid(w) && semver.Compare(v, w) < 0
}
