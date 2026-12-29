package upgrade

import (
	"context"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/linkclient"
)

const (
	k8sFrom = "v1.37.2"
	k8sTo   = "v1.37.3"
)

// A patch step on one control plane and one worker: the control plane's
// three static pods, its kube-proxy field and its kubelet, each tried and
// kept, then the worker's kubelet; the agent's own machine last; the
// control plane's images pulled where its pods find them, the kubelets'
// where Talos runs them; every node cordoned, drained and given back.
func TestKubernetesPatchStep(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout = true, 10*time.Minute
	var reps reports
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{Report: reps.add})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	eq(t, "tries", c.tries(), []string{
		"10.0.0.10 apiServer", "10.0.0.10 controllerManager", "10.0.0.10 scheduler", "10.0.0.10 kubeProxy",
		"10.0.0.10 kubelet", "10.0.1.10 kubelet",
	})
	eq(t, "kept", c.written("keep"), []string{"10.0.0.10", "10.0.0.10", "10.0.0.10", "10.0.0.10", "10.0.0.10", "10.0.1.10"})
	eq(t, "pulled into the CRI", c.written("pullcri"), []string{"10.0.0.10", "10.0.0.10", "10.0.0.10"})
	eq(t, "pulled for Talos", c.written("pull"), []string{"10.0.0.10", "10.0.1.10"})
	eq(t, "cordoned", c.written("cordon"), []string{"10.0.0.10", "10.0.1.10"})
	eq(t, "uncordoned", c.written("uncordon"), []string{"10.0.0.10", "10.0.1.10"})
	for _, m := range c.machines {
		if m.kc.active["kubelet"] != "ghcr.io/siderolabs/kubelet:"+k8sTo || m.kc.prev != nil {
			t.Errorf("%s runs %q, pending %v", m.addr, m.kc.active["kubelet"], m.kc.prev != nil)
		}
		if !maps.Equal(m.kc.active, m.kc.stored) {
			t.Errorf("%s does not keep what it runs", m.addr)
		}
	}
	cp := c.m("10.0.0.10").kc.active
	for _, f := range []string{"apiServer", "controllerManager", "scheduler", "kubeProxy"} {
		if want := "registry.k8s.io/kube-" + map[string]string{"apiServer": "apiserver", "controllerManager": "controller-manager", "scheduler": "scheduler", "kubeProxy": "proxy"}[f] + ":" + k8sTo; cp[f] != want {
			t.Errorf("%s: %q, want %q", f, cp[f], want)
		}
	}
	if cp["other"] != "x" {
		t.Error("a field the upgrade does not move changed")
	}
	got := states(rep)
	if got["10.0.0.10"] != "done/" || got["10.0.1.10"] != "done/" {
		t.Errorf("states %v", got)
	}
	if rep.Machines[0].FromVersion != k8sFrom {
		t.Errorf("from %q", rep.Machines[0].FromVersion)
	}
	// Every state a machine went through is on the contract's list.
	seen := map[State]bool{}
	for _, rp := range reps.all {
		for _, m := range rp.Machines {
			seen[m.State] = true
		}
	}
	for _, s := range []State{PullingImages, UpgradingAPIServer, UpgradingControllerManager, UpgradingScheduler, SettingKubeProxy, UpgradingKubelet, Done} {
		if !seen[s] {
			t.Errorf("no report said %s", s)
		}
	}
}

// A kubelet's -fat suffix is kept, and its registry and repository, and
// the image with its suffix is the one whose signature is checked. A
// mirror's repository is not one whose signatures the agent checks: the
// request is refused before any machine changes.
func TestKubernetesKeepsSuffixAndRepository(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	w.kc.active["kubelet"] = "ghcr.io/siderolabs/kubelet:" + k8sFrom + "-fat"
	w.kc.stored = maps.Clone(w.kc.active)
	w.kc.run(w, c.clock)
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if got := w.kc.active["kubelet"]; got != "ghcr.io/siderolabs/kubelet:"+k8sTo+"-fat" {
		t.Errorf("kubelet %q", got)
	}
	if !slices.Contains(c.images, "ghcr.io/siderolabs/kubelet:"+k8sTo+"-fat") {
		t.Errorf("checked %v", c.images)
	}

	c = newKubeCluster(1, 1, k8sFrom)
	w = c.m("10.0.1.10")
	w.kc.active["kubelet"] = "mirror.example:5000/siderolabs/kubelet:" + k8sFrom + "-fat"
	w.kc.stored = maps.Clone(w.kc.active)
	w.kc.run(w, c.clock)
	rep = kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndRefused || rep.Refused != ReasonImageRepository || len(c.writes) != 0 {
		t.Fatalf("a mirror's kubelet: end %q (%q), %v, wrote %v", rep.End, rep.Refused, states(rep), c.writes)
	}
	for _, image := range c.images {
		if strings.HasPrefix(image, "mirror.example") {
			t.Errorf("a mirror's image was read: %s", image)
		}
	}
}

