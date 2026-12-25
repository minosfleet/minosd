//go:build stand

package attach

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// Upgrade requests of Kubernetes through the API (make stand-e2e-kube):
// after the first view, the owner switches the agent to the manage mode
// with manage.yaml, sets the cluster's setting apply to onRequest, and asks
// for two upgrade requests of kind kubernetes to MINOSD_E2E_KUBE_TO, on a
// stand of one control plane and one worker that run a lower patch of the
// same minor:
//
//  1. A gate that fails. The agent's pod is moved to the control plane for
//     this request (a toleration and a node selector the phase adds and
//     takes away), so that the control plane is its own machine: its
//     apiserver, controller manager, scheduler and kube-proxy field move
//     first (the agent loses its Lease while its own apiserver restarts and
//     takes the run over in the same pod), then the worker's kubelet, then
//     its own. When the worker's kubelet is being changed, the worker's
//     network link is cut at its virtual machine
//     (MINOSD_E2E_KUBE_CUT, the QEMU monitor of the worker) until the
//     agent's gates have given up: the agent does not confirm the try,
//     Talos takes it back, and the request ends failed gateFailed with the
//     worker failed tryRolledBack, its kubelet on the version before and
//     the control plane's static pods on the version.
//     A stand without that monitor, a cluster in Docker, has this one left out.
//  2. Every machine, with the drain: the agent's pod back on the worker,
//     the control plane's kubelet, then the worker, its own machine, last. The request ends done, every kubelet and static pod runs the
//     version, every node is Ready and schedulable.
//
// The second request ends with the agent's sync of the bootstrap
// manifests: the kube-proxy DaemonSet runs the version, and
// `talosctl upgrade-k8s --to` the version `--dry-run` finds every manifest
// unchanged and no diff line (only the counts are printed, never a diff or
// an object's name). The first request, which stopped, syncs none. Then the
// agent goes back to the observe mode. Nothing of a configuration is
// printed.

// e2eKubeTime is what the phase adds to the body of a line.
const e2eKubeTime = 60 * time.Minute

type e2eKubeRun struct {
	a         *Access
	hub       *e2eHub
	clusterID string
	out       string
	cleanup   *e2eCleanup
	pods      func() string
	agentLog  func() string
	// show is a text for the test's log, or, when it holds a key or a token
	// of the run, words that say so.
	show func(where, text string) string
}

// e2eKubeAgentOnCP is the JSON patch that moves the agent's pod to a
// control plane, after the n tolerations its Deployment holds.
func e2eKubeAgentOnCP() string {
	return `[{"op":"add","path":"/spec/template/spec/tolerations/-","value":{"key":"node-role.kubernetes.io/control-plane","operator":"Exists","effect":"NoSchedule"}},` +
		`{"op":"add","path":"/spec/template/spec/nodeSelector","value":{"node-role.kubernetes.io/control-plane":""}}]`
}

// e2eKubeAgentBack takes e2eKubeAgentOnCP away again: the toleration at
// index n, tested first, and the node selector.
func e2eKubeAgentBack(n int) string {
	return fmt.Sprintf(`[{"op":"test","path":"/spec/template/spec/tolerations/%[1]d/key","value":"node-role.kubernetes.io/control-plane"},`+
		`{"op":"remove","path":"/spec/template/spec/tolerations/%[1]d"},{"op":"remove","path":"/spec/template/spec/nodeSelector"}]`, n)
}

// e2eKubeLink sets the network link of a QEMU machine through its human
// monitor socket: on or off.
func e2eKubeLink(monitor string, on bool) error {
	c, err := net.DialTimeout("unix", monitor, 5*time.Second)
	if err != nil {
		return err
	}
	defer c.Close() //nolint:errcheck // the command was sent or not; the caller reads the machine
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	state := "off"
	if on {
		state = "on"
	}
	if _, err := fmt.Fprintf(c, "set_link net0 %s\n", state); err != nil {
		return err
	}
	// The monitor echoes the command and a prompt; an error is a line of
	// its own after the echo.
	r := bufio.NewReader(c)
	var got []string
	for i := 0; i < 8; i++ {
		line, err := r.ReadString('\n')
		got = append(got, strings.TrimSpace(line))
		if err != nil {
			break
		}
		if strings.Contains(line, "set_link net0") {
			// Read what follows the echo, if anything, briefly.
			_ = c.SetReadDeadline(time.Now().Add(time.Second))
		}
	}
	for _, l := range got {
		if strings.Contains(l, "not found") || strings.Contains(l, "Error") || strings.Contains(l, "unknown command") {
			return fmt.Errorf("the monitor answered %q", l)
		}
	}
	return nil
}

