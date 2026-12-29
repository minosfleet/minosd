//go:build stand

package apply

// The stand trial of the engine: run by "make stand-apply" against
// clusters of virtual machines made for it (one control plane and one
// worker each, one on Talos 1.13 and one on 1.14), from the host, with the
// clusters' own talosconfig and kubeconfig. Not part of "make check".
//
// On each stand:
//
//  1. It keeps every machine's configuration in memory, and a fingerprint
//     of it (a hash per path), and of the Kubernetes nodes' labels and
//     annotations. It creates the namespace minosd-system for the Events,
//     and refuses to run when it exists already (an attached cluster).
//     The worker is rebooted, so that it has no kept configuration
//     resource, and a rollout to it alone is called off under its try: the
//     try must go back and the worker must keep what it ran, or every later
//     rollout would refuse it as pending.
//  2. A harmless intent (one node label): every machine must end confirmed,
//     the label must reach the Kubernetes nodes, and an Event must stand
//     for each step.
//     The Events are written as the agent's own account (impersonated),
//     under the Role and RoleBinding of manage.yaml.tmpl, which the test
//     creates after it saw the account refused without them. Then the
//     owner's try on the worker (an annotation, one minute): the engine
//     must refuse the worker as pending, and the try must go back.
//  3. An intent that cuts the worker off its network (cutFor: its subnet's
//     two halves routed through an address nobody holds), aimed at the
//     worker alone: the worker must end rolled back by its try window,
//     and hold again what it held after step 2.
//  4. Every machine gets its configuration from step 1 back, and must equal
//     it, parsed, with the nodes' labels and annotations as they were; the
//     gates must pass on every machine. This also runs when a step fails.
//
// It prints no value of a configuration: states, reasons, counts and short
// hashes. It also searches what the engine logged and the Events it wrote
// for the machines' secrets, and prints only how many it found.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/netip"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/siderolabs/talos/pkg/machinery/client"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/agent/nodes"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/readyz"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

func TestStandApply(t *testing.T) {
	ran := 0
	for _, s := range []struct{ env, line string }{{"MINOSD_STAND_113", "1.13"}, {"MINOSD_STAND_114", "1.14"}} {
		dir := os.Getenv(s.env)
		if dir == "" {
			continue
		}
		ran++
		t.Run(s.line, func(t *testing.T) { standApply(t, filepath.Clean(dir), s.line) })
	}
	if ran == 0 {
		t.Fatal("no stand given: set MINOSD_STAND_113 and MINOSD_STAND_114 (make stand-apply)")
	}
}

// fingerprint is a hash per path of a configuration, and one short hash of
// all of them; never a value.
func fingerprint(t *testing.T, raw []byte) (map[string]string, string) {
	t.Helper()
	p, err := loadQuiet(raw)
	if err != nil {
		t.Fatal("a machine's configuration cannot be read")
	}
	fl, err := flatten(p)
	if err != nil {
		t.Fatal("a machine's configuration cannot be flattened")
	}
	out := map[string]string{}
	var lines []string
	for k, e := range fl {
		h := sha256.Sum256([]byte(e.value))
		out[k] = hex.EncodeToString(h[:6])
		lines = append(lines, k+"="+out[k])
	}
	sort.Strings(lines)
	all := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return out, hex.EncodeToString(all[:6])
}

func nodesHash(t *testing.T, cs kubernetes.Interface) string {
	t.Helper()
	// After a control plane's configuration changes, its API server
	// restarts: the list is asked again for up to five minutes.
	var nodes *corev1.NodeList
	var err error
	for end := time.Now().Add(5 * time.Minute); ; time.Sleep(5 * time.Second) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		nodes, err = cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		cancel()
		if err == nil || time.Now().After(end) {
			break
		}
	}
	if err != nil {
		t.Fatal("the nodes cannot be listed for five minutes")
	}
	var lines []string
	for _, n := range nodes.Items {
		for k, v := range n.Labels {
			lines = append(lines, n.Name+" label "+k+"="+v)
		}
		for k, v := range n.Annotations {
			// Kubernetes and the network plugin keep these moving.
			if strings.HasPrefix(k, "node.alpha.kubernetes.io/ttl") || strings.HasPrefix(k, "volumes.kubernetes.io/") {
				continue
			}
			lines = append(lines, n.Name+" annotation "+k+"="+v)
		}
	}
	sort.Strings(lines)
	h := sha256.Sum256([]byte(strings.Join(lines, "\n")))
	return hex.EncodeToString(h[:6])
}