// A gate that does not pass: the change is not kept, Talos takes it back
// at the end of its window, and the request stops there.
func TestKubernetesGateFailureIsRolledBack(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	// The Node keeps saying the old kubelet.
	w.kc.staleNode, w.kc.nodeVersion = true, k8sFrom
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	if got := states(rep)["10.0.1.10"]; got != "failed/tryRolledBack" {
		t.Errorf("worker %s", got)
	}
	if got := w.kc.active["kubelet"]; got != "ghcr.io/siderolabs/kubelet:"+k8sFrom || w.kc.prev != nil {
		t.Errorf("worker runs %q, pending %v", got, w.kc.prev != nil)
	}
	if slices.Contains(c.written("keep"), "10.0.1.10") {
		t.Error("the change that failed its gates was kept")
	}
}

// A kubelet whose Node is Ready only with the heartbeat it had before the
// change does not pass: that Ready may be the old kubelet's.
func TestKubernetesStaleHeartbeatDoesNotPass(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").kc.noHeartbeat = true
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed || states(rep)["10.0.1.10"] != "failed/tryRolledBack" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
}

// A kubelet whose Node says the target with a new heartbeat and Ready
// false does not pass.
func TestKubernetesNotReadyKubeletDoesNotPass(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").kc.notReadyOn = k8sTo
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed || states(rep)["10.0.1.10"] != "failed/tryRolledBack" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
}

// A control plane's static pod that does not come back Ready on the
// target stops the request before any kubelet moves.
func TestKubernetesStaticPodGate(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.0.10").kc.stuck = map[string]bool{"scheduler": true}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed || states(rep)["10.0.0.10"] != "failed/tryRolledBack" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	eq(t, "tries", c.tries(), []string{"10.0.0.10 apiServer", "10.0.0.10 controllerManager", "10.0.0.10 scheduler"})
	if states(rep)["10.0.1.10"] != "skipped/halted" {
		t.Errorf("worker %v", states(rep))
	}
}

// A static pod that runs the target and is not Ready stops the request.
func TestKubernetesStaticPodNotReady(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.0.10").podNotReady = map[string]bool{"controllerManager": true}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed || states(rep)["10.0.0.10"] != "failed/tryRolledBack" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	eq(t, "tries", c.tries(), []string{"10.0.0.10 apiServer", "10.0.0.10 controllerManager"})
}

// Refusals of the whole request, each before any machine changes.
func TestKubernetesRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(c *cluster, r *Request)
		why  Reason
		end  End
	}{
		{"a control plane left out", func(c *cluster, r *Request) { r.Machines = []string{"10.0.1.10"} }, ReasonCPsFirst, EndRefused},
		{"two minors", func(c *cluster, r *Request) { r.ToVersion = "v1.37.3"; setK8s(c, "10.0.1.10", "v1.35.9") }, ReasonPath, EndPathRefused},
		{"back", func(c *cluster, r *Request) { r.ToVersion = "v1.37.1" }, ReasonNotNewer, EndPathRefused},
		{"a machine newer", func(c *cluster, r *Request) { setK8s(c, "10.0.1.10", "v1.37.4") }, ReasonNotNewer, EndPathRefused},
		{"Talos does not support it", func(c *cluster, r *Request) { c.m("10.0.1.10").version = "v1.13.9" }, ReasonK8sNotSupported, EndPathRefused},
		{"a machine of a line not supported yet", func(c *cluster, r *Request) { c.m("10.0.1.10").version = "v1.15.0" }, ReasonK8sNotSupported, EndPathRefused},
		{"pinned by digest", func(c *cluster, r *Request) {
			setField(c, "10.0.0.10", "scheduler", "registry.k8s.io/kube-scheduler:"+k8sFrom+"@sha256:"+repeat64)
		}, ReasonImagePinned, EndRefused},
		{"a tag not a version", func(c *cluster, r *Request) {
			setField(c, "10.0.0.10", "apiServer", "registry.k8s.io/kube-apiserver:latest")
		}, ReasonImagePinned, EndRefused},
		{"a field not set", func(c *cluster, r *Request) { setField(c, "10.0.0.10", "controllerManager", "") }, ReasonImageNotSet, EndRefused},
		{"not built", func(c *cluster, r *Request) { setField(c, "10.0.1.10", "noBuild", "kubelet") }, ReasonImageNotBuilt, EndRefused},
		{"kube-proxy not set, not built", func(c *cluster, r *Request) {
			setField(c, "10.0.0.10", "kubeProxy", "")
			setField(c, "10.0.0.10", "noBuild", "kubeProxy")
		}, ReasonImageNotBuilt, EndRefused},
		{"a try pending", func(c *cluster, r *Request) { c.m("10.0.1.10").kc.stored["other"] = "y" }, ReasonTryPending, EndRefused},
		{"a try pending, nothing stored", func(c *cluster, r *Request) { c.m("10.0.1.10").kc.stored = nil }, ReasonTryPending, EndRefused},
		{"a schematic", func(c *cluster, r *Request) { r.Schematic = empty }, ReasonBadRequest, EndRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			r := kreq(k8sTo)
			tc.edit(c, &r)
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
			if rep.End != tc.end || rep.Refused != tc.why {
				t.Fatalf("end %q refused %q, want %q %q; %v", rep.End, rep.Refused, tc.end, tc.why, states(rep))
			}
			if len(c.tries()) != 0 || len(c.written("pull")) != 0 || len(c.written("pullcri")) != 0 {
				t.Errorf("a machine changed: %v", c.writes)
			}
		})
	}
}

