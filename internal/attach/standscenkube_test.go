//go:build stand

package attach

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The scenario suite's Kubernetes step (make stand-scenario-kube): one
// upgrade request of every machine of a cluster of any size, with the
// drain, through the API, watched from the cluster's side every few
// seconds for the two orders an upgrade must never break:
//
//   - the version skew: no kubelet newer than any API server;
//   - the API servers first: no controller manager or scheduler on the
//     new version while an API server is still on the old one.
//
// Then every kubelet and control-plane pod is on the new version, the
// cluster is healthy, and `talosctl upgrade-k8s --dry-run` finds nothing
// left.

// scenKubeEvery is how often the watcher reads the cluster.
const scenKubeEvery = 5 * time.Second

type e2eScenKubeRun struct {
	a         *Access
	hub       *e2eHub
	clusterID string
	out       string
	cleanup   *e2eCleanup
	pods      func() string
	agentLog  func() string
	// plantSkew makes the watcher's first reading show a kubelet newer
	// than every API server; the watcher must catch it (STAND_PLANT=skew).
	plantSkew bool
	caught    map[string]string
}

func e2eScenKube(t *testing.T, r *e2eScenKubeRun) {
	t.Helper()
	ctx := context.Background()
	a, hub := r.a, r.hub
	base := "/api/v1alpha1/clusters/" + r.clusterID
	to := os.Getenv("MINOSD_E2E_KUBE_TO")
	if to == "" {
		t.Fatal("the scenario's Kubernetes step needs MINOSD_E2E_KUBE_TO")
	}
	plan, err := a.BuildPlan(ctx)
	if err != nil {
		t.Fatalf("reading the machines: %v", err)
	}
	var cps []Node
	for _, n := range plan.Facts.Nodes {
		if n.ControlPlane {
			cps = append(cps, n)
		}
	}
	if len(cps) == 0 {
		t.Fatal("no control plane")
	}

	// read takes one look at the versions; a value it cannot read is
	// "unread".
	read := func() skewReading {
		rd := skewReading{at: time.Now(), kubelets: map[string]string{}, apiserver: map[string]string{}, others: map[string]string{}}
		out, err := a.kubectl(ctx, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.name} {.status.nodeInfo.kubeletVersion}{"\n"}{end}`)
		if err == nil {
			for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
				if f := strings.Fields(line); len(f) == 2 {
					rd.kubelets[f[0]] = f[1]
				}
			}
		}
		out, err = a.kubectl(ctx, nil, "--namespace", "kube-system", "get", "pods", "-o",
			`jsonpath={range .items[*]}{.metadata.name} {.spec.nodeName} {.spec.containers[0].image}{"\n"}{end}`)
		if err != nil {
			return rd
		}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			f := strings.Fields(line)
			if len(f) != 3 {
				continue
			}
			for _, c := range []string{"kube-apiserver", "kube-controller-manager", "kube-scheduler"} {
				if f[0] != c+"-"+f[1] {
					continue
				}
				tag := imageTag(f[2])
				if tag == "" {
					tag = "unread"
				}
				if c == "kube-apiserver" {
					rd.apiserver[f[1]] = tag
				} else {
					rd.others[c+"/"+f[1]] = tag
				}
			}
		}
		return rd
	}
	start := read()
	from := ""
	for n, v := range start.kubelets {
		if from == "" {
			from = v
		}
		if v != from {
			t.Fatalf("the step needs every kubelet on one version: %s is %s, another %s", n, v, from)
		}
	}
	if !below(from, to) || len(start.apiserver) != len(cps) {
		t.Fatalf("the step needs every kubelet below %s and an API server on each of %d control planes: %+v", to, len(cps), start)
	}
	t.Logf("the Kubernetes step begins: %d machines, %d control planes, from %s to %s", len(plan.Facts.Nodes), len(cps), from, to)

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
		t.Log("cleaning up the Kubernetes step: the observe mode back, every node schedulable")
		if err := observeAgain(); err != nil {
			t.Errorf("THE AGENT MAY STILL BE IN THE MANAGE MODE: %v", err)
		}
		for _, n := range plan.Facts.Nodes {
			if _, err := a.kubectl(ctx, nil, "uncordon", n.Name); err != nil {
				t.Errorf("THE NODE %s MAY STAY CORDONED: %v", n.Name, err)
			}
		}
	})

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

	e2eScenCheck(t, r, base, to)

	// The watcher, from before the request to its end.
	var (
		mu       sync.Mutex
		broken   []string
		readings int
	)
	stop := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		tick := time.NewTicker(scenKubeEvery)
		defer tick.Stop()
		planted := r.plantSkew
		for {
			rd := read()
			if planted {
				for n := range rd.kubelets {
					rd.kubelets[n] = to
					break
				}
				planted = false
			}
			b := skewBroken(rd)
			mu.Lock()
			readings++
			if b != "" && (len(broken) == 0 || !strings.HasSuffix(broken[len(broken)-1], b)) {
				broken = append(broken, rd.at.Format("15:04:05")+" "+b)
			}
			mu.Unlock()
			select {
			case <-stop:
				return
			case <-tick.C:
			}
		}
	}()
	stopWatch := func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
		<-stopped
	}
	defer stopWatch()

	// One request of every machine, with the drain.
	body := client.UpgradeRequestCreate{Kind: client.UpgradeKindKubernetes, ToVersion: to, Drain: ptrTo(true), DrainTimeoutSeconds: ptrTo(int32(300))}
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
	began, last := time.Now(), ""
	// The pod that holds the agent's Lease is deleted once in the middle
	// of the request (step 10 of the walk): the standby takes the run over.
	killed := ""
	holder := func() string {
		out, err := a.kubectl(ctx, nil, "--namespace", Namespace, "get", "lease", AgentName, "-o", "jsonpath={.spec.holderIdentity}")
		if err != nil {
			return ""
		}
		pod, _, _ := strings.Cut(strings.TrimSpace(string(out)), "_")
		return pod
	}
	for deadline := began.Add(75 * time.Minute); ; time.Sleep(5 * time.Second) {
		if code := hub.call(http.MethodGet, base+"/upgrade-requests/"+ur.Id, nil, nil, &ur); code != http.StatusOK {
			t.Fatalf("reading the request: %d", code)
		}
		var ms []string
		for _, m := range ur.Machines {
			reason := ""
			if m.Reason != nil {
				reason = " " + *m.Reason
			}
			ms = append(ms, fmt.Sprintf("%s %s%s", m.Machine, m.State, reason))
		}
		if mf := ur.Manifests; mf != nil {
			ms = append(ms, "manifests "+string(mf.State))
		}
		if d := string(ur.State) + "; " + strings.Join(ms, "; "); d != last {
			t.Logf("+%s: %s", time.Since(began).Round(time.Second), d)
			last = d
		}
		if ur.State == client.UpgradeDone || ur.State == client.UpgradeFailed || ur.State == client.UpgradeCanceled {
			break
		}
		if ur.State == client.UpgradePaused {
			t.Fatalf("the request paused (a held drain?): %s\nThe pods:\n%s", last, r.pods())
		}
		if killed == "" && ur.State == client.UpgradeRunning {
			done, inStep := 0, false
			for _, m := range ur.Machines {
				switch m.State {
				case client.MachineUpgradeDone:
					done++
				case client.MachineUpgradePending, client.MachineUpgradeNotChosen, client.MachineUpgradeAlreadyAt:
				default:
					inStep = true
				}
			}
			if pod := holder(); done > 0 && inStep && pod != "" {
				if _, err := a.kubectl(ctx, nil, "--namespace", Namespace, "delete", "pod", pod, "--wait=false"); err != nil {
					t.Fatalf("deleting the pod that holds the Lease, %s: %v", pod, err)
				}
				killed = pod
				t.Logf("+%s: the pod that holds the agent's Lease, %s, is deleted with a machine in a step", time.Since(began).Round(time.Second), pod)
			}
		}
		if time.Now().After(deadline) {
			t.Fatalf("the request is not done after 75 minutes: %s\nThe agent's log:\n%s", last, r.agentLog())
		}
	}
	stopWatch()
	mu.Lock()
	t.Logf("the watcher read the cluster %d times, every %s", readings, scenKubeEvery)
	for _, b := range broken {
		t.Errorf("the upgrade broke an order Kubernetes needs: %s", b)
	}
	if r.plantSkew && len(broken) > 0 && r.caught != nil && r.caught[e2ePlantSkew] == "" {
		r.caught[e2ePlantSkew] = "the version skew watcher"
	}
	mu.Unlock()
	if ur.State != client.UpgradeDone {
		t.Fatalf("the request ended %s: %s", ur.State, last)
	}
	switch now := holder(); {
	case killed == "":
		t.Errorf("the pod that holds the Lease was never deleted in the middle of the request")
	case now == killed || now == "":
		t.Errorf("after the request the Lease is held by %q; the pod deleted was %s", now, killed)
	default:
		t.Logf("the standby %s took the run over from %s", now, killed)
	}

	// Every kubelet and control-plane pod on the new version.
	end := read()
	for n, v := range end.kubelets {
		if v != to {
			t.Errorf("after the request the kubelet of %s is %s, want %s", n, v, to)
		}
	}
	for n, v := range end.apiserver {
		if v != to {
			t.Errorf("after the request the API server on %s runs %s, want %s", n, v, to)
		}
	}
	for c, v := range end.others {
		if v != to {
			t.Errorf("after the request %s runs %s, want %s", c, v, to)
		}
	}
	if plan, err = a.BuildPlan(ctx); err != nil {
		t.Fatalf("reading the machines: %v", err)
	}
	if err := health(a, plan.Facts, false); err != nil {
		t.Errorf("talosctl health after the request: %v", err)
	}
	// talosctl upgrade-k8s --dry-run finds nothing left; only counts are
	// printed (a bootstrap token's Secret is among what it reads).
	out, err := a.talosctl(ctx, []string{cps[0].Address}, "upgrade-k8s", "--to", strings.TrimPrefix(to, "v"), "--dry-run")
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
	t.Logf("talosctl upgrade-k8s --dry-run: manifests %v, %d diff lines (not printed)", actions, diffLines)
	if !inSync || actions["unchanged"] == 0 || len(actions) != 1 || diffLines != 0 {
		t.Errorf("talosctl upgrade-k8s --dry-run after the agent's sync: reached the manifests %v, actions %v, %d diff lines; want only unchanged", inSync, actions, diffLines)
	}

	// A stale apply (D264's scenario): one worker's kubelet image put back
	// to the version before the request, as an apply of an older file
	// would. The hub must say the cluster went back, and stop saying it
	// once the image is current again.
	e2eScenWentBack(t, r, plan, from, to, readCluster)

	// Back to observe, and the hub shows it.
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

// e2eScenCheck asks for a check of the upgrade that follows: it ends ready
// with nothing a request would be refused for, says what the sync of the
// bootstrap manifests would write, and writes nothing itself: every object
// of the kinds a sync writes is the same one, at the same generation and
// with the same writers, before and after.
func e2eScenCheck(t *testing.T, r *e2eScenKubeRun, base, to string) {
	t.Helper()
	objects := func() map[string]string {
		t.Helper()
		out, err := r.a.kubectl(context.Background(), nil, "get", "--all-namespaces", "--show-managed-fields",
			"configmaps,serviceaccounts,services,daemonsets.apps,deployments.apps,namespaces,roles,rolebindings,clusterroles,clusterrolebindings,customresourcedefinitions", "-o",
			`jsonpath={range .items[*]}{.kind} {.metadata.namespace}/{.metadata.name}{"\t"}{.metadata.uid} {.metadata.generation} {.metadata.managedFields[*].manager}{"\n"}{end}`)
		if err != nil {
			t.Fatalf("reading the objects a sync writes: %v", err)
		}
		m := map[string]string{}
		for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
			k, v, _ := strings.Cut(line, "\t")
			m[k] = v
		}
		return m
	}
	before := objects()
	var c client.UpgradeCheckRequest
	began := time.Now()
	for deadline := began.Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
		var raw json.RawMessage
		code := r.hub.callWith(http.MethodPost, base+"/upgrade-checks", client.UpgradeCheckRequestCreate{Kind: client.UpgradeKindKubernetes, ToVersion: to}, &raw)
		if code/100 == 2 {
			if err := json.Unmarshal(raw, &c); err != nil {
				t.Fatal("the check's answer cannot be read")
			}
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("a check of the upgrade is refused with %d after 5 minutes: %s", code, raw)
		}
	}
	for deadline := began.Add(8 * time.Minute); c.State == client.UpgradeCheckPending || c.State == client.UpgradeCheckChecking; time.Sleep(3 * time.Second) {
		if code := r.hub.call(http.MethodGet, base+"/upgrade-checks/"+c.Id, nil, nil, &c); code != http.StatusOK {
			t.Fatalf("reading the check: %d", code)
		}
		if time.Now().After(deadline) {
			t.Fatalf("the check has no answer after 8 minutes: %+v\nThe agent's log:\n%s", c, r.agentLog())
		}
	}
	would := map[string]int{}
	for _, m := range c.Manifests {
		would[string(m.Action)+" "+m.Kind]++
	}
	t.Logf("the check ended %s after %s: findings %+v; the sync would write %v", c.State, time.Since(began).Round(time.Second), c.Findings, would)
	if c.State != client.UpgradeCheckReady || c.RefusedBecause != nil || !c.ManifestsRead {
		t.Fatalf("the check of an upgrade that must pass: %+v\nThe agent's log:\n%s", c, r.agentLog())
	}
	after := objects()
	for k, v := range before {
		if after[k] != v {
			t.Errorf("the check changed %s: %q, was %q", k, after[k], v)
		}
	}
	for k, v := range after {
		if _, ok := before[k]; !ok {
			t.Errorf("the check made %s: %q", k, v)
		}
	}
}

// kubeMinorChurn says whether a difference from the start is what the API
// server of a new Kubernetes minor creates for itself on its first start:
// API kinds it serves, its own system: roles and bindings, the service
// accounts of its new controllers, a version's APIService, and its serving
// trust bundle. Only the scenario's step, which moves a minor, takes these;
// the stand runs no workload of its own in kube-system.
func kubeMinorChurn(u string) bool {
	if strings.HasPrefix(u, "a new kind of object: ") {
		return true
	}
	for _, p := range []string{
		"clusterroles.rbac.authorization.k8s.io /system:",
		"clusterrolebindings.rbac.authorization.k8s.io /system:",
		"apiservices.apiregistration.k8s.io /v1",
		"clustertrustbundles.certificates.k8s.io /kubernetes.io:",
		"serviceaccounts kube-system/",
	} {
		for _, verb := range []string{"changed: ", "added: "} {
			if strings.HasPrefix(u, verb+p) {
				return true
			}
		}
	}
	return false
}

// drainedChurn says whether a difference is what draining every machine in
// turn leaves of the owner's own add-ons (minosd-mix): a pod made again, the
// addresses that follow it, a StatefulSet's pod under its old name with its
// token's volume renamed; and the default Kubernetes 1.37 writes into a
// StatefulSet, which stays when the version goes back.
func drainedChurn(u string) bool {
	if u == "changed: statefulsets.apps argocd/argocd-application-controller at .spec.updateStrategy.rollingUpdate.maxUnavailable" {
		return true
	}
	if strings.HasPrefix(u, "added: pods ") || strings.HasPrefix(u, "removed: pods ") {
		return true
	}
	what, at, ok := strings.Cut(u, " at ")
	if !ok {
		return false
	}
	var form *regexp.Regexp
	switch {
	case strings.HasPrefix(what, "changed: endpoints "), strings.HasPrefix(what, "changed: endpointslices.discovery.k8s.io "):
		form = drainedAddress
	case strings.HasPrefix(what, "changed: pods "):
		form = drainedPod
	default:
		return false
	}
	for _, f := range strings.Split(at, ", ") {
		if !form.MatchString(f) {
			return false
		}
	}
	return true
}

var (
	drainedAddress = regexp.MustCompile(`^\.(metadata\.annotations\.endpoints\.kubernetes\.io/last-change-trigger-time|metadata\.generation|endpoints\[\d+\]\.(addresses\[\d+\]|nodeName|targetRef\.(name|uid))|subsets\[\d+\]\.addresses\[\d+\]\.(ip|nodeName|targetRef\.(name|uid)))$`)
	drainedPod     = regexp.MustCompile(`^\.(metadata\.(creationTimestamp|uid)|spec\.nodeName|spec\.containers\[\d+\]\.volumeMounts\[\d+\]\.name|spec\.volumes\[\d+\]\.name)$`)
)

func TestDrainedChurn(t *testing.T) {
	for u, want := range map[string]bool{
		"added: pods argocd/argocd-server-7dd44799f7-t44fr": true,
		"changed: endpoints argocd/argocd-server at .metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time, .subsets[0].addresses[0].ip, .subsets[0].addresses[0].targetRef.uid": true,
		"changed: endpointslices.discovery.k8s.io flux-system/source-watcher-xpvv8 at .endpoints[0].addresses[0], .endpoints[0].nodeName, .metadata.generation":                                  true,
		"changed: pods argocd/argocd-application-controller-0 at .metadata.creationTimestamp, .metadata.uid, .spec.containers[0].volumeMounts[5].name, .spec.volumes[5].name":                    true,
		"changed: statefulsets.apps argocd/argocd-application-controller at .spec.updateStrategy.rollingUpdate.maxUnavailable":                                                                   true,
		"changed: statefulsets.apps argocd/argocd-application-controller at .spec.replicas":                                                                                                      false,
		"changed: pods argocd/argocd-application-controller-0 at .metadata.uid, .spec.containers[0].image":                                                                                       false,
		"changed: endpoints argocd/argocd-server at .subsets[0].ports[0].port":                                                                                                                   false,
		"changed: deployments.apps argocd/argocd-server at .spec.template":                                                                                                                       false,
		"removed: customresourcedefinitions.apiextensions.k8s.io /applications.argoproj.io":                                                                                                      false,
		"removed: configmaps argocd/argocd-cm": false,
	} {
		if got := drainedChurn(u); got != want {
			t.Errorf("%q: %v, want %v", u, got, want)
		}
	}
}

// talosMinorSyncChurn says whether a difference is what the Kubernetes
// step's manifests sync changes after the Talos step moved the cluster to
// a new Talos minor: the sync applies that minor's bootstrap manifests, so
// Flannel's DaemonSet, its revision and its configuration follow them.
func talosMinorSyncChurn(u string) bool {
	for _, p := range []string{"daemonsets.apps kube-system/kube-flannel", "controllerrevisions.apps kube-system/kube-flannel-", "configmaps kube-system/kube-flannel-cfg "} {
		for _, verb := range []string{"changed: ", "added: ", "removed: "} {
			if strings.HasPrefix(u, verb+p) {
				return true
			}
		}
	}
	return false
}

func TestTalosMinorSyncChurn(t *testing.T) {
	for u, want := range map[string]bool{
		"added: controllerrevisions.apps kube-system/kube-flannel-69f94946b6":                          true,
		"changed: configmaps kube-system/kube-flannel-cfg at .data.net-conf.json":                      true,
		"changed: daemonsets.apps kube-system/kube-flannel at .spec.template.spec.containers[0].image": true,
		"changed: configmaps kube-system/kube-flannel-cfg-other at .data":                              false,
		"changed: daemonsets.apps kube-system/node at .spec":                                           false,
		"removed: configmaps kube-system/coredns":                                                      false,
	} {
		if got := talosMinorSyncChurn(u); got != want {
			t.Errorf("talosMinorSyncChurn(%q) = %v, want %v", u, got, want)
		}
	}
}

func TestKubeMinorChurn(t *testing.T) {
	for u, want := range map[string]bool{
		"a new kind of object: clustertrustbundles.certificates.k8s.io":                                        true,
		"added: clusterrolebindings.rbac.authorization.k8s.io /system:controller:podcertificaterequestcleaner": true,
		"changed: clusterroles.rbac.authorization.k8s.io /system:node at .rules":                               true,
		"added: serviceaccounts kube-system/storage-version-migrator-controller":                               true,
		"added: apiservices.apiregistration.k8s.io /v1.storagemigration.k8s.io":                                true,
		"removed: clusterroles.rbac.authorization.k8s.io /system:node":                                         false,
		"added: clusterroles.rbac.authorization.k8s.io /owners-role":                                           false,
		"added: serviceaccounts default/someone":                                                               false,
		"changed: deployments.apps default/web at .spec":                                                       false,
	} {
		if got := kubeMinorChurn(u); got != want {
			t.Errorf("%q: %v, want %v", u, got, want)
		}
	}
}

// kubeBehind is the kubernetes entry of a cluster's observed behind, or nil.
func kubeBehind(c client.Cluster) *client.ClusterBehind {
	if c.Observed == nil || c.Observed.Behind == nil {
		return nil
	}
	for _, b := range *c.Observed.Behind {
		if b.Kind == client.UpgradeKindKubernetes {
			return &b
		}
	}
	return nil
}

func e2eScenWentBack(t *testing.T, r *e2eScenKubeRun, plan *Plan, from, to string, readCluster func() client.Cluster) {
	t.Helper()
	var worker *Node
	for i := range plan.Facts.Nodes {
		if !plan.Facts.Nodes[i].ControlPlane {
			worker = &plan.Facts.Nodes[i]
			break
		}
	}
	if worker == nil {
		t.Log("went back: no worker, not tried")
		return
	}
	if b := kubeBehind(readCluster()); b != nil {
		t.Errorf("went back: the hub says the cluster went back right after the upgrade: %+v", *b)
	}
	put := func(version string) {
		t.Helper()
		image := "ghcr.io/siderolabs/kubelet:" + version
		dir := t.TempDir()
		doc, legacy := dir+"/doc.yaml", dir+"/legacy.yaml"
		if err := os.WriteFile(doc, []byte("apiVersion: v1alpha1\nkind: KubeletConfig\nimage: "+image+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(legacy, []byte("machine:\n  kubelet:\n    image: "+image+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Talos 1.14 holds the image in KubeletConfig, 1.13 in machine.kubelet.
		if _, err := r.a.talosctl(context.Background(), []string{worker.Address}, "patch", "machineconfig", "--patch", "@"+doc, "--mode=no-reboot"); err != nil {
			mustTalosctl(t, r.a, []string{worker.Address}, "patch", "machineconfig", "--patch", "@"+legacy, "--mode=no-reboot")
		}
	}
	r.cleanup.add(func() { put(to) })
	put(from)
	var seen *client.ClusterBehind
	for deadline := time.Now().Add(5 * time.Minute); seen == nil; time.Sleep(5 * time.Second) {
		if seen = kubeBehind(readCluster()); seen == nil && time.Now().After(deadline) {
			t.Errorf("went back: the hub does not say so 5 minutes after %s's kubelet image was put back to %s", worker.Name, from)
			break
		}
	}
	if seen != nil {
		if seen.Expected != to || len(seen.Older) != 1 || seen.Older[0] != from {
			t.Errorf("went back: %+v, want expected %s and older [%s]", *seen, to, from)
		} else {
			t.Logf("went back: the hub says %s -> %s, request %s", seen.Expected, seen.Older[0], seen.RequestId)
		}
	}
	put(to)
	for deadline := time.Now().Add(5 * time.Minute); kubeBehind(readCluster()) != nil; time.Sleep(5 * time.Second) {
		if time.Now().After(deadline) {
			t.Errorf("went back: the hub still says so 5 minutes after %s's kubelet image was put back to %s", worker.Name, to)
			break
		}
	}
}