func standApply(t *testing.T, dir, line string) {
	name := filepath.Base(dir)
	if !strings.HasPrefix(name, "minosd-") {
		t.Fatalf("%q is not a stand of this project; the test touches nothing else", name)
	}
	talosconfig := filepath.Join(dir, "talosconfig")
	kcfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: filepath.Join(dir, "kubeconfig")},
		&clientcmd.ConfigOverrides{CurrentContext: "admin@" + name}).ClientConfig()
	if err != nil {
		t.Fatal("the stand's kubeconfig cannot be read")
	}
	cs, err := kubernetes.NewForConfig(kcfg)
	if err != nil {
		t.Fatal("no Kubernetes client for the stand")
	}
	// The agent's own account, as the cluster sees it: Events are written
	// with its rights, which only the switch's Role gives.
	acfg := rest.CopyConfig(kcfg)
	acfg.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + namespace + ":" + deployment}
	agentCS, err := kubernetes.NewForConfig(acfg)
	if err != nil {
		t.Fatal("no Kubernetes client for the stand")
	}
	// The machines are held against the cluster's Nodes, as the agent does:
	// a list without them comes with an error, and nothing is applied on it.
	kubeNodes := observe.NodesOf(cs)
	open := func(ctx context.Context) (Talos, error) { return OpenTalos(ctx, talosconfig, name, nil, kubeNodes) }
	ctx := context.Background()

	// 1. What the stand is now.
	tc, err := open(ctx)
	if err != nil {
		t.Fatal("the stand's Talos API cannot be opened")
	}
	members, err := tc.Members(ctx)
	if err != nil || len(members) < 2 {
		t.Fatalf("the stand's members cannot be read (%d): %v", len(members), err)
	}
	original := map[string][]byte{}
	prints := map[string]map[string]string{}
	var secrets []string
	var workers []string
	cp := ""
	for _, m := range members {
		addr := m.Addresses[0].String()
		raw, err := configText(tc.MachineConfig(ctx, addr))
		if err != nil {
			t.Fatalf("%s: the configuration cannot be read", addr)
		}
		original[addr] = raw
		var all string
		prints[addr], all = fingerprint(t, raw)
		secrets = append(secrets, secretsOf(t, raw)...)
		t.Logf("%s (control plane %v): configuration %s, %d paths", addr, m.ControlPlane, all, len(prints[addr]))
		if m.ControlPlane {
			cp = addr
		} else {
			workers = append(workers, addr)
		}
	}
	if len(workers) == 0 || len(secrets) < 4 {
		t.Fatalf("%d workers and %d secrets found: not a stand this test was written for", len(workers), len(secrets))
	}
	worker := workers[0]
	standReboot(t, ctx, cs, talosconfig, name, worker)
	if _, found, err := tc.StoredConfig(ctx, worker); err != nil || found {
		t.Fatalf("%s: a kept configuration after its reboot: %v, %v; want none", worker, found, err)
	}
	if v, err := tc.ActiveVersion(ctx, worker); err != nil || v != bootVersion {
		t.Fatalf("%s: its active configuration is at version %d after its reboot (%v), want %d", worker, v, err, bootVersion)
	}
	// Another machine without a kept configuration resource and with an
	// apply since its boot is refused as pending, rightly: the stand's own
	// configuration is applied to keep it, which changes nothing in it.
	for addr, raw := range original {
		if v, err := tc.ActiveVersion(ctx, addr); err == nil && v == bootVersion {
			continue
		}
		_, found, err := tc.StoredConfig(ctx, addr)
		if err != nil {
			t.Fatalf("%s: the kept configuration cannot be read", addr)
		}
		if !found {
			if err := tc.Apply(ctx, addr, raw, ModeNoReboot, 0); err != nil {
				t.Fatalf("%s: its own configuration was not taken: %v", addr, err)
			}
			t.Logf("%s had no kept configuration resource: its own configuration applied to keep it", addr)
		}
	}
	_ = tc.Close()
	nodesBefore := nodesHash(t, cs)
	t.Logf("nodes' labels and annotations: %s", nodesBefore)

	if _, err := cs.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{}); err == nil {
		t.Fatalf("%s exists on the stand: it is attached, or a run was left; the test refuses to share it", namespace)
	} else if !apierrors.IsNotFound(err) {
		t.Fatalf("%s cannot be read", namespace)
	}
	if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace,
		Labels: map[string]string{"app.kubernetes.io/part-of": "minosd-stand-test"}}}, metav1.CreateOptions{}); err != nil {
		t.Fatalf("%s cannot be created", namespace)
	}
	reads := standGateReads(t, ctx, cs, kcfg)

	// 4, whatever happens before it.
	restored := false
	defer func() {
		if !restored {
			restore(t, open, original, prints, reads)
		}
		dctx, cancel := context.WithTimeout(context.Background(), 6*time.Minute)
		defer cancel()
		for dctx.Err() == nil {
			// Asked again until the API server answers: it may be
			// restarting after the restore.
			_ = cs.CoreV1().Namespaces().Delete(dctx, namespace, metav1.DeleteOptions{})
			if _, err := cs.CoreV1().Namespaces().Get(dctx, namespace, metav1.GetOptions{}); apierrors.IsNotFound(err) {
				return
			}
			time.Sleep(5 * time.Second)
		}
		t.Errorf("%s was not gone in six minutes", namespace)
	}()

	var log bytes.Buffer
	// Without the switch the agent's account may create no Event.
	probe := &KubeEvents{Client: agentCS.CoreV1().Events(namespace)}
	if err := probe.Record(ctx, Step{Machine: "0.0.0.0", State: Pending}); err == nil {
		t.Fatal("the agent's account created an Event without the manage mode's Role")
	}
	applySwitchRBAC(t, ctx, cs)
	t.Log("the switch's Role and RoleBinding applied from manage.yaml.tmpl; Events are written as the agent's account")

	newEngine := func() *Engine {
		e, err := New(Config{Open: open, Events: &KubeEvents{Client: agentCS.CoreV1().Events(namespace)},
			// The stand has no agent and no Lease: the test's own namespace,
			// read with the stand's credential, stands for the request.
			APIAnswers: func(ctx context.Context) error {
				_, err := cs.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{})
				return err
			},
			APIServer: reads.api, Roles: reads.roles,
			Log: slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))})
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	say := func(what string, r Report, took time.Duration) {
		if r.Refused != "" {
			t.Errorf("%s: the rollout was refused: %s", what, r.Refused)
			return
		}
		for _, m := range r.Machines {
			t.Logf("%s: %s (control plane %v): %s %s", what, m.Machine, m.ControlPlane, m.State, m.Reason)
		}
		t.Logf("%s: %s", what, took.Round(time.Second))
	}

	// Each machine's settings are what an import reads of it, so that they
	// change nothing by themselves; a step adds a text for every machine, or
	// one for the worker alone.
	settings := func(all, own string) []compare.Part {
		t.Helper()
		in := linkclient.Intent{Contract: line, Patches: all}
		for _, m := range members {
			addr := m.Addresses[0].String()
			in.Layers = append(in.Layers, linkclient.Layer{ID: "ly-" + strings.ReplaceAll(addr, ".", "-"), Rank: linkclient.RankMachine, Machine: addr,
				Patches: importedSettings(t, line, original[cp], original[addr])})
		}
		if own != "" {
			in.Layers = append(in.Layers, linkclient.Layer{ID: "ly-own", Rank: linkclient.RankMachine, Machine: worker, Patches: own})
		}
		ps, err := compare.Parts(in)
		if err != nil {
			t.Fatalf("the settings are refused by the hub's checks: %v", err)
		}
		return ps
	}

	// 1, its end: a rollout to the rebooted worker called off under its try.
	start := time.Now()
	r := standCalledOff(t, ctx, open, newEngine(), settings(labels[line], ""), worker)
	say("called off", r, time.Since(start))
	for _, m := range r.Machines {
		if m.Machine == worker && (m.State != RolledBack || m.Reason != ReasonCanceled) {
			t.Errorf("called off: the worker ended %s %s, want rolledBack canceled", m.State, m.Reason)
		}
	}
	tc, err = open(ctx)
	if err != nil {
		t.Fatal("the stand's Talos API cannot be opened")
	}
	if m, found, err := tc.StoredConfig(ctx, worker); err != nil || !found {
		t.Errorf("called off: the worker has no kept configuration (%v)", err)
	} else if raw, err := configText(m, nil); err != nil {
		t.Errorf("called off: the worker's kept configuration has no text (%v)", err)
	} else if fp, all := fingerprint(t, raw); !sameFingerprint(fp, prints[worker]) {
		t.Errorf("called off: the worker keeps %s, not what it ran before the try", all)
	}
	_ = tc.Close()

	// 2. The harmless intent.
	start = time.Now()
	r = newEngine().RunBatched(ctx, settings(labels[line], ""), nil, Batch{}, nil)
	say("label", r, time.Since(start))
	for _, m := range r.Machines {
		if m.State != Confirmed {
			t.Fatalf("label: %s ended %s %s, want confirmed", m.Machine, m.State, m.Reason)
		}
	}
	labelled := 0
	if nodes, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{}); err == nil {
		for _, n := range nodes.Items {
			if n.Labels["minosd.io/apply-test"] == "1" {
				labelled++
			}
		}
	}
	t.Logf("label: %d of %d nodes carry it", labelled, len(members))
	if labelled != len(members) {
		t.Errorf("label: %d of %d nodes carry it", labelled, len(members))
	}
	afterLabel := map[string]map[string]string{}
	tc, err = open(ctx)
	if err != nil {
		t.Fatal("the stand's Talos API cannot be opened")
	}
	for addr := range original {
		raw, err := configText(tc.MachineConfig(ctx, addr))
		if err != nil {
			t.Fatalf("%s: the configuration cannot be read", addr)
		}
		var all string
		afterLabel[addr], all = fingerprint(t, raw)
		t.Logf("label: %s holds %s", addr, all)
	}
	_ = tc.Close()

	// The owner's try on the worker, pending: the engine refuses the
	// worker, and its window takes the try back.
	tc, err = open(ctx)
	if err != nil {
		t.Fatal("the stand's Talos API cannot be opened")
	}
	cur, err := configText(tc.MachineConfig(ctx, worker))
	if err != nil {
		t.Fatal("the worker's configuration cannot be read")
	}
	ownersTry := map[string]string{
		"1.13": "machine:\n  nodeAnnotations:\n    minosd.io/owners-try: \"1\"\n",
		"1.14": "apiVersion: v1alpha1\nkind: KubeNodeConfig\nannotations:\n  minosd.io/owners-try: \"1\"\n",
	}[line]
	if err := tc.Apply(ctx, worker, patched(t, cur, ownersTry), ModeTry, time.Minute); err != nil {
		t.Fatalf("the owner's try was not taken: %v", err)
	}
	cur = nil
	_ = tc.Close()
	start = time.Now()
	r = newEngine().RunBatched(ctx, settings(labels[line], ""), nil, Batch{}, nil)
	say("pending", r, time.Since(start))
	for _, m := range r.Machines {
		if m.Machine == worker && (m.State != Refused || m.Reason != ReasonPending) {
			t.Errorf("pending: the worker ended %s %s, want refused tryPending", m.State, m.Reason)
		}
	}
	time.Sleep(90 * time.Second)
	tc, err = open(ctx)
	if err != nil {
		t.Fatal("the stand's Talos API cannot be opened")
	}
	if raw, err := configText(tc.MachineConfig(ctx, worker)); err != nil {
		t.Error("pending: the worker cannot be read after the owner's window")
	} else if fp, all := fingerprint(t, raw); !sameFingerprint(fp, afterLabel[worker]) {
		t.Errorf("pending: the worker holds %s after the owner's window, not what it held after the label", all)
	} else {
		t.Logf("pending: the owner's try was taken back; the worker holds %s again", all)
	}
	_ = tc.Close()

	// 3. The worker cut off.
	// The rollout is limited to the worker, as a request of chosen
	// machines is: every other machine is not chosen.
	e := newEngine()
	start = time.Now()
	// The request took every warning on, as a person who asks for this does:
	// without that the engine refuses the machine before its try.
	r = e.RunBatched(ctx, settings("", cutFor(netip.MustParseAddr(worker))), []string{worker},
		Batch{Acknowledged: livelist.Words}, nil)
	say("cut", r, time.Since(start))
	var cut []MachineResult
	for _, m := range r.Machines {
		if m.State != NotChosen {
			cut = append(cut, m)
		}
	}
	// The change cuts the connection its own answer comes over: whether the
	// answer is out before the rule is in is chance. With it the gates end the
	// try, without it the engine leaves the try to its window.
	if len(cut) != 1 || cut[0].Machine != worker || cut[0].State != RolledBack ||
		(cut[0].Reason != ReasonGates && cut[0].Reason != ReasonAnswerLost) {
		t.Errorf("cut: want the worker rolled back by its failed gates or its lost answer, and no other machine chosen")
	}
	tc, err = open(ctx)
	if err != nil {
		t.Fatal("the stand's Talos API cannot be opened")
	}
	if raw, err := configText(tc.MachineConfig(ctx, worker)); err != nil {
		t.Errorf("cut: the worker cannot be read after its rollback")
	} else if fp, all := fingerprint(t, raw); !sameFingerprint(fp, afterLabel[worker]) {
		t.Errorf("cut: the worker holds %s, not what it held after the label", all)
	} else {
		t.Logf("cut: the worker holds %s again", all)
	}
	_ = tc.Close()

	// The Events, and what left the engine.
	evs, err := cs.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal("the Events cannot be listed")
	}
	reasons := map[string]int{}
	var evText strings.Builder
	for _, ev := range evs.Items {
		reasons[ev.Reason]++
		evText.WriteString(ev.Message + "\n")
		if ev.InvolvedObject.Kind != "Deployment" || ev.InvolvedObject.Name != deployment || !strings.HasPrefix(ev.Message, "minosd-agent apply: machine ") {
			t.Errorf("an Event of another form: reason %s", ev.Reason)
		}
	}
	t.Logf("Events in %s: %v", namespace, reasons)
	// A refusal writes its Event too: the pending run's two.
	if reasons["ApplyApplying"] != len(members)+2 || reasons["ApplyConfirmed"] != len(members) || reasons["ApplyRolledBack"] != 2 {
		t.Errorf("Events: %v, want an Applying per try, a Confirmed per machine of the label and two RolledBack", reasons)
	}
	found := 0
	for _, s := range secrets {
		if strings.Contains(log.String(), s) || strings.Contains(evText.String(), s) {
			found++
		}
	}
	t.Logf("secrets of the machines in the engine's log and Events: %d of %d looked for; log lines: %d", found, len(secrets), strings.Count(log.String(), "\n"))
	if found != 0 {
		t.Errorf("%d secrets of the machines left the engine", found)
	}

	// 4. Back as it was.
	restore(t, open, original, prints, reads)
	restored = true
	deadline := time.Now().Add(3 * time.Minute)
	for nodesHash(t, cs) != nodesBefore && time.Now().Before(deadline) {
		time.Sleep(5 * time.Second)
	}
	if got := nodesHash(t, cs); got != nodesBefore {
		t.Errorf("restore: the nodes' labels and annotations are %s, were %s", got, nodesBefore)
	} else {
		t.Logf("restore: the nodes' labels and annotations are %s again", got)
	}
}