const repeat64 = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

// setK8s makes a machine run and name Kubernetes v.
func setK8s(c *cluster, addr, v string) {
	m := c.m(addr)
	for f, image := range m.kc.active {
		if repo, _, suffix, ok := splitImage(image); ok {
			m.kc.active[f] = repo + ":" + v + suffix
		}
	}
	m.kc.stored = maps.Clone(m.kc.active)
	m.kc.run(m, c.clock)
}

func setField(c *cluster, addr, field, value string) {
	m := c.m(addr)
	if value == "" {
		delete(m.kc.active, field)
	} else {
		m.kc.active[field] = value
	}
	m.kc.stored = maps.Clone(m.kc.active)
}

// disableProxyAfter disables kube-proxy on node, active and kept, once
// its scheduler's change is kept and read back: right after the read of
// what is kept that ends the scheduler's step.
type disableProxyAfter struct {
	fc
	node  string
	armed *bool
}

func (d disableProxyAfter) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	err := d.fc.Apply(ctx, node, cfg, try, window)
	if !try && node == d.node && decodeCfg(cfg)["scheduler"] == "registry.k8s.io/kube-scheduler:"+k8sTo && decodeCfg(cfg)["proxyDisabled"] == "" {
		*d.armed = true
	}
	return err
}

func (d disableProxyAfter) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	raw, found, err := d.fc.Stored(ctx, node)
	if node == d.node && *d.armed {
		*d.armed = false
		d.c.mu.Lock()
		k := d.c.m(node).kc
		k.active["proxyDisabled"] = "true"
		k.stored = maps.Clone(k.active)
		k.version++
		d.c.mu.Unlock()
	}
	return raw, found, err
}

// A machine on the target already is not touched; its state says so.
func TestKubernetesAlreadyAt(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setK8s(c, "10.0.0.10", k8sTo)
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || states(rep)["10.0.0.10"] != "alreadyAt/" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	eq(t, "tries", c.tries(), []string{"10.0.1.10 kubelet"})
}

// On a patch step too, when the agent's own machine is the control plane
// (and so goes last), the control plane's static pods move before the
// worker's kubelet, and no kubelet moves past an API server.
func TestKubernetesPatchStepOwnControlPlaneFirst(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	eq(t, "tries", c.tries(), []string{"10.0.0.10 apiServer", "10.0.0.10 controllerManager", "10.0.0.10 scheduler",
		"10.0.0.10 kubeProxy", "10.0.1.10 kubelet", "10.0.0.10 kubelet"})
}

// A minor step on two control planes moves both control planes' static
// pods before any kubelet: no kubelet is ever newer than an API server.
func TestKubernetesMinorStepMovesControlPlanesFirst(t *testing.T) {
	c := newKubeCluster(3, 1, "v1.36.5")
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq("v1.37.3"), Control{})
	if rep.End != "" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	got := c.tries()
	firstKubelet := slices.IndexFunc(got, func(s string) bool { return s[len(s)-7:] == "kubelet" })
	for i, s := range got {
		if s[len(s)-9:] == "apiServer" && i > firstKubelet {
			t.Fatalf("an API server moved after a kubelet: %v", got)
		}
	}
	if len(got) != 3*5+1 {
		t.Errorf("tries %v", got)
	}
}