func e2eKube(t *testing.T, r *e2eKubeRun) {
	t.Helper()
	ctx := context.Background()
	a, hub := r.a, r.hub
	base := "/api/v1alpha1/clusters/" + r.clusterID
	to, monitor := os.Getenv("MINOSD_E2E_KUBE_TO"), os.Getenv("MINOSD_E2E_KUBE_CUT")
	if to == "" {
		t.Fatal("the Kubernetes phase needs MINOSD_E2E_KUBE_TO")
	}
	// A cluster in Docker has no monitor, and no link to cut: the first
	// request is left out there, and said to be. Only where the caller says
	// so (MINOSD_E2E_NO_LINK), and the machine must bear it out: on a
	// virtual machine a monitor that was forgotten fails the run.
	noLink := os.Getenv("MINOSD_E2E_NO_LINK") != ""
	if noLink == (monitor != "") {
		t.Fatal("the Kubernetes phase needs MINOSD_E2E_KUBE_CUT, or MINOSD_E2E_NO_LINK where the machines have no link to cut, and not both")
	}
	setLink := func(on bool) error {
		if monitor == "" {
			return nil
		}
		return e2eKubeLink(monitor, on)
	}
	if monitor != "" {
		if _, err := os.Stat(monitor); err != nil {
			t.Fatalf("the worker's monitor socket: %v", err)
		}
	}
	plan, err := a.BuildPlan(ctx)
	if err != nil {
		t.Fatalf("reading the machines: %v", err)
	}
	var cp, worker Node
	for _, n := range plan.Facts.Nodes {
		if n.ControlPlane && cp.Address == "" {
			cp = n
		}
		if !n.ControlPlane && worker.Address == "" {
			worker = n
		}
	}
	if cp.Address == "" || worker.Address == "" || len(plan.Facts.Nodes) != 2 {
		t.Fatalf("the Kubernetes phase needs one control plane and one worker; the stand has %d machines", len(plan.Facts.Nodes))
	}
	// kubelets reads each node's kubelet version, Ready and schedulable.
	type nodeState struct{ version, ready, unschedulable string }
	kubelets := func() map[string]nodeState {
		t.Helper()
		out := mustKubectl(t, a, nil, "get", "nodes", "-o",
			`jsonpath={range .items[*]}{.metadata.name} {.status.nodeInfo.kubeletVersion} {range .status.conditions[?(@.type=="Ready")]}{.status}{end} {.spec.unschedulable}{"\n"}{end}`)
		m := map[string]nodeState{}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			f := strings.Fields(line)
			if len(f) < 3 {
				continue
			}
			s := nodeState{version: f[1], ready: f[2]}
			if len(f) > 3 {
				s.unschedulable = f[3]
			}
			m[f[0]] = s
		}
		return m
	}
	// staticImages is the image of each control-plane static pod's mirror
	// on the control plane: kube-apiserver, kube-controller-manager,
	// kube-scheduler.
	staticImages := func() map[string]string {
		t.Helper()
		m := map[string]string{}
		for _, c := range []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler"} {
			out, err := a.kubectl(ctx, nil, "--namespace", "kube-system", "get", "pod", c+"-"+cp.Name, "-o", "jsonpath={.spec.containers[0].image}")
			if err != nil {
				m[c] = "unread"
				continue
			}
			m[c] = strings.TrimSpace(string(out))
		}
		return m
	}
	start := kubelets()
	from := start[cp.Name].version
	if from == "" || start[worker.Name].version != from || !below(from, to) {
		t.Fatalf("the Kubernetes phase needs both kubelets on one version below %s: %v", to, start)
	}
	t.Logf("the Kubernetes phase begins: control plane %s, worker %s, kubelets %s, to %s; static pods %v", cp.Address, worker.Address, from, to, staticImages())

	observeAgain := func() error {
		if _, err := a.kubectl(ctx, nil, "--namespace", Namespace, "delete", "rolebinding,role", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		if _, err := a.kubectl(ctx, nil, "delete", "clusterrolebinding,clusterrole", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		// The phase's own patches of the placement own its fields still.
		_, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "--force-conflicts", "-f", r.out+"/"+FileAgent)
		return err
	}
	tolerations := func() int {
		out := mustKubectl(t, a, nil, "--namespace", Namespace, "get", "deployment", AgentName, "-o", "json")
		var d struct {
			Spec struct {
				Template struct {
					Spec struct {
						Tolerations []json.RawMessage `json:"tolerations"`
					} `json:"spec"`
				} `json:"template"`
			} `json:"spec"`
		}
		if err := json.Unmarshal(out, &d); err != nil {
			t.Fatalf("reading the agent's Deployment: %v", err)
		}
		return len(d.Spec.Template.Spec.Tolerations)
	}
	moved := -1
	agentBack := func() error {
		if moved < 0 {
			return nil
		}
		if _, err := a.kubectl(ctx, nil, "--namespace", Namespace, "patch", "deployment", AgentName, "--type=json", "-p", e2eKubeAgentBack(moved)); err != nil {
			return err
		}
		moved = -1
		return nil
	}
	done := false
	r.cleanup.add(func() {
		if done {
			return
		}
		t.Log("cleaning up the Kubernetes phase: the worker's link on, the agent's placement and the observe mode back, every node schedulable")
		if err := setLink(true); err != nil {
			t.Errorf("THE WORKER'S NETWORK LINK MAY STAY CUT: %v", err)
		}
		if err := agentBack(); err != nil {
			t.Errorf("THE AGENT'S DEPLOYMENT MAY KEEP THE PHASE'S PLACEMENT: %v", err)
		}
		if err := observeAgain(); err != nil {
			t.Errorf("THE AGENT MAY STILL BE IN THE MANAGE MODE: %v", err)
		}
		for _, n := range plan.Facts.Nodes {
			if _, err := a.kubectl(ctx, nil, "uncordon", n.Name); err != nil {
				t.Errorf("THE NODE %s MAY STAY CORDONED: %v", n.Name, err)
			}
		}
	})

	// The owner's switch, in the cluster, and the setting.
	switched := time.Now()
	if _, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "-f", r.out+"/"+FileManage); err != nil {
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

	// agentPod is the running pod of the agent that holds its Lease, of
	// the two it runs as, and the address of its machine.
	agentPod := func() (name, node string) {
		holder := strings.TrimSpace(string(mustKubectl(t, a, nil, "get", "leases.coordination.k8s.io", AgentName, "--namespace", Namespace,
			"-o", "jsonpath={.spec.holderIdentity}")))
		out := mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName,
			"-o", `jsonpath={range .items[*]}{.metadata.name} {.status.hostIP} {.status.phase} {.metadata.deletionTimestamp}{"\n"}{end}`)
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			f := strings.Fields(line)
			if len(f) == 3 && f[2] == "Running" && holder != "" && strings.HasPrefix(holder, f[0]+"_") {
				return f[0], f[1]
			}
		}
		return "", ""
	}
	// placed waits for the agent's pod that holds the Lease to run on the
	// node of the address (any node for ""), with the manage mode shown
	// again.
	placed := func(what, addr string) {
		t.Helper()
		mustKubectl(t, a, nil, "--namespace", Namespace, "rollout", "status", "deployment/"+AgentName, "--timeout=300s")
		for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(3 * time.Second) {
			if _, node := agentPod(); node != "" && (addr == "" || node == addr) && readCluster().Attachment.Mode == client.Manage {
				t.Logf("%s: the agent's pod that holds the Lease runs on %s", what, node)
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%s: no agent pod on %s 5 minutes after the rollout.\nThe pods:\n%s", what, addr, r.pods())
			}
		}
	}

	create := func(what string, drain, steps bool) client.UpgradeRequest {
		t.Helper()
		body := client.UpgradeRequestCreate{Kind: client.UpgradeKindKubernetes, ToVersion: to, Drain: ptrTo(drain), DrainTimeoutSeconds: ptrTo(int32(300))}
		if steps {
			body.PauseAfterEachStep = ptrTo(true)
		}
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
		if ur.RefusedBecause != nil {
			why += " (" + *ur.RefusedBecause + ")"
		}
		if mf := ur.Manifests; mf != nil {
			r := ""
			if mf.Reason != nil {
				r = " " + *mf.Reason
			}
			ms = append(ms, fmt.Sprintf("manifests %s%s", mf.State, r))
		}
		return fmt.Sprintf("%s%s; %s", ur.State, why, strings.Join(ms, "; "))
	}
	watch := func(what, id string, limit time.Duration, on func(client.UpgradeRequest)) client.UpgradeRequest {
		t.Helper()
		began, last := time.Now(), ""
		for deadline := began.Add(limit); ; time.Sleep(time.Second) {
			ur := read(id)
			if d := describe(ur); d != last {
				t.Logf("%s, +%s: %s", what, time.Since(began).Round(time.Second), d)
				last = d
			}
			if on != nil {
				on(ur)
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
	healthy := func(what string, want map[string]string) {
		t.Helper()
		var last map[string]nodeState
		for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
			last = kubelets()
			ok := len(last) == 2
			for name, s := range last {
				if s.ready != "True" || s.unschedulable == "true" || (want[name] != "" && s.version != want[name]) {
					ok = false
				}
			}
			if ok {
				t.Logf("%s: nodes %v", what, last)
				return
			}
			if time.Now().After(deadline) {
				t.Errorf("%s: the nodes are not Ready, schedulable and on %v after 5 minutes: %v", what, want, last)
				return
			}
		}
	}

	// What went wrong, or took long, is in logs that go with the stand. A
	// test that is stopped by a Fatal has them written too.
	logs := func() {
		e2eControlPlaneLogs(ctx, t, a, cp.Address, r.show)
		t.Logf("the agent's log:\n%s", r.agentLog())
	}
	defer func() {
		if t.Failed() {
			logs()
		}
	}()

	// 1. A gate that fails, with the agent on the control plane.
	moved = tolerations()
	mustKubectl(t, a, nil, "--namespace", Namespace, "patch", "deployment", AgentName, "--type=json", "-p", e2eKubeAgentOnCP())
	placed("a gate that fails", cp.Address)
	if monitor == "" {
		if _, err := physicalAddress(ctx, a, worker.Address); !errors.Is(err, errNoPhysicalLink) {
			t.Fatalf("MINOSD_E2E_NO_LINK is set, and %s is not a machine without a physical link: %v", worker.Name, err)
		}
		t.Log("NOT TESTED: a gate that fails; the worker has no link of its own that can be cut")
	} else {
		var cutAt, restoredAt time.Time
		ur := create("a gate that fails", false, false)
		ur = watch("a gate that fails", ur.Id, 40*time.Minute, func(ur client.UpgradeRequest) {
			m := machine(ur, worker.Address)
			switch {
			case cutAt.IsZero() && m != nil && m.State == client.MachineUpgradeUpgradingKubelet:
				// The state is said before the try is sent: the cut waits for
				// the agent's line that it tries the worker's kubelet, and five
				// seconds more, so that the try has reached the worker and its
				// new kubelet cannot have passed three reads of the gates.
				logs, _ := a.kubectl(ctx, nil, "--namespace", Namespace, "logs", "deployment/"+AgentName, "--since=30s")
				tried := false
				for _, line := range strings.Split(string(logs), "\n") {
					if strings.Contains(line, "trying a field's change") && strings.Contains(line, worker.Address) && strings.Contains(line, "kubelet") {
						tried = true
					}
				}
				if !tried {
					return
				}
				time.Sleep(5 * time.Second)
				if err := setLink(false); err != nil {
					t.Fatalf("cutting the worker's link: %v", err)
				}
				cutAt = time.Now()
				t.Logf("a gate that fails: the worker's link cut 5 seconds after the agent tried its kubelet")
			case !cutAt.IsZero() && restoredAt.IsZero() && time.Since(cutAt) > 4*time.Minute+30*time.Second:
				// The agent's gates give up a minute before the worker's
				// five-minute window ends; Talos takes the try back at its
				// end, which the agent waits for up to 90 seconds more.
				if err := setLink(true); err != nil {
					t.Fatalf("restoring the worker's link: %v", err)
				}
				restoredAt = time.Now()
				t.Logf("a gate that fails: the worker's link restored %s after the cut", restoredAt.Sub(cutAt).Round(time.Second))
			}
		})
		if cutAt.IsZero() {
			t.Error("a gate that fails: the worker's kubelet was never seen being changed")
		}
		if restoredAt.IsZero() {
			if err := setLink(true); err != nil {
				t.Fatalf("restoring the worker's link: %v", err)
			}
			t.Errorf("a gate that fails: the request ended %s after the cut, before the gates could give up", time.Since(cutAt).Round(time.Second))
		}
		if ur.Reason != nil && *ur.Reason == client.UpgradeReasonRefused {
			// Refused before any machine: nothing after it can be judged.
			t.Fatalf("a gate that fails: %s, want failed gateFailed.\nThe agent's log:\n%s", describe(ur), r.agentLog())
		}
		if ur.State != client.UpgradeFailed || ur.Reason == nil || *ur.Reason != client.UpgradeReasonGateFailed {
			t.Errorf("a gate that fails: %s, want failed gateFailed", describe(ur))
		}
		if m := machine(ur, worker.Address); m == nil || m.State != client.MachineUpgradeFailed || m.Reason == nil || *m.Reason != "tryRolledBack" {
			t.Errorf("a gate that fails: the worker did not end failed tryRolledBack: %s", describe(ur))
		}
		// A rollout that stopped syncs no manifest.
		if ur.Manifests == nil || ur.Manifests.State != client.ManifestsSyncSkipped {
			t.Errorf("a gate that fails: the manifests step is not skipped: %s", describe(ur))
		}
		for c, image := range staticImages() {
			if imageTag(image) != to {
				t.Errorf("a gate that fails: %s runs %s on the control plane, want %s (moved before the worker's kubelet)", c, image, to)
			}
		}
		healthy("after the gate that failed", map[string]string{cp.Name: from, worker.Name: from})
	}
	placed("every machine", cp.Address)

	// 2. Every machine, with the drain, in steps, the agent on the control
	// plane, its own machine, last: the control plane's API server, a pause
	// before the rest of its static pods (resumed at once), a pause before
	// the worker's kubelet, a pause before the control plane's kubelet.
	// During the pause before the worker, five minutes long, the agent's pod is
	// deleted: no node is cordoned and the request stays paused; a new pod
	// takes it over, still paused, and a resume (given again after the
	// takeover) lets exactly one step run, the worker's kubelet; while it is
	// changed the hub is killed with SIGKILL and started again. At the
	// last pause the rest runs without pauses.
	// The first request, where it ran, moved the static pods already.
	imagesBefore := e2ePodImages(ctx, t, a, cp.Address)
	if imageTag(imagesBefore["kube-scheduler"]) == to {
		t.Logf("every machine: NOT TESTED: that the controller manager and the scheduler wait for their step: the first request moved them already")
	} else {
		for c, image := range imagesBefore {
			if imageTag(image) != from {
				t.Fatalf("every machine: %s runs %q before the request, want %s", c, image, from)
			}
		}
	}
	began := time.Now()
	ur := create("every machine", true, true)
	var imagesAt, pausedAt, deletedAt, resumedAt, secondAt time.Time
	imagesResumes, resumes, without, struck := 0, 0, false, false
	const longPause = 5 * time.Minute
	noCordon := func(ur client.UpgradeRequest) {
		for name, n := range kubelets() {
			if n.unschedulable == "true" {
				t.Fatalf("every machine: node %s is cordoned while the request is paused: %s", name, describe(ur))
			}
		}
	}
	ur = watch("every machine", ur.Id, 50*time.Minute, func(ur client.UpgradeRequest) {
		if m := machine(ur, worker.Address); !struck && m != nil && m.State == client.MachineUpgradeUpgradingKubelet {
			if err := hub.crash(); err != nil {
				t.Fatalf("every machine: killing the hub: %v", err)
			}
			if err := hub.launch(); err != nil {
				t.Fatal(err)
			}
			hub.waitReady()
			struck = true
			t.Logf("every machine: the hub killed and started again while the worker's kubelet was changed")
		}
		if ur.State != client.UpgradePaused {
			if !pausedAt.IsZero() && resumes == 0 {
				t.Fatalf("every machine: the pause ended %s after it began, nobody resumed it: %s", time.Since(pausedAt).Round(time.Second), describe(ur))
			}
			return
		}
		if time.Since(resumedAt) < 30*time.Second {
			// The hub may still say paused when the step has begun, its node
			// cordoned. The next reads go on: a worker's kubelet takes less
			// than this, and the hub is to be killed in the middle of it.
			return
		}
		noCordon(ur)
		if ur.NextStep != nil && ur.NextStep.Part == client.UpgradeStepControlPlaneImages {
			// The API servers are a step of their own, before every other
			// component of a control plane.
			if ur.NextStep.Machine != cp.Address || !pausedAt.IsZero() {
				t.Fatalf("every machine: paused before %+v, want the control plane's images, once and before any kubelet: %s", ur.NextStep, describe(ur))
			}
			// By Talos, which has it from the kubelet, as the agent does
			// before it ends a step: the pod Kubernetes shows is a copy the
			// kubelet makes anew some time after its API server is back.
			images := e2ePodImages(ctx, t, a, cp.Address)
			if got := imageTag(images["kube-apiserver"]); got != to {
				t.Fatalf("every machine: paused before the control plane's other components with its API server on %q, want %s", images["kube-apiserver"], to)
			}
			// And by the API server itself: the agent does not ask it.
			var says struct {
				GitVersion string `json:"gitVersion"`
			}
			if out, err := a.kubectl(ctx, nil, "get", "--raw", "/version"); err != nil {
				t.Logf("every machine: paused after the API server's step, and it does not say its version: %v; read again", err)
				return
			} else if err := json.Unmarshal(out, &says); err != nil || says.GitVersion != to {
				t.Fatalf("every machine: paused after the API server's step, and it says it is %q (%v), want %s", says.GitVersion, err, to)
			}
			for _, c := range []string{"kube-controller-manager", "kube-scheduler"} {
				if images[c] != imagesBefore[c] {
					t.Fatalf("every machine: %s runs %q before its step, want %q as when the request was made", c, images[c], imagesBefore[c])
				}
			}
			if imagesResumes > 0 && time.Since(imagesAt) < 45*time.Second {
				return
			}
			if imagesResumes > 3 {
				t.Fatalf("every machine: still paused before the control plane's images after %d resumes: %s", imagesResumes, describe(ur))
			}
			var raw json.RawMessage
			if code := hub.callWith(http.MethodPost, base+"/upgrade-requests/"+ur.Id+"/resume", nil, &raw); code != http.StatusOK {
				t.Logf("every machine: the resume before the control plane's images answered %d: %s", code, raw)
				return
			}
			imagesResumes, imagesAt = imagesResumes+1, time.Now()
			t.Logf("every machine: paused after the API server's step, before the control plane's other components; resumed (%d)", imagesResumes)
			return
		}
		if ur.NextStep == nil || ur.NextStep.Part != client.UpgradeStepKubelet {
			t.Fatalf("every machine: paused before %+v, want a kubelet: %s", ur.NextStep, describe(ur))
		}
		if ur.NextStep.Machine == cp.Address {
			// The second pause: the resume ran exactly one step.
			if m := machine(ur, worker.Address); m == nil || m.State != client.MachineUpgradeDone {
				t.Fatalf("every machine: paused before the control plane's kubelet with the worker not done: %s", describe(ur))
			}
			if m := machine(ur, cp.Address); m == nil || m.State == client.MachineUpgradeDone {
				t.Fatalf("every machine: the control plane ended before its own step: %s", describe(ur))
			}
			if secondAt.IsZero() {
				secondAt = time.Now()
				t.Logf("every machine: paused before the control plane's kubelet; the resume ran one step")
			}
			if !without && time.Since(secondAt) > 30*time.Second {
				var raw json.RawMessage
				if code := hub.callWith(http.MethodPost, base+"/upgrade-requests/"+ur.Id+"/run-without-pauses", nil, &raw); code != http.StatusOK {
					t.Fatalf("every machine: run without pauses answered %d: %s", code, raw)
				}
				without = true
				t.Logf("every machine: the rest runs without pauses")
			}
			return
		}
		if ur.NextStep.Machine != worker.Address {
			t.Fatalf("every machine: paused before %+v", ur.NextStep)
		}
		if m := machine(ur, worker.Address); m == nil || m.State != client.MachineUpgradePending {
			t.Fatalf("every machine: the worker moved before its step: %s", describe(ur))
		}
		switch {
		case pausedAt.IsZero():
			pausedAt = time.Now()
			t.Logf("every machine: paused before the worker's kubelet")
			if d := time.Since(began); d > 6*time.Minute {
				t.Logf("every machine: the control plane's static pods took %s", d.Round(time.Second))
				logs()
			}
		case deletedAt.IsZero() && time.Since(pausedAt) > 30*time.Second:
			pod, _ := agentPod()
			if pod == "" {
				return
			}
			mustKubectl(t, a, nil, "--namespace", Namespace, "delete", "pod", pod, "--wait=false")
			deletedAt = time.Now()
			t.Logf("every machine: the agent's pod %s deleted during the pause", pod)
		case !deletedAt.IsZero() && time.Since(pausedAt) > longPause && time.Since(deletedAt) > 3*time.Minute:
			if resumes > 3 {
				t.Fatalf("every machine: still paused before the worker after %d resumes: %s", resumes, describe(ur))
			}
			var raw json.RawMessage
			if code := hub.callWith(http.MethodPost, base+"/upgrade-requests/"+ur.Id+"/resume", nil, &raw); code != http.StatusOK {
				t.Logf("every machine: the resume answered %d: %s", code, raw)
				return
			}
			resumes, resumedAt = resumes+1, time.Now()
			t.Logf("every machine: resumed (%d) %s after the pause began", resumes, time.Since(pausedAt).Round(time.Second))
		}
	})
	if imagesResumes == 0 {
		t.Error("every machine: never paused between the API server's step and the control plane's other components")
	}
	if pausedAt.IsZero() || deletedAt.IsZero() || resumes == 0 || secondAt.IsZero() || !without || !struck {
		t.Errorf("every machine: paused %v, the pod deleted %v, resumed %d times, paused again %v, ran without pauses %v, the hub killed %v",
			!pausedAt.IsZero(), !deletedAt.IsZero(), resumes, !secondAt.IsZero(), without, struck)
	}
	if ur.State != client.UpgradeDone {
		t.Errorf("every machine: %s, want done", describe(ur))
	}
	if len(ur.Machines) != 2 || ur.Machines[len(ur.Machines)-1].Machine != cp.Address {
		t.Errorf("every machine: the agent's own machine %s is not last: %s", cp.Address, describe(ur))
	}
	for _, m := range ur.Machines {
		if m.State != client.MachineUpgradeDone && m.State != client.MachineUpgradeAlreadyAt {
			t.Errorf("every machine: %s ended %s", m.Machine, m.State)
		}
	}
	// The request ends with the sync of the bootstrap manifests, run by
	// the agent after every machine.
	if mf := ur.Manifests; mf == nil || mf.State != client.ManifestsSyncDone || mf.StartedAt == nil || mf.EndedAt == nil {
		t.Errorf("every machine: the manifests step did not end done: %s", describe(ur))
	} else {
		t.Logf("every machine: the manifests synced by the agent in %s", mf.EndedAt.Sub(*mf.StartedAt).Round(time.Second))
	}
	if proxy := strings.TrimSpace(string(mustKubectl(t, a, nil, "--namespace", "kube-system", "get", "daemonset", "kube-proxy", "-o", "jsonpath={.spec.template.spec.containers[0].image}"))); imageTag(proxy) != to {
		t.Errorf("every machine: the kube-proxy DaemonSet runs %s, want %s", proxy, to)
	}
	healthy("after every machine", map[string]string{cp.Name: to, worker.Name: to})
	if err := agentBack(); err != nil {
		t.Fatalf("moving the agent's pod back: %v", err)
	}
	// Back from the control plane, the two pods are placed by the
	// Deployment's own preferences: on either machine.
	placed("after every machine", "")
	for c, image := range staticImages() {
		if imageTag(image) != to {
			t.Errorf("every machine: %s runs %s, want %s", c, image, to)
		}
	}
	plan, err = a.BuildPlan(ctx)
	if err != nil {
		t.Fatalf("reading the machines: %v", err)
	}
	if err := health(a, plan.Facts, false); err != nil {
		t.Errorf("talosctl health after the request: %v", err)
	}

	// 3. talosctl upgrade-k8s --dry-run finds nothing left to change: the
	// agent's sync left the bootstrap manifests as Talos's own tool would.
	// Its diffs and the objects it names are never printed (a bootstrap
	// token's Secret is among them): only the count of each action, and the
	// count of lines that are neither an action nor talosctl's own words.
	began = time.Now()
	out, err := a.talosctl(ctx, []string{cp.Address}, "upgrade-k8s", "--to", strings.TrimPrefix(to, "v"), "--dry-run")
	if err != nil {
		t.Errorf("talosctl upgrade-k8s --dry-run after the request: %v", err)
	}
	actions, diffLines, inSync := map[string]int{}, 0, false
	for _, line := range strings.Split(string(out), "\n") {
		l := strings.TrimSpace(line)
		switch {
		case l == "updating manifests (dry run)":
			inSync = true
		case !inSync || l == "":
		case strings.HasPrefix(l, "< "):
			if f := strings.Fields(l); len(f) >= 2 {
				actions[f[1]]++
			}
		default:
			diffLines++
		}
	}
	t.Logf("talosctl upgrade-k8s --to %s --dry-run, %s: manifests %v, %d diff lines (not printed)", to, time.Since(began).Round(time.Second), actions, diffLines)
	if !inSync || actions["unchanged"] == 0 || len(actions) != 1 || diffLines != 0 {
		t.Errorf("talosctl upgrade-k8s --dry-run after the agent's sync: reached the manifests %v, actions %v, %d diff lines; want only unchanged and no diff line", inSync, actions, diffLines)
	}
	healthy("after the dry run", map[string]string{cp.Name: to, worker.Name: to})

	switched = time.Now()
	if err := observeAgain(); err != nil {
		t.Errorf("THE AGENT MAY STILL BE IN THE MANAGE MODE: %v", err)
	}
	// The phase ends when the manage pod has gone and the hub shows the
	// observe agent reporting: what runs after it (the restart of the
	// agent's pod) must not find the manage pod still handing over.
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(3 * time.Second) {
		out := mustKubectl(t, a, nil, "get", "pods", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName,
			"-o", `jsonpath={range .items[*]}{.metadata.name} {.status.phase} {.metadata.deletionTimestamp}{"\n"}{end}`)
		lines := strings.Split(strings.TrimSpace(string(out)), "\n")
		c := readCluster()
		running := 0
		for _, l := range lines {
			if f := strings.Fields(l); len(f) == 2 && f[1] == "Running" {
				running++
			}
		}
		if len(lines) == 2 && running == 2 &&
			c.Attachment.Mode == client.Observe && c.Attachment.State == client.AttachmentStateConnected &&
			c.Attachment.LastSeenAt != nil && c.Attachment.LastSeenAt.After(switched) {
			t.Logf("the hub shows the observe agent reporting %s after agent.yaml was applied again", time.Since(switched).Round(time.Second))
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the observe agent does not run as its two pods alone and report 5 minutes after agent.yaml was applied again.\nThe pods:\n%s\nThe agent's log:\n%s", r.pods(), r.agentLog())
		}
	}
	done = true
}

// e2eControlPlaneLogs writes the last lines of each container of the
// control plane's static pods, the ended ones that are still kept too, and
// what the kubelet says of the API server and the controller manager. Each
// text goes through show, which holds back one with a key or a token in it:
// the log of a run is public.
func e2eControlPlaneLogs(ctx context.Context, t *testing.T, a *Access, node string, show func(where, text string) string) {
	t.Helper()
	staticPod := func(id string) bool {
		for _, c := range []string{"apiserver", "controller-manager", "scheduler"} {
			if strings.HasPrefix(id, "kube-system/kube-"+c+"-") {
				return true
			}
		}
		return false
	}
	// A failed call's error carries what the tool said.
	said := func(out []byte, err error) string {
		if err != nil {
			return string(out) + "\n" + err.Error()
		}
		return string(out)
	}
	list, err := a.talosctl(ctx, []string{node}, "containers", "--kubernetes")
	t.Logf("the containers of %s:\n%s", node, show("the list of containers", said(list, err)))
	for _, l := range strings.Split(string(list), "\n") {
		for _, id := range strings.Fields(l) {
			if !staticPod(id) || strings.Count(id, ":") < 2 {
				continue
			}
			out, err := a.talosctl(ctx, []string{node}, "logs", "--kubernetes", id, "--tail", "25")
			t.Logf("%s:\n%s", id, show("the log of "+id, said(out, err)))
		}
	}
	out, err := a.talosctl(ctx, []string{node}, "logs", "kubelet", "--tail", "4000")
	var lines []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, "kube-apiserver") || strings.Contains(l, "kube-controller-manager") {
			lines = append(lines, l[:min(len(l), 400)])
		}
	}
	t.Logf("the kubelet of %s on them:\n%s", node, show("the kubelet's log", said([]byte(strings.Join(lines[max(0, len(lines)-120):], "\n")), err)))
}