func sameFingerprint(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

// standReboot reboots a machine and waits until its Node says another boot
// and Ready.
func standReboot(t *testing.T, ctx context.Context, cs kubernetes.Interface, talosconfig, name, addr string) {
	t.Helper()
	boot := func() (id string, ready bool) {
		ns, err := cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
		if err != nil {
			return "", false
		}
		for _, n := range ns.Items {
			for _, a := range n.Status.Addresses {
				if a.Type != corev1.NodeInternalIP || a.Address != addr {
					continue
				}
				for _, c := range n.Status.Conditions {
					ready = ready || c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue
				}
				return n.Status.NodeInfo.BootID, ready
			}
		}
		return "", false
	}
	was, _ := boot()
	if was == "" {
		t.Fatalf("%s: its Node cannot be read", addr)
	}
	c, err := client.New(ctx, client.WithConfigFromFile(talosconfig), client.WithContextName(name))
	if err != nil {
		t.Fatal("no Talos client for the stand")
	}
	defer c.Close() //nolint:errcheck // nothing to lose
	if err := c.Reboot(client.WithNode(ctx, addr)); err != nil {
		t.Fatalf("%s: not rebooted", addr)
	}
	start := time.Now()
	for time.Since(start) < 6*time.Minute {
		time.Sleep(3 * time.Second)
		if id, ready := boot(); ready && id != was {
			t.Logf("%s rebooted: Ready after %s", addr, time.Since(start).Round(time.Second))
			return
		}
	}
	t.Fatalf("%s is not back six minutes after its reboot", addr)
}

// standCalledOff runs a rollout to one machine and calls it off once the
// machine runs the try.
func standCalledOff(t *testing.T, ctx context.Context, open func(context.Context) (Talos, error), e *Engine, l []compare.Part, addr string) Report {
	t.Helper()
	tc, err := open(ctx)
	if err != nil {
		t.Fatal("the stand's Talos API cannot be opened")
	}
	defer tc.Close() //nolint:errcheck // nothing to lose
	before, err := configText(tc.MachineConfig(ctx, addr))
	if err != nil {
		t.Fatalf("%s: the configuration cannot be read", addr)
	}
	rctx, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() {
		for rctx.Err() == nil {
			if now, err := configText(tc.MachineConfig(rctx, addr)); err == nil && !sameConfig(now, before) {
				cancel()
			}
			time.Sleep(200 * time.Millisecond)
		}
	}()
	return e.RunBatched(rctx, l, []string{addr}, Batch{}, nil)
}

// restore applies every machine's configuration from the start, workers
// first, and holds each to its fingerprint and to the gates.
func restore(t *testing.T, open func(context.Context) (Talos, error), original map[string][]byte, prints map[string]map[string]string, reads gateReads) {
	t.Helper()
	ctx := context.Background()
	tc, err := open(ctx)
	if err != nil {
		t.Error("restore: the stand's Talos API cannot be opened")
		return
	}
	defer tc.Close() //nolint:errcheck // nothing to lose
	members, err := tc.Members(ctx)
	if err != nil {
		t.Error("restore: the members cannot be read")
		return
	}
	var cps []target
	sort.SliceStable(members, func(i, j int) bool { return !members[i].ControlPlane && members[j].ControlPlane })
	for _, m := range members {
		if m.ControlPlane {
			cps = append(cps, target{addr: m.Addresses[0].String(), controlPlane: true})
		}
	}
	e, err := New(Config{Open: open, Events: &events{}, Log: slog.New(slog.NewTextHandler(&bytes.Buffer{}, nil)),
		APIAnswers: func(context.Context) error { return nil }, APIServer: reads.api, Roles: reads.roles})
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range members {
		addr := m.Addresses[0].String()
		raw := original[addr]
		deadline := time.Now().Add(4 * time.Minute)
		for {
			// The worker may still be in its window, or coming back.
			now, rerr := configText(tc.MachineConfig(ctx, addr))
			if rerr == nil && sameConfig(now, raw) {
				break
			}
			if rerr == nil {
				if err := tc.Apply(ctx, addr, raw, ModeNoReboot, 0); err != nil {
					t.Logf("restore: %s: the apply was refused (%v); trying again", addr, err)
				}
			}
			if time.Now().After(deadline) {
				t.Errorf("restore: %s does not hold its configuration from the start", addr)
				break
			}
			time.Sleep(5 * time.Second)
		}
		now, err := configText(tc.MachineConfig(ctx, addr))
		if err != nil {
			t.Errorf("restore: %s cannot be read", addr)
			continue
		}
		fp, all := fingerprint(t, now)
		if !sameFingerprint(fp, prints[addr]) {
			t.Errorf("restore: %s holds %s, not its configuration from the start", addr, all)
		} else {
			t.Logf("restore: %s holds %s, its configuration from the start", addr, all)
		}
		healthy := false
		for end := time.Now().Add(3 * time.Minute); time.Now().Before(end); time.Sleep(5 * time.Second) {
			if e.healthy(ctx, tc, target{addr: addr, controlPlane: m.ControlPlane}, cps) {
				healthy = true
				break
			}
		}
		if !healthy {
			t.Errorf("restore: %s does not pass the gates", addr)
		}
	}
}

// gateReads are the gates' reads of the API servers as the agent makes
// them: /readyz through readyz with a token of an account of the test's
// namespace and the stand's cluster CA, and the Nodes' roles read with the
// stand's credential.
type gateReads struct {
	api   *readyz.Reader
	roles *nodes.Roles
}

// standGateReads makes the gates' reads, in the namespace the test made.
// The token is held in memory only, for an hour, and goes with the
// namespace.
func standGateReads(t *testing.T, ctx context.Context, cs kubernetes.Interface, kcfg *rest.Config) gateReads {
	t.Helper()
	if _, err := cs.CoreV1().ServiceAccounts(namespace).Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: deployment}}, metav1.CreateOptions{}); err != nil {
		t.Fatal("the account for the gates' read cannot be created")
	}
	hour := int64(3600)
	tok, err := cs.CoreV1().ServiceAccounts(namespace).CreateToken(ctx, deployment,
		&authenticationv1.TokenRequest{Spec: authenticationv1.TokenRequestSpec{ExpirationSeconds: &hour}}, metav1.CreateOptions{})
	if err != nil || tok.Status.Token == "" {
		t.Fatal("no token for the gates' read")
	}
	api, err := readyz.New(&rest.Config{BearerToken: tok.Status.Token,
		TLSClientConfig: rest.TLSClientConfig{CAData: kcfg.CAData, CAFile: kcfg.CAFile}})
	if err != nil {
		t.Fatal("no reader of the API servers")
	}
	roles, err := nodes.NewRoles(cs)
	if err != nil {
		t.Fatal(err)
	}
	return gateReads{api: api, roles: roles}
}