// On several control planes every API server moves before any controller
// manager or scheduler, as talosctl upgrade-k8s orders them: a component
// reaches the API through KubePrism, which balances over every API
// server, and must never be newer than one of them. The agent's own
// control plane, with no standby, goes last in each pass.
func TestKubernetesEveryAPIServerMovesFirst(t *testing.T) {
	for _, own := range []string{"10.0.1.10", "10.0.0.10"} {
		t.Run(own, func(t *testing.T) {
			c := newKubeCluster(3, 1, "v1.36.5")
			rep := kubeEngine(t, c, own).Run(context.Background(), kreq("v1.37.3"), Control{})
			if rep.End != "" {
				t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			got := c.tries()
			lastAPI, firstOther := -1, len(got)
			for i, s := range got {
				switch {
				case strings.HasSuffix(s, " apiServer"):
					lastAPI = i
				case strings.HasSuffix(s, " controllerManager"), strings.HasSuffix(s, " scheduler"):
					firstOther = min(firstOther, i)
				}
			}
			if lastAPI < 0 || lastAPI > firstOther {
				t.Fatalf("a controller manager or scheduler moved before every API server: %v", got)
			}
			apis := []string{"10.0.0.10 apiServer", "10.0.0.11 apiServer", "10.0.0.12 apiServer"}
			if own == "10.0.0.10" {
				apis = []string{"10.0.0.11 apiServer", "10.0.0.12 apiServer", "10.0.0.10 apiServer"}
			}
			eq(t, "API servers", got[:3], apis)
			if own == "10.0.0.10" {
				eq(t, "the rest of the own control plane last", got[9:12], []string{
					"10.0.0.10 controllerManager", "10.0.0.10 scheduler", "10.0.0.10 kubeProxy"})
			}
			if len(got) != 3*5+1 {
				t.Errorf("tries %v", got)
			}
		})
	}
}

// Right before a kubelet change, a control plane whose API server runs an
// older minor than the target stops the machine.
func TestKubernetesKubeletNeverPassesAnAPIServer(t *testing.T) {
	c := newKubeCluster(2, 1, "v1.36.5")
	e := kubeEngine(t, c, "10.0.1.10")
	r := &run{e: e, req: kreq("v1.37.3"), toEnd: context.Background()}
	r.entries, _ = e.members(context.Background(), ft{c}, nil)
	if why := r.apiServersAt(context.Background()); why != ReasonAPIServerBehind {
		t.Fatalf("got %q", why)
	}
	setK8s(c, "10.0.0.10", "v1.37.0")
	if why := r.apiServersAt(context.Background()); why != ReasonAPIServerBehind {
		t.Fatalf("one moved: got %q", why)
	}
	setK8s(c, "10.0.0.11", "v1.37.0")
	if why := r.apiServersAt(context.Background()); why != ReasonAPIServerBehind {
		t.Fatalf("both on the target's minor, a patch below it: got %q", why)
	}
	setK8s(c, "10.0.0.10", "v1.37.3")
	setK8s(c, "10.0.0.11", "v1.37.3")
	if why := r.apiServersAt(context.Background()); why != "" {
		t.Fatalf("both moved: got %q", why)
	}
}

// Talos refuses the try: the machine keeps its configuration, and the
// request stops.
func TestKubernetesApplyRefused(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.0.10").kc.applyRefused = true
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndMachineFailed || states(rep)["10.0.0.10"] != "failed/applyRefused" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
}

// A machine that is applying another configuration is read again and
// tried again, then given up.
func TestKubernetesLocked(t *testing.T) {
	c := newKubeCluster(1, 0, k8sFrom)
	c.m("10.0.0.10").kc.locked = 2
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" {
		t.Fatalf("two locks: end %q, %v", rep.End, states(rep))
	}
	c = newKubeCluster(1, 0, k8sFrom)
	c.m("10.0.0.10").kc.locked = 100
	rep = kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndMachineFailed || states(rep)["10.0.0.10"] != "failed/configLocked" {
		t.Fatalf("locked: end %q, %v", rep.End, states(rep))
	}
}

// A confirmation whose answer is lost: the machine may keep the change or
// not; the engine says it did not see the rollback.
func TestKubernetesConfirmLost(t *testing.T) {
	c := newKubeCluster(1, 0, k8sFrom)
	c.m("10.0.0.10").kc.confirmLost = true
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndMachineFailed || states(rep)["10.0.0.10"] != "failed/rollbackNotSeen" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
}

// A try whose answer is lost and that took: the window decides; Talos
// takes it back.
func TestKubernetesTryAnswerLost(t *testing.T) {
	c := newKubeCluster(1, 0, k8sFrom)
	c.m("10.0.0.10").kc.tryLost = true
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndMachineFailed || states(rep)["10.0.0.10"] != "failed/rollbackNotSeen" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	if c.m("10.0.0.10").kc.prev != nil || c.m("10.0.0.10").kc.active["apiServer"] != "registry.k8s.io/kube-apiserver:"+k8sFrom {
		t.Error("the lost try was not taken back")
	}
}

// fenceAfterTry is a Talos API whose apply of field ends the fence: the
// Lease lost while the API server restarts.
func fenceAfterTry(c *cluster, field string, cut func()) func(*Config) {
	return func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return cutConfigs{fc{c}, field, cut}, nil }
	}
}

type cutConfigs struct {
	fc
	field string
	cut   func()
}

func (cc cutConfigs) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	err := cc.fc.Apply(ctx, node, cfg, try, window)
	if try && decodeCfg(cfg)[cc.field] != "" && cc.cut != nil {
		cc.cut()
	}
	return err
}