// e2ePodImages is the image the container of each control-plane static pod
// of a machine runs, as Talos tells it from the kubelet. A read that names
// not all three is made again, for two minutes: a pod that is made anew has
// no container for a moment.
func e2ePodImages(ctx context.Context, t *testing.T, a *Access, node string) map[string]string {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(2 * time.Second) {
		m, err := e2ePodImagesNow(ctx, a, node)
		if err == nil && len(m) == 3 {
			return m
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: the images of %d control-plane pods, want 3: %v (%v)", node, len(m), m, err)
		}
	}
}

func e2ePodImagesNow(ctx context.Context, a *Access, node string) (map[string]string, error) {
	out, err := a.talosctl(ctx, []string{node}, "get", "staticpodstatus", "-o", "json")
	if err != nil {
		return nil, err
	}
	m := map[string]string{}
	for dec := json.NewDecoder(bytes.NewReader(out)); ; {
		var p struct {
			Metadata struct {
				ID string `json:"id"`
			} `json:"metadata"`
			Spec struct {
				ContainerStatuses []struct {
					Image string `json:"image"`
				} `json:"containerStatuses"`
			} `json:"spec"`
		}
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			return nil, err
		}
		for _, c := range []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler"} {
			if strings.HasPrefix(p.Metadata.ID, "kube-system/"+c+"-") && len(p.Spec.ContainerStatuses) == 1 {
				m[c] = p.Spec.ContainerStatuses[0].Image
			}
		}
	}
	return m, nil
}

