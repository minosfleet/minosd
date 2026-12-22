//go:build stand

package attach

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The scenario suite's Talos step (make stand-scenario-talos): one Talos
// upgrade request of every machine of a cluster of any size, with the
// drain, through the API, while the cluster runs what a person's cluster
// runs and a drain meets:
//
//   - web: a Deployment of 3 whose budget lets one go at a time;
//   - db: a StatefulSet of 2, one pod on each of two workers, on volumes
//     bound to their node, whose budget lets none go: the shape of a
//     database on local disks, which cannot move and holds every drain
//     of its node;
//   - node: a DaemonSet, which a drain passes.
//
// Before it, a machine whose configuration the new installer refuses must
// end a request with no machine changed (standscenconfig_test.go).
//
// The first held drain must pause the request and name the db pod that holds
// it; the resume picks the pods named. On a later worker the pod is picked
// while the request still waits for it. The request ends done with every
// machine on the new version, etcd and the cluster healthy, and every
// workload back. The workloads are removed before the detach, so the
// stand compares with its start.

const scenNS = "minosd-scenario"

// scenPause is the pause image, by digest; its pods do nothing.
const scenPause = "registry.k8s.io/pause@sha256:278fb9dbcca9518083ad1e11276933a2e96f23de604a3a08cc3c80002767d24c"

type e2eScenTalosRun struct {
	a         *Access
	hub       *e2eHub
	clusterID string
	out       string
	cleanup   *e2eCleanup
	pods      func() string
	agentLog  func() string
	// plantBudget makes the budget watcher's first reading show the web
	// Deployment below its budget; caught is then said to be caught.
	plantBudget bool
	// plantStale makes the view watcher's first reading show the hub's
	// view of the cluster four minutes old.
	plantStale bool
	// plantReady makes the readiness check's first reading show a machine
	// that Talos says is ready as not ready on the hub, for longer than
	// the check allows.
	plantReady bool
	caught     map[string]string
}

// scenWorkloads is the YAML of the workloads, with one volume bound to each
// of the workers named.
func scenWorkloads(workers []string) string {
	sec := `securityContext: {allowPrivilegeEscalation: false, runAsNonRoot: true, runAsUser: 65535, capabilities: {drop: [ALL]}, seccompProfile: {type: RuntimeDefault}}`
	var b strings.Builder
	fmt.Fprintf(&b, `apiVersion: v1
kind: Namespace
metadata: {name: %[1]s}
---
apiVersion: apps/v1
kind: Deployment
metadata: {name: web, namespace: %[1]s}
spec:
  replicas: 3
  selector: {matchLabels: {app: web}}
  template:
    metadata: {labels: {app: web}}
    spec:
      terminationGracePeriodSeconds: 5
      containers: [{name: pause, image: %[2]s, %[3]s}]
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: web, namespace: %[1]s}
spec: {minAvailable: 2, selector: {matchLabels: {app: web}}}
---
apiVersion: storage.k8s.io/v1
kind: StorageClass
metadata: {name: %[1]s-node}
provisioner: kubernetes.io/no-provisioner
volumeBindingMode: WaitForFirstConsumer
reclaimPolicy: Retain
---
apiVersion: apps/v1
kind: StatefulSet
metadata: {name: db, namespace: %[1]s}
spec:
  serviceName: db
  replicas: %[4]d
  selector: {matchLabels: {app: db}}
  template:
    metadata: {labels: {app: db}}
    spec:
      terminationGracePeriodSeconds: 5
      affinity:
        podAntiAffinity:
          requiredDuringSchedulingIgnoredDuringExecution:
            - {labelSelector: {matchLabels: {app: db}}, topologyKey: kubernetes.io/hostname}
      containers: [{name: pause, image: %[2]s, %[3]s, volumeMounts: [{name: data, mountPath: /data}]}]
  volumeClaimTemplates:
    - metadata: {name: data}
      spec: {accessModes: [ReadWriteOnce], storageClassName: %[1]s-node, resources: {requests: {storage: 64Mi}}}
---
apiVersion: policy/v1
kind: PodDisruptionBudget
metadata: {name: db, namespace: %[1]s}
spec: {maxUnavailable: 0, selector: {matchLabels: {app: db}}}
---
apiVersion: apps/v1
kind: DaemonSet
metadata: {name: node, namespace: %[1]s}
spec:
  selector: {matchLabels: {app: node}}
  template:
    metadata: {labels: {app: node}}
    spec:
      terminationGracePeriodSeconds: 5
      containers: [{name: pause, image: %[2]s, %[3]s}]
`, scenNS, scenPause, sec, len(workers))
	for _, w := range workers {
		fmt.Fprintf(&b, `---
apiVersion: v1
kind: PersistentVolume
metadata: {name: %[1]s-%[2]s}
spec:
  capacity: {storage: 64Mi}
  accessModes: [ReadWriteOnce]
  persistentVolumeReclaimPolicy: Retain
  storageClassName: %[1]s-node
  hostPath: {path: /var/%[1]s, type: DirectoryOrCreate}
  nodeAffinity:
    required:
      nodeSelectorTerms: [{matchExpressions: [{key: kubernetes.io/hostname, operator: In, values: [%[2]s]}]}]
`, scenNS, w)
	}
	return b.String()
}