// The session that takes over a run in the same process (its Lease lost
// while the API server restarted) confirms the try still pending: the API
// server is tried once and kept.
func TestKubernetesTakeoverConfirmsItsOwnTry(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	fence, cut := context.WithCancel(context.Background())
	once := false
	e := kubeEngine(t, c, "10.0.1.10", fenceAfterTry(c, "apiServer", func() {
		if !once {
			once = true
			cut()
		}
	}))
	var last Report
	rep := e.Run(fence, kreq(k8sTo), Control{Fence: fence, Report: func(r Report) {
		if fence.Err() == nil {
			last = r
		}
	}})
	if states(rep)["10.0.0.10"] != "failed/canceled" {
		t.Fatalf("first session: %v", states(rep))
	}
	if p := c.m("10.0.0.10").kc.prev; p == nil {
		t.Fatal("the try is not pending after the fence")
	}
	// The next session, in the same process, from the last report the hub
	// took.
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep = e.Run(context.Background(), r, Control{})
	if rep.End != "" {
		t.Fatalf("takeover: end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if n := slices.Index(c.tries(), "10.0.0.10 apiServer"); n < 0 || slices.Index(c.tries()[n+1:], "10.0.0.10 apiServer") >= 0 {
		t.Errorf("the API server was not tried once: %v", c.tries())
	}
	if c.m("10.0.0.10").kc.prev != nil || c.m("10.0.0.10").kc.stored["apiServer"] != "registry.k8s.io/kube-apiserver:"+k8sTo {
		t.Error("the API server's change was not kept")
	}
}

// A session of another process finds this request's try pending and does
// not know when it was made: it waits for Talos to take it back, then
// makes the change again.
// A try this process made that is pending too late to confirm (inside the
// margin before its window ends) is not adopted: the session waits for
// Talos to take it back and tries the change again.
func TestKubernetesTakeoverTooLateWaitsForTheRollback(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	fence, cut := context.WithCancel(context.Background())
	once := false
	e := kubeEngine(t, c, "10.0.1.10", fenceAfterTry(c, "apiServer", func() {
		if !once {
			once = true
			cut()
		}
	}))
	var last Report
	e.Run(fence, kreq(k8sTo), Control{Fence: fence, Report: func(r Report) {
		if fence.Err() == nil {
			last = r
		}
	}})
	if c.m("10.0.0.10").kc.prev == nil {
		t.Fatal("the try is not pending after the fence")
	}
	c.mu.Lock()
	c.clock = c.clock.Add(DefaultControlPlaneWindow - DefaultMargin/2)
	c.mu.Unlock()
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := e.Run(context.Background(), r, Control{})
	if rep.End != "" {
		t.Fatalf("takeover: end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	n := 0
	for _, tr := range c.tries() {
		if tr == "10.0.0.10 apiServer" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("the API server was tried %d times, want 2 (the late try waited out): %v", n, c.tries())
	}
}

// lateConfigs is a Talos API whose first read of the active configuration
// after a try of field comes when the window is almost over: inside the
// margin, before Talos takes the try back.
type lateConfigs struct {
	fc
	field string
	armed *bool
}

func (lc lateConfigs) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	err := lc.fc.Apply(ctx, node, cfg, try, window)
	if try && err == nil && decodeCfg(cfg)[lc.field] != "" {
		*lc.armed = true
	}
	return err
}

func (lc lateConfigs) Active(ctx context.Context, node string) ([]byte, error) {
	if *lc.armed {
		*lc.armed = false
		lc.c.mu.Lock()
		lc.c.clock = lc.c.clock.Add(DefaultWorkerWindow - DefaultMargin/2)
		lc.c.mu.Unlock()
	}
	return lc.fc.Active(ctx, node)
}

// A change whose gates passed is not kept when its window has less than
// the margin left at the confirmation: Talos takes it back.
func TestKubernetesConfirmTooLate(t *testing.T) {
	c := newKubeCluster(0, 1, k8sFrom)
	armed := false
	e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return lateConfigs{fc{c}, "kubelet", &armed}, nil }
	})
	rep := e.Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed || states(rep)["10.0.1.10"] != "failed/tryRolledBack" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	if slices.Contains(c.written("keep"), "10.0.1.10") {
		t.Error("a change was kept inside the margin")
	}
}

// failingConfigs is a Talos API whose reads of node's configuration fail
// while *left is above zero, one fewer each time.
type failingConfigs struct {
	fc
	node string
	left *int
}

func (f failingConfigs) failed(node string) bool {
	if node == f.node && *f.left > 0 {
		*f.left--
		return true
	}
	return false
}

func (f failingConfigs) Active(ctx context.Context, node string) ([]byte, error) {
	if f.failed(node) {
		return nil, errFake
	}
	return f.fc.Active(ctx, node)
}

func (f failingConfigs) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	if f.failed(node) {
		return nil, false, errFake
	}
	return f.fc.Stored(ctx, node)
}

// Reads of a machine's configuration that fail for a few seconds (the
// cluster's DNS away while a control plane is drained) are read again; a
// machine whose configuration cannot be read for longer ends configUnread.
func TestKubernetesConfigReadsAreTriedAgain(t *testing.T) {
	for _, tc := range []struct {
		name  string
		fails int
		end   bool
	}{{"three failed reads", 3, true}, {"reads that keep failing", 1 << 20, false}} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			left := tc.fails
			e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.OpenConfigs = func(context.Context) (Configs, error) { return failingConfigs{fc{c}, "10.0.1.10", &left}, nil }
			})
			began := c.now()
			rep := e.Run(context.Background(), kreq(k8sTo), Control{})
			if tc.end {
				if rep.End != "" || states(rep)["10.0.1.10"] != "done/" {
					t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
				}
				return
			}
			if rep.End == "" || (rep.Refused != ReasonConfigUnread && states(rep)["10.0.1.10"] != "failed/configUnread") {
				t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			if c.now().Sub(began) < DefaultReadRetry-DefaultPoll {
				t.Errorf("gave up after %s, before %s", c.now().Sub(began), DefaultReadRetry-DefaultPoll)
			}
		})
	}
}