// imageTag is the tag of an image reference, "" for none.
func imageTag(image string) string {
	if i := strings.LastIndex(image, ":"); i >= 0 && !strings.Contains(image[i:], "/") {
		return image[i+1:]
	}
	return ""
}

// kubeChurn says whether a difference of two snapshots is what a
// Kubernetes upgrade changes, and nothing more: a machine configuration
// that differs only at image fields, the Talos static pods and manifests
// (their versions), the mirrors and pods of the control plane's static
// pods, a restarted kubelet's certificate request, and the kube-proxy and
// CoreDNS objects upgrade-k8s syncs.
func kubeChurn(u string) bool {
	if rest, ok := strings.CutPrefix(u, "the configuration of "); ok {
		_, at, ok := strings.Cut(rest, " differs at ")
		if !ok {
			return false
		}
		for _, f := range strings.Split(at, ", ") {
			if !strings.HasSuffix(f, ".image") {
				return false
			}
		}
		return true
	}
	if strings.HasPrefix(u, "the Talos manifests or static pods of ") {
		return true
	}
	// A restarted kubelet asks for its certificate again.
	if strings.HasPrefix(u, "added: certificatesigningrequests.certificates.k8s.io /csr-") {
		return true
	}
	for _, p := range []string{"pods kube-system/kube-apiserver-", "pods kube-system/kube-controller-manager-", "pods kube-system/kube-scheduler-",
		"daemonsets.apps kube-system/kube-proxy", "controllerrevisions.apps kube-system/kube-proxy-",
		"deployments.apps kube-system/coredns", "replicasets.apps kube-system/coredns-"} {
		for _, verb := range []string{"changed: ", "added: ", "removed: "} {
			if strings.HasPrefix(u, verb+p) {
				return true
			}
		}
	}
	return false
}