// applySwitchRBAC creates the Role and RoleBinding of the manage mode as
// manage.yaml.tmpl writes them: its first two documents, which hold no
// value of a cluster.
func applySwitchRBAC(t *testing.T, ctx context.Context, cs kubernetes.Interface) {
	t.Helper()
	raw, err := os.ReadFile("../../attach/templates/manage.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	// The switch's Role and RoleBinding in the agent's namespace; the
	// other documents (the cluster-wide and kube-system rights, the
	// Deployment) are not what this test exercises.
	var role rbacv1.Role
	var binding rbacv1.RoleBinding
	for _, doc := range strings.Split(string(raw), "\n---\n") {
		var head struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Namespace string `json:"namespace"`
			} `json:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &head); err != nil || head.Metadata.Namespace != namespace {
			continue
		}
		switch {
		case head.Kind == "Role" && role.Name == "":
			if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
				t.Fatal("the switch's Role in manage.yaml.tmpl does not parse")
			}
		case head.Kind == "RoleBinding" && binding.Name == "":
			if err := yaml.Unmarshal([]byte(doc), &binding); err != nil {
				t.Fatal("the switch's RoleBinding in manage.yaml.tmpl does not parse")
			}
		}
	}
	if role.Name == "" || binding.Name == "" {
		t.Fatalf("manage.yaml.tmpl holds no Role and RoleBinding in %s", namespace)
	}
	if _, err := cs.RbacV1().Roles(namespace).Create(ctx, &role, metav1.CreateOptions{}); err != nil {
		t.Fatal("the switch's Role cannot be created")
	}
	if _, err := cs.RbacV1().RoleBindings(namespace).Create(ctx, &binding, metav1.CreateOptions{}); err != nil {
		t.Fatal("the switch's RoleBinding cannot be created")
	}
	// RBAC is read by the API server from a cache: wait until it lets the
	// account create.
	time.Sleep(3 * time.Second)
}

// configText is the text of a split read: the owner's part, which on a
// stand without the agent's documents is the machine's configuration as
// Talos gives it.
func configText(m agentdocs.Machine, err error) ([]byte, error) {
	if err != nil {
		return nil, err
	}
	return m.Bytes()
}