func TestKubernetesTakeoverByAnotherProcessWaitsForTheRollback(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	fence, cut := context.WithCancel(context.Background())
	e := kubeEngine(t, c, "10.0.1.10", fenceAfterTry(c, "apiServer", cut))
	var last Report
	e.Run(fence, kreq(k8sTo), Control{Fence: fence, Report: func(r Report) {
		if fence.Err() == nil {
			last = r
		}
	}})
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != "" {
		t.Fatalf("takeover: end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	n := 0
	for _, s := range c.tries() {
		if s == "10.0.0.10 apiServer" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("the API server was tried %d times: %v", n, c.tries())
	}
}

// A configuration pending that is not this request's refuses the machine
// at a takeover too.
func TestKubernetesTakeoverRefusesAnotherPendingChange(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	cp := c.m("10.0.0.10")
	cp.kc.prev, cp.kc.rollbackAt = maps.Clone(cp.kc.active), c.clock.Add(time.Hour)
	cp.kc.active["other"] = "owner"
	r := kreq(k8sTo)
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: UpgradingAPIServer, Started: c.clock}, {Machine: "10.0.1.10", State: Pending}}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != EndMachineFailed || states(rep)["10.0.0.10"] != "failed/tryPending" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	if len(c.tries()) != 0 {
		t.Errorf("tried %v", c.tries())
	}
}

// The words of a Kubernetes upgrade are on the engine's lists.
func TestKubernetesWordsAreListed(t *testing.T) {
	for _, s := range []State{PullingImages, UpgradingAPIServer, UpgradingControllerManager, UpgradingScheduler, SettingKubeProxy, UpgradingKubelet} {
		if !slices.Contains(States, s) || s.final() {
			t.Errorf("state %s", s)
		}
	}
	for _, c := range []component{compAPIServer, compControllerManager, compScheduler, compProxy, compKubelet} {
		if !slices.Contains(States, c.state) {
			t.Errorf("component %s", c.name)
		}
	}
}

func TestSplitImage(t *testing.T) {
	for in, want := range map[string][3]string{
		"registry.k8s.io/kube-apiserver:v1.37.2":          {"registry.k8s.io/kube-apiserver", "v1.37.2", ""},
		"ghcr.io/siderolabs/kubelet:v1.37.2-fat":          {"ghcr.io/siderolabs/kubelet", "v1.37.2", "-fat"},
		"localhost:5000/kubelet:v1.38.0-rc.1-slim":        {"localhost:5000/kubelet", "v1.38.0-rc.1", "-slim"},
		"registry.k8s.io/kube-apiserver:v1.37.2@sha256:x": {},
		"registry.k8s.io/kube-apiserver":                  {},
		"localhost:5000/kube-apiserver":                   {},
		"registry.k8s.io/kube-apiserver:1.37.2":           {},
		"registry.k8s.io/kube-apiserver:v1.37.2-dirty":    {},
	} {
		repo, v, suffix, ok := splitImage(in)
		if got := [3]string{repo, v, suffix}; got != want || ok != (want[0] != "") {
			t.Errorf("%s: %v %v", in, got, ok)
		}
	}
	if v := imageVersion("registry.k8s.io/kube-apiserver:v1.37.2@sha256:x"); v != "v1.37.2" {
		t.Errorf("pinned: %q", v)
	}
}

// A control plane whose kube-proxy field is not set gets it set as
// talosctl upgrade-k8s sets it, to the default repository at the target,
// tried and kept like the other fields, so that Talos renders kube-proxy at
// the target; one that disables kube-proxy is left as it is.
func TestAnUnsetKubeProxyIsSetAsTalosctlSetsIt(t *testing.T) {
	t.Run("not set", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		setField(c, "10.0.0.10", "kubeProxy", "")
		c.m("10.0.0.10").kc.run(c.m("10.0.0.10"), c.clock)
		rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
		if rep.End != "" {
			t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
		}
		if !slices.Contains(c.tries(), "10.0.0.10 kubeProxy") {
			t.Errorf("kube-proxy's field was not tried: %v", c.tries())
		}
		cp := c.m("10.0.0.10").kc
		if want := DefaultProxyRepository + ":" + k8sTo; cp.active["kubeProxy"] != want || cp.stored["kubeProxy"] != want {
			t.Errorf("kube-proxy's field %q, kept %q; want %q", cp.active["kubeProxy"], cp.stored["kubeProxy"], want)
		}
	})
	t.Run("disabled after the plan", func(t *testing.T) {
		// The plan reads the field unset with kube-proxy on; once the
		// scheduler is kept and read back, the owner disables kube-proxy
		// beside the request. The field is not set: the machine ends
		// configChanged at kube-proxy's step.
		c := newKubeCluster(1, 1, k8sFrom)
		setField(c, "10.0.0.10", "kubeProxy", "")
		c.m("10.0.0.10").kc.run(c.m("10.0.0.10"), c.clock)
		e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
			armed := new(bool)
			cfg.OpenConfigs = func(context.Context) (Configs, error) { return disableProxyAfter{fc{c}, "10.0.0.10", armed}, nil }
		})
		rep := e.Run(context.Background(), kreq(k8sTo), Control{})
		if got := states(rep)["10.0.0.10"]; got != "failed/configChanged" {
			t.Errorf("the control plane: %q (end %q), %v", got, rep.End, states(rep))
		}
		if slices.Contains(c.tries(), "10.0.0.10 kubeProxy") || c.m("10.0.0.10").kc.active["kubeProxy"] != "" {
			t.Errorf("kube-proxy, disabled since the plan, was set: %v %q", c.tries(), c.m("10.0.0.10").kc.active["kubeProxy"])
		}
		if c.m("10.0.0.10").kc.active["scheduler"] != "registry.k8s.io/kube-scheduler:"+k8sTo {
			t.Errorf("the scheduler was not moved first: %v", c.tries())
		}
	})
	t.Run("disabled", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		setField(c, "10.0.0.10", "kubeProxy", "")
		setField(c, "10.0.0.10", "proxyDisabled", "true")
		c.m("10.0.0.10").kc.run(c.m("10.0.0.10"), c.clock)
		rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
		if rep.End != "" {
			t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
		}
		if slices.Contains(c.tries(), "10.0.0.10 kubeProxy") || c.m("10.0.0.10").kc.active["kubeProxy"] != "" {
			t.Errorf("kube-proxy, disabled, was set: %v %q", c.tries(), c.m("10.0.0.10").kc.active["kubeProxy"])
		}
	})
}