func e2eScenTalos(t *testing.T, r *e2eScenTalosRun) {
	t.Helper()
	ctx := context.Background()
	a, hub := r.a, r.hub
	base := "/api/v1alpha1/clusters/" + r.clusterID
	to := os.Getenv("MINOSD_E2E_TALOS_TO")
	if to == "" {
		t.Fatal("the scenario's Talos step needs MINOSD_E2E_TALOS_TO")
	}
	plan, err := a.BuildPlan(ctx)
	if err != nil {
		t.Fatalf("reading the machines: %v", err)
	}
	// versions reads the Talos version of every machine from the machine.
	versions := func() map[string]string {
		t.Helper()
		var all []string
		for _, n := range plan.Facts.Nodes {
			all = append(all, n.Address)
		}
		out, err := a.talosctl(ctx, all, "get", "version", "-o", "json")
		if err != nil {
			t.Fatalf("reading the Talos versions: %v", err)
		}
		rs, err := decodeResources(out)
		if err != nil {
			t.Fatalf("reading the Talos versions: %v", err)
		}
		m := map[string]string{}
		for _, r := range rs {
			m[r.Node] = r.Spec.Version
		}
		return m
	}
	was := versions()
	var workers []string
	for _, n := range plan.Facts.Nodes {
		if !below(was[n.Address], to) {
			t.Fatalf("the step needs every machine below %s: %s runs %q", to, n.Name, was[n.Address])
		}
		if !n.ControlPlane {
			workers = append(workers, n.Name)
		}
	}
	if len(workers) < 2 {
		t.Fatalf("the step needs two workers at least; the stand has %d", len(workers))
	}
	workers = workers[:2]
	t.Logf("the Talos step begins: %d machines, to %s, the db pods on %v", len(plan.Facts.Nodes), to, workers)

	// The workloads, from the owner's side, and their removal.
	yaml := scenWorkloads(workers)
	removed := false
	remove := func() error {
		if removed {
			return nil
		}
		if _, err := a.kubectl(ctx, nil, "delete", "namespace", scenNS, "--ignore-not-found", "--wait=true", "--timeout=300s"); err != nil {
			return err
		}
		for _, w := range workers {
			if _, err := a.kubectl(ctx, nil, "delete", "persistentvolume", scenNS+"-"+w, "--ignore-not-found", "--wait=true", "--timeout=120s"); err != nil {
				return err
			}
		}
		if _, err := a.kubectl(ctx, nil, "delete", "storageclass", scenNS+"-node", "--ignore-not-found"); err != nil {
			return err
		}
		removed = true
		return nil
	}
	observeAgain := func() error {
		if _, err := a.kubectl(ctx, nil, "--namespace", Namespace, "delete", "rolebinding,role", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		if _, err := a.kubectl(ctx, nil, "delete", "clusterrolebinding,clusterrole", "minosd-agent-manage", "--ignore-not-found"); err != nil {
			return err
		}
		_, err := a.kubectl(ctx, nil, "apply", "--server-side", "--field-manager=minosctl", "-f", r.out+"/"+FileAgent)
		return err
	}
	done := false
	r.cleanup.add(func() {
		if done {
			return
		}
		t.Log("cleaning up the Talos step: the workloads removed, the observe mode back, every node schedulable")
		if err := remove(); err != nil {
			t.Errorf("THE STAND MAY KEEP THE SCENARIO'S WORKLOADS: %v", err)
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
	mustKubectl(t, a, []byte(yaml), "apply", "--server-side", "--field-manager=minosd-scenario", "-f", "-")
	ready := func(what string) {
		t.Helper()
		for _, w := range []string{"deployment/web", "statefulset/db", "daemonset/node"} {
			if _, err := a.kubectl(ctx, nil, "--namespace", scenNS, "rollout", "status", w, "--timeout=600s"); err != nil {
				t.Fatalf("%s: %s is not ready: %v\n%s", what, w, err, mustKubectl(t, a, nil, "--namespace", scenNS, "get", "pods,pvc", "-o", "wide"))
			}
		}
	}
	ready("the workloads")
	t.Logf("the workloads run:\n%s", mustKubectl(t, a, nil, "--namespace", scenNS, "get", "pods", "-o", "wide"))

	// The owner's switch, and apply on request.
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
	if c := readCluster(); c.Apply == nil || *c.Apply != client.OnRequest {
		var replaced client.Cluster
		if code := hub.callWith(http.MethodPut, base, client.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: ptrTo(client.OnRequest)},
			&replaced, "If-Match", `"`+c.Etag+`"`); code != http.StatusOK {
			t.Fatalf("setting apply to onRequest: %d", code)
		}
	}

	// One request of every machine, with the drain.
	body := client.UpgradeRequestCreate{Kind: client.UpgradeKindTalos, ToVersion: to, Drain: ptrTo(true), DrainTimeoutSeconds: ptrTo(int32(120))}
	e2eScenInstallerRefuses(t, r, base, plan.Facts, body, versions)
	var ur client.UpgradeRequest
	for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
		var raw json.RawMessage
		code := hub.callWith(http.MethodPost, base+"/upgrade-requests", body, &raw)
		if code/100 == 2 {
			if err := json.Unmarshal(raw, &ur); err != nil {
				t.Fatalf("the request's answer cannot be read")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the request is refused with %d after 5 minutes: %s\nThe agent's log:\n%s", code, raw, r.agentLog())
		}
	}
	t.Logf("request %s to %s made", ur.Id, to)
	began, last, pauses := time.Now(), "", 0
	heldOn := map[string]bool{}
	// waitPicked is the machine of each pod picked during a wait, by UID.
	waitPicked := map[string]string{}
	// The hub is restarted once in the middle of the request (step 8 of
	// the walk): a machine done and another in a step. A machine once
	// done stays done, with the same end, and the request never shows a
	// state the hub did not show before it.
	restarted := false
	doneAt := map[string]string{}
	// The budget watcher: the web Deployment's available pods, read every
	// 5 s while the request runs, never below its budget's minAvailable 2.
	var (
		budgetMu    sync.Mutex
		budgetLow   []string
		budgetReads int
	)
	// The view watcher: while the hub says the agent is connected, its
	// view of the cluster is never older than 3 minutes (the agent sends
	// one every minute). Read at every reading of the request, beside the
	// hub's restart.
	var (
		viewOld      []string
		viewReads    int
		viewOldest   time.Duration
		notConnected int
	)
	readView := func() {
		c := readCluster()
		if c.Attachment.State != client.AttachmentStateConnected {
			notConnected++
			return
		}
		if c.Observed == nil {
			viewOld = append(viewOld, fmt.Sprintf("+%s: connected with no view", time.Since(began).Round(time.Second)))
			return
		}
		age := time.Since(c.Observed.ObservedAt)
		if age > viewOldest {
			viewOldest = age
		}
		if viewReads == 0 && r.plantStale {
			age = 4 * time.Minute
		}
		viewReads++
		if age > 3*time.Minute {
			viewOld = append(viewOld, fmt.Sprintf("+%s: observed %s ago", time.Since(began).Round(time.Second), age.Round(time.Second)))
		}
	}
	watchCtx, stopWatch := context.WithCancel(ctx)
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		for first := true; watchCtx.Err() == nil; first = false {
			out, err := a.kubectl(watchCtx, nil, "--namespace", scenNS, "get", "deployment", "web", "-o", "jsonpath={.status.availableReplicas}")
			if err == nil {
				n, _ := strconv.Atoi(strings.TrimSpace(string(out)))
				if first && r.plantBudget {
					n = 1
				}
				budgetMu.Lock()
				budgetReads++
				if n < 2 {
					budgetLow = append(budgetLow, fmt.Sprintf("+%s: %d available", time.Since(began).Round(time.Second), n))
				}
				budgetMu.Unlock()
			}
			select {
			case <-watchCtx.Done():
			case <-time.After(5 * time.Second):
			}
		}
	}()
	for deadline := began.Add(110 * time.Minute); ; time.Sleep(5 * time.Second) {
		// A fresh value each read: json leaves a pointer the answer does
		// not name as it was, so a reused one keeps a reason or holds the
		// hub no longer says.
		var now client.UpgradeRequest
		if code := hub.call(http.MethodGet, base+"/upgrade-requests/"+ur.Id, nil, nil, &now); code != http.StatusOK {
			t.Fatalf("reading the request: %d", code)
		}
		ur = now
		readView()
		inStep := false
		for _, m := range ur.Machines {
			ended := ""
			if m.EndedAt != nil {
				ended = m.EndedAt.UTC().Format(time.RFC3339Nano)
			}
			if was, ok := doneAt[m.Machine]; ok && (m.State != client.MachineUpgradeDone || ended != was) {
				t.Errorf("%s was done (ended %s) and now reads %s (ended %s): a machine went back, or was done twice", m.Machine, was, m.State, ended)
			}
			if m.State == client.MachineUpgradeDone {
				doneAt[m.Machine] = ended
			}
			switch m.State {
			case client.MachineUpgradeInstalling, client.MachineUpgradeDraining, client.MachineUpgradeRebooting, client.MachineUpgradeChecking:
				inStep = true
			}
		}
		if !restarted && len(doneAt) > 0 && inStep && ur.State == client.UpgradeRunning {
			restarted = true
			t.Logf("+%s: the hub is stopped with a machine in a step, and started again on the same store 45 s later", time.Since(began).Round(time.Second))
			hub.stop()
			time.Sleep(45 * time.Second)
			if err := hub.launch(); err != nil {
				t.Fatalf("starting the hub again: %v", err)
			}
			hub.waitReady()
			t.Logf("+%s: the hub is ready again", time.Since(began).Round(time.Second))
			continue
		}
		var ms []string
		for _, m := range ur.Machines {
			reason := ""
			if m.Reason != nil {
				reason = " " + *m.Reason
			}
			if m.Holds != nil {
				reason += fmt.Sprintf(" (%d held)", len(*m.Holds))
			}
			ms = append(ms, fmt.Sprintf("%s %s%s", m.Machine, m.State, reason))
		}
		if ur.Reason != nil {
			ms = append(ms, fmt.Sprintf("the request's reason: %v", *ur.Reason))
		}
		if d := string(ur.State) + "; " + strings.Join(ms, "; "); d != last {
			t.Logf("+%s: %s", time.Since(began).Round(time.Second), d)
			last = d
		}
		if ur.State == client.UpgradeDone || ur.State == client.UpgradeFailed || ur.State == client.UpgradeCanceled {
			break
		}
		// The first held worker goes through the pause; on a later one the
		// pods are picked while the request still waits, without a pause.
		if ur.State == client.UpgradeRunning && pauses > 0 {
			var picks []client.PodPick
			for _, m := range ur.Machines {
				if m.Holds == nil || m.HeldUntil == nil || m.TakesPicks == nil || !*m.TakesPicks {
					continue
				}
				for _, h := range *m.Holds {
					if h.Namespace == scenNS && strings.HasPrefix(h.Pod, "db-") && waitPicked[h.PodUid] == "" {
						picks = append(picks, client.PodPick{Namespace: h.Namespace, Pod: h.Pod, PodUid: h.PodUid})
						heldOn[m.Machine], waitPicked[h.PodUid] = true, m.Machine
					}
				}
			}
			if len(picks) > 0 {
				var raw json.RawMessage
				if code := hub.callWith(http.MethodPost, base+"/upgrade-requests/"+ur.Id+"/delete-held-pods", client.HeldPodPicks{Pods: picks}, &raw); code != http.StatusOK {
					t.Fatalf("the deletion of %d pods during the wait: %d %s", len(picks), code, raw)
				}
				t.Logf("+%s: %d held pods picked during the wait", time.Since(began).Round(time.Second), len(picks))
			}
		}
		if ur.State == client.UpgradePaused {
			if ur.PausedFor == nil || *ur.PausedFor != client.UpgradePausedForDrainHeld {
				t.Fatalf("the request paused for %v, not a held drain: %s", ur.PausedFor, last)
			}
			// The pause names the pods that hold the drain: each a db
			// pod of the scenario, or a web pod its budget holds for a
			// moment; the resume picks every one named.
			var picks []client.PodPick
			for _, m := range ur.Machines {
				if m.Holds == nil {
					continue
				}
				for _, h := range *m.Holds {
					if h.Namespace != scenNS || !(strings.HasPrefix(h.Pod, "db-") || strings.HasPrefix(h.Pod, "web-")) {
						t.Errorf("the pause on %s names %s/%s, which is not a pod of the scenario's budgets", m.Machine, h.Namespace, h.Pod)
					}
					if strings.HasPrefix(h.Pod, "db-") {
						heldOn[m.Machine] = true
					}
					picks = append(picks, client.PodPick{Namespace: h.Namespace, Pod: h.Pod, PodUid: h.PodUid})
				}
			}
			if len(picks) == 0 {
				t.Fatalf("the request paused on a held drain and names no pod: %s", last)
			}
			pauses++
			var raw json.RawMessage
			if code := hub.callWith(http.MethodPost, base+"/upgrade-requests/"+ur.Id+"/resume", client.UpgradeResume{DeletePods: &picks}, &raw); code != http.StatusOK {
				t.Fatalf("the resume that picks %d pods: %d %s", len(picks), code, raw)
			}
			t.Logf("+%s: paused on a held drain, resumed with %d pods picked", time.Since(began).Round(time.Second), len(picks))
			// Read again after the resume has been taken.
			for until := time.Now().Add(2 * time.Minute); time.Now().Before(until); time.Sleep(3 * time.Second) {
				var now client.UpgradeRequest
				if code := hub.call(http.MethodGet, base+"/upgrade-requests/"+ur.Id, nil, nil, &now); code == http.StatusOK && now.State != client.UpgradePaused {
					break
				}
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the request is not done after 110 minutes: %s\nThe agent's log:\n%s", last, r.agentLog())
		}
	}
	stopWatch()
	<-watched
	budgetMu.Lock()
	t.Logf("the budget watcher read the web Deployment %d times", budgetReads)
	for _, low := range budgetLow {
		t.Errorf("the web Deployment went below its budget (minAvailable 2): %s", low)
	}
	if r.plantBudget && len(budgetLow) > 0 && r.caught != nil && r.caught[e2ePlantBudget] == "" {
		r.caught[e2ePlantBudget] = "the budget watcher"
	}
	budgetMu.Unlock()
	t.Logf("the view watcher read the cluster %d times while connected (the oldest real view %s) and %d times not connected", viewReads, viewOldest.Round(time.Second), notConnected)
	for _, old := range viewOld {
		t.Errorf("the hub shows the agent connected and its view of the cluster older than 3 minutes: %s", old)
	}
	if r.plantStale && len(viewOld) > 0 && r.caught != nil && r.caught[e2ePlantStale] == "" {
		r.caught[e2ePlantStale] = "the view watcher"
	}
	if ur.State != client.UpgradeDone {
		t.Fatalf("the request ended %s: %s", ur.State, last)
	}
	if !restarted {
		t.Errorf("the hub was never restarted in the middle of the request: no reading had a machine done and another in a step")
	}
	// Each worker with a db pod held its drain, and the pause said so.
	if len(heldOn) < len(workers) {
		t.Errorf("the db pods hold the drain of each of %d workers; the request waited or paused on %d of them (%v)", len(workers), len(heldOn), heldOn)
	}
	t.Logf("the request is done after %s, with %d pauses on held drains", time.Since(began).Round(time.Second), pauses)
	if len(waitPicked) == 0 {
		t.Errorf("no held pod was picked during a wait: only pauses were seen (%d)", pauses)
	}
	for uid, machine := range waitPicked {
		if ur.PodDeletions == nil || !slices.ContainsFunc(*ur.PodDeletions, func(d client.UpgradePodDeletion) bool {
			return d.PodUid == uid && d.Machine == machine && d.DeletedAt != nil
		}) {
			t.Errorf("the pod %s was picked during the wait of %s, and the request does not say it was deleted: %+v", uid, machine, ur.PodDeletions)
		}
	}
	// The contract: holds are absent when nothing holds the machine; in a
	// request that is done nothing does.
	for _, m := range ur.Machines {
		if m.Holds != nil {
			whole, _ := json.MarshalIndent(ur.Machines, "", "  ")
			t.Errorf("the request is done and %s still lists %d holds; the contract says they are absent when nothing holds the machine. The machines:\n%s\nThe agents' upgrade lines:\n%s", m.Machine, len(*m.Holds), whole, scenUpgradeLines(ctx, r.a))
			break
		}
	}

	// Every machine on the new version; the cluster healthy; the
	// workloads back.
	if plan, err = a.BuildPlan(ctx); err != nil {
		t.Fatalf("reading the machines: %v", err)
	}
	now := versions()
	for _, n := range plan.Facts.Nodes {
		if now[n.Address] != to {
			t.Errorf("after the request %s runs %q, want %s", n.Name, now[n.Address], to)
		}
	}
	if err := health(a, plan.Facts, false); err != nil {
		t.Errorf("talosctl health after the request: %v", err)
	}
	ready("after the request")
	scenReadyAgrees(t, r, base, plan.Facts)
	if out := mustKubectl(t, a, nil, "get", "nodes", "-o", "jsonpath={.items[*].spec.unschedulable}"); strings.Contains(string(out), "true") {
		t.Errorf("a node is still cordoned after the request: %s", out)
	}

	// The workloads go, then the observe mode.
	if err := remove(); err != nil {
		t.Errorf("removing the workloads: %v", err)
	}
	if err := observeAgain(); err != nil {
		t.Errorf("THE AGENT MAY STILL BE IN THE MANAGE MODE: %v", err)
	}
	for deadline := time.Now().Add(5 * time.Minute); readCluster().Attachment.Mode != client.Observe; time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Errorf("the hub does not show the observe mode 5 minutes after agent.yaml")
			break
		}
	}
	done = true
}

// scenReadyAgreeWithin is how long the hub may show a machine not ready
// that Talos itself says is ready: two of the agent's snapshot periods
// and room for the read.
const scenReadyAgreeWithin = 150 * time.Second

// scenReadyAgrees reads, every 10 s, whether each machine is ready as
// Talos says it (its MachineStatus) and as the hub shows it, and fails
// when the hub shows a machine not ready that Talos has said is ready
// for longer than scenReadyAgreeWithin. Seen in a hand test: for 5 to 8
// minutes after a Talos upgrade the hub showed 1 of 5 machines ready of
// a whole cluster.
func scenReadyAgrees(t *testing.T, r *e2eScenTalosRun, base string, facts *Facts) {
	t.Helper()
	ctx := context.Background()
	var all []string
	for _, n := range facts.Nodes {
		all = append(all, n.Address)
	}
	type status struct {
		Node string `json:"node"`
		Spec struct {
			Status struct {
				Ready           bool `json:"ready"`
				UnmetConditions []struct {
					Name   string `json:"name"`
					Reason string `json:"reason"`
				} `json:"unmetConditions"`
			} `json:"status"`
		} `json:"spec"`
	}
	began := time.Now()
	talosSince := map[string]time.Time{} // when Talos was first read ready, while the hub lagged
	for first := true; ; first = false {
		out, err := r.a.talosctl(ctx, all, "get", "machinestatus", "-o", "json")
		talos := map[string]status{}
		if err == nil {
			dec := json.NewDecoder(strings.NewReader(string(out)))
			for {
				var s status
				if dec.Decode(&s) != nil {
					break
				}
				talos[s.Node] = s
			}
		}
		var page client.MachinePage
		var health client.ClusterHealth
		hubOK := r.hub.call(http.MethodGet, base+"/machines", nil, nil, &page) == http.StatusOK &&
			r.hub.call(http.MethodGet, base+"/health", nil, nil, &health) == http.StatusOK
		var lag, late []string
		if hubOK {
			for i, m := range page.Items {
				if first && i == 0 && r.plantReady && len(m.Addresses) > 0 && talos[m.Addresses[0]].Spec.Status.Ready {
					t.Logf("PLANT %s: the first reading shows %s not ready on the hub, Talos ready since %s ago", e2ePlantReady, m.Hostname, scenReadyAgreeWithin+time.Second)
					m.Ready = false
					talosSince[m.Addresses[0]] = time.Now().Add(-scenReadyAgreeWithin - time.Second)
				}
				addr := ""
				if len(m.Addresses) > 0 {
					addr = m.Addresses[0]
				}
				s, read := talos[addr]
				if !read || !s.Spec.Status.Ready || m.Ready {
					delete(talosSince, addr)
					continue
				}
				if _, ok := talosSince[addr]; !ok {
					talosSince[addr] = time.Now()
				}
				var conds []string
				for _, c := range health.Conditions {
					if c.MachineId != nil && *c.MachineId == m.Id && c.Status != client.ConditionStatusTrue {
						conds = append(conds, c.Type+"="+string(c.Status))
					}
				}
				d := fmt.Sprintf("%s (%s): Talos ready for %s, the hub shows it not ready, conditions %v",
					m.Hostname, addr, time.Since(talosSince[addr]).Round(time.Second), conds)
				lag = append(lag, d)
				if time.Since(talosSince[addr]) > scenReadyAgreeWithin {
					late = append(late, d)
				}
			}
		}
		if hubOK && err == nil && len(lag) == 0 && len(talos) == len(all) {
			t.Logf("the hub shows every machine as ready as Talos says it, %s after the request was read done", time.Since(began).Round(time.Second))
			return
		}
		for _, d := range lag {
			t.Logf("+%s: %s", time.Since(began).Round(time.Second), d)
		}
		if len(late) > 0 {
			for _, d := range late {
				t.Errorf("the hub lags behind Talos on a machine's readiness by more than %s: %s", scenReadyAgreeWithin, d)
			}
			if r.plantReady && r.caught != nil && r.caught[e2ePlantReady] == "" {
				r.caught[e2ePlantReady] = "the readiness check"
			}
			t.Logf("The agent's log:\n%s", r.agentLog())
			return
		}
		if time.Since(began) > 10*time.Minute {
			t.Errorf("Talos and the hub could not both be read within 10 minutes after the request (talosctl: %v, hub: %t)", err, hubOK)
			return
		}
		time.Sleep(10 * time.Second)
	}
}

// scenUpgradeLines are the upgrade lines of every agent pod's log.
func scenUpgradeLines(ctx context.Context, a *Access) string {
	out, err := a.kubectl(ctx, nil, "logs", "--namespace", Namespace, "--selector", "app.kubernetes.io/name="+AgentName, "--prefix", "--tail=-1", "--max-log-requests=4")
	if err != nil {
		return fmt.Sprintf("(the agents' logs cannot be read: %v)", err)
	}
	var keep []string
	for _, l := range strings.Split(string(out), "\n") {
		if strings.Contains(l, "upgrade") || strings.Contains(l, "session") || strings.Contains(l, "Lease") {
			keep = append(keep, l)
		}
	}
	return strings.Join(keep, "\n")
}