func TestKubeChurn(t *testing.T) {
	cases := map[string]bool{
		"the configuration of 10.113.0.2 differs at .cluster.apiServer.image, .machine.kubelet.image":         true,
		"the configuration of 10.113.0.2 differs at .cluster.apiServer.image, .cluster.apiServer.extraArgs.x": false,
		"the configuration of 10.113.0.3 differs at [1].image":                                                true,
		"changed: daemonsets.apps kube-system/kube-proxy at .spec.template.spec.containers[0].image":          true,
		"changed: pods kube-system/kube-apiserver-minosd-q13-controlplane-1 at .spec.containers[0].image":     true,
		"changed: daemonsets.apps kube-system/kube-flannel at .spec":                                          false,
		"added: secrets kube-system/x":                                                  false,
		"added: certificatesigningrequests.certificates.k8s.io /csr-268tq":              true,
		"changed: certificatesigningrequests.certificates.k8s.io /csr-268tq at .status": false,
	}
	for u, want := range cases {
		if got := kubeChurn(u); got != want {
			t.Errorf("kubeChurn(%q) = %v, want %v", u, got, want)
		}
	}
	if imageTag("registry.k8s.io/kube-apiserver:v1.37.3") != "v1.37.3" || imageTag("localhost:5000/x") != "" {
		t.Error("imageTag")
	}
}