// A control plane with kube-proxy off says what the run does with its image
// field: it moves the version of an image that is named, or has no such step.
// Where kube-proxy is on, and on a worker, nothing is said. A session that
// takes the run over says it still of a machine that is done.
func TestAKubeProxyThatIsOffIsSaid(t *testing.T) {
	for _, tc := range []struct{ name, image, disabled, want string }{
		{"on", "registry.k8s.io/kube-proxy:" + k8sFrom, "", ""},
		{"on, no image named", "", "", ""},
		{"off, an image named", "registry.k8s.io/kube-proxy:" + k8sFrom, "true", ProxyVersionOnly},
		{"off, the image at the version", "registry.k8s.io/kube-proxy:" + k8sTo, "true", ProxyVersionOnly},
		{"off, no image named", "", "true", ProxyNoImage},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			setField(c, "10.0.0.10", "kubeProxy", tc.image)
			// A worker's configuration may say it too: it has no such step.
			setField(c, "10.0.0.10", "proxyDisabled", tc.disabled)
			setField(c, "10.0.1.10", "proxyDisabled", tc.disabled)
			c.m("10.0.0.10").kc.run(c.m("10.0.0.10"), c.clock)
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
			if rep.End != "" {
				t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			if m := stepOf(rep, "10.0.0.10"); m.ProxyOff != tc.want {
				t.Errorf("the control plane says %q, want %q", m.ProxyOff, tc.want)
			}
			if m := stepOf(rep, "10.0.1.10"); m.ProxyOff != "" {
				t.Errorf("a worker says %q", m.ProxyOff)
			}
			if moved := slices.Contains(c.tries(), "10.0.0.10 kubeProxy"); tc.want == ProxyNoImage && moved {
				t.Errorf("a field was moved where none is said to be: %v", c.tries())
			}
			if l := stepOfLink(ProgressOf("ur-1", rep), "10.0.0.10"); l.KubeProxyOff != tc.want {
				t.Errorf("the hub is told %q, want %q", l.KubeProxyOff, tc.want)
			}
		})
	}
	t.Run("taken over", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		setK8s(c, "10.0.0.10", k8sTo)
		o := linkclient.UpgradeOffer{Request: "ur-1", Kubernetes: true, ToVersion: k8sTo, Takeover: true, Last: []linkclient.UpgradeMachineStep{
			{Machine: "10.0.0.10", ControlPlane: true, State: string(Done), KubeProxyOff: ProxyNoImage}, {Machine: "10.0.1.10", State: string(Pending)}}}
		r := kreq(k8sTo)
		r.Last = RequestOf(o).Last
		rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
		if m := stepOf(rep, "10.0.0.10"); m.State != Done || m.ProxyOff != ProxyNoImage {
			t.Errorf("after the takeover: %s, %q (end %q)", m.State, m.ProxyOff, rep.End)
		}
	})
}

// A machine that kept nothing since its boot first keeps what it runs, so
// that a try Talos took back does not shut it for the next request; one
// that kept something is only tried.
func TestKubernetesTryTakenBackAfterABootLeavesTheMachineOpen(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	w.kc.stored, w.kc.version, w.kc.noHeartbeat = nil, 1, true
	was := maps.Clone(w.kc.active)
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/tryRolledBack" {
		t.Fatalf("the worker's kubelet gives no heartbeat, and it ended %q", got)
	}
	if !maps.Equal(w.kc.stored, was) {
		t.Fatalf("the worker does not keep what it ran before the try: %v", w.kc.stored)
	}
	w.kc.noHeartbeat = false
	rep = kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || states(rep)["10.0.1.10"] != "done/" {
		t.Fatalf("the next request: end %q, %v", rep.End, states(rep))
	}
	keeps := 0
	for _, wr := range c.writes {
		if wr == "keep 10.0.1.10" {
			keeps++
		}
	}
	if keeps != 2 {
		t.Errorf("the worker was kept %d times, want what it ran and the change: %v", keeps, c.writes)
	}
}

// Before the first try after a boot nothing is kept over a configuration
// that changed, and a machine that does not take what it runs is tried all
// the same.
func TestKubernetesKeepsWhatAMachineRunsOnlyUnchanged(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	w.kc.stored, w.kc.version, w.kc.locked = nil, 1, 100
	rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/configLocked" {
		t.Errorf("Talos stays busy, and the worker ended %q", got)
	}
	if slices.Contains(c.tries(), "10.0.1.10 kubelet") {
		t.Errorf("tried on a machine that stays busy: %v", c.writes)
	}

	c = newKubeCluster(1, 1, k8sFrom)
	w = c.m("10.0.1.10")
	w.kc.stored, w.kc.version, w.kc.keepRefused = nil, 1, true
	rep = kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
	if !slices.Contains(c.tries(), "10.0.1.10 kubelet") {
		t.Errorf("not tried after what it runs was refused: %v, %v", states(rep), c.writes)
	}
}

// keepReads runs what a test set after a read of a machine's configuration,
// by what was read and which read of it, and after an apply that keeps.
type keepReads struct {
	fc
	node  string
	seen  map[string]int
	after map[string]func()
}

func (k keepReads) did(node, what string) {
	if node != k.node {
		return
	}
	k.seen[what]++
	if f := k.after[what+" "+strconv.Itoa(k.seen[what])]; f != nil {
		f()
	}
}

func (k keepReads) Active(ctx context.Context, node string) ([]byte, error) {
	defer k.did(node, "active")
	return k.fc.Active(ctx, node)
}

func (k keepReads) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	defer k.did(node, "stored")
	return k.fc.Stored(ctx, node)
}

func (k keepReads) ActiveVersion(ctx context.Context, node string) (uint64, error) {
	defer k.did(node, "version")
	return k.fc.ActiveVersion(ctx, node)
}

func (k keepReads) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	if !try {
		defer k.did(node, "keep")
	}
	return k.fc.Apply(ctx, node, cfg, try, window)
}

// Before a machine's configuration is kept for it, everything is asked
// again: whether this process may still write, what the machine runs, and
// what it keeps. What another did meanwhile is neither overwritten nor
// tried over.
func TestKubernetesKeepsNothingOverWhatChangedMeanwhile(t *testing.T) {
	const w = "10.0.1.10"
	other := func(m map[string]string) map[string]string {
		m = maps.Clone(m)
		m["other"] = "by-the-owner"
		return m
	}
	before := maps.Clone(newKubeCluster(1, 1, k8sFrom).m(w).kc.active)
	for name, c := range map[string]struct {
		at     string
		do     func(k *kfake, live *atomic.Bool)
		locked int
		lost   bool
		want   string
		keeps  int
		tried  bool
	}{
		// The version reads: the plan, the machine's step, before the keep.
		"it stops being live before the keep": {at: "version 3", want: "failed/canceled",
			do: func(_ *kfake, live *atomic.Bool) { live.Store(false) }},
		"it stops being live while Talos is busy": {at: "keep 1", locked: 2, want: "failed/canceled", keeps: 1,
			do: func(_ *kfake, live *atomic.Bool) { live.Store(false) }},
		"another's change after the last look for a try": {at: "version 3", want: "failed/configChanged",
			do: func(k *kfake, _ *atomic.Bool) { k.active, k.version = other(k.active), 2 }},
		"another's change right after the keep": {at: "keep 1", want: "failed/configChanged", keeps: 1,
			do: func(k *kfake, _ *atomic.Bool) { k.active, k.version = other(k.active), 3 }},
		"the owner stages a configuration before the keep": {at: "version 2", want: "failed/tryPending",
			do: func(k *kfake, _ *atomic.Bool) { k.stored = other(k.active) }},
		// The stored reads: the plan, the machine's step, two before the
		// keep, then those that wait for it, the last one when an apply's
		// time is over.
		"the keep's answer is lost and it lands before the try": {at: "stored 11", lost: true, want: "done/", keeps: 2, tried: true,
			do: func(k *kfake, _ *atomic.Bool) {
				k.active = decodeCfg(encodeCfg(before))
				k.stored, k.prev, k.version, k.keepRefused = maps.Clone(before), nil, k.version+1, false
			}},
		"written to since, and as it was before": {at: "version 2", want: "done/", keeps: 1, tried: true,
			do: func(k *kfake, _ *atomic.Bool) { k.version = 3 }},
	} {
		t.Run(name, func(t *testing.T) {
			cl := newKubeCluster(1, 1, k8sFrom)
			k := cl.m(w).kc
			k.stored, k.version, k.locked, k.keepRefused = nil, 1, c.locked, c.lost
			var live atomic.Bool
			live.Store(true)
			seen := map[string]int{}
			e := kubeEngine(t, cl, "10.0.0.10", func(cfg *Config) {
				cfg.OpenConfigs = func(context.Context) (Configs, error) {
					return keepReads{fc{cl}, w, seen, map[string]func(){c.at: func() {
						cl.mu.Lock()
						defer cl.mu.Unlock()
						c.do(k, &live)
					}}}, nil
				}
			})
			rep := e.Run(context.Background(), kreq(k8sTo), Control{Live: live.Load})
			keeps := 0
			for _, wr := range cl.writes {
				if wr == "keep "+w {
					keeps++
				}
			}
			if got := states(rep)[w]; got != c.want || keeps != c.keeps || slices.Contains(cl.tries(), w+" kubelet") != c.tried {
				t.Errorf("the worker ended %q with %d keeps, writes %v; want %q, %d keeps, tried %v; reads %v", got, keeps, cl.writes, c.want, c.keeps, c.tried, seen)
			}
		})
	}
}
