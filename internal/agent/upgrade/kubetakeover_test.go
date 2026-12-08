package upgrade

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"strings"
	"sync"
	"testing"
	"time"
)

// cutAt is a Talos API that ends the fence right after a try that changes
// field on node: the Lease lost while that change runs.
type cutAt struct {
	fc
	node, field string
	cut         func()
}

func (cc cutAt) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	cc.c.mu.Lock()
	was := cc.c.m(node).kc.active[cc.field]
	cc.c.mu.Unlock()
	err := cc.fc.Apply(ctx, node, cfg, try, window)
	if try && node == cc.node && decodeCfg(cfg)[cc.field] != was {
		cc.cut()
	}
	return err
}

// fencedAt runs a first session whose fence ends right after the try of
// field on node, and returns its engine and the last report the hub took.
func fencedAt(t *testing.T, c *cluster, own, node, field string) (*Engine, Report) {
	t.Helper()
	e, taken := fencedRun(t, c, own, node, field, kreq(k8sTo))
	if len(taken) == 0 {
		return e, Report{}
	}
	return e, taken[len(taken)-1]
}

// fencedRun is fencedAt for the request r, with every report the hub took.
func fencedRun(t *testing.T, c *cluster, own, node, field string, r Request) (*Engine, []Report) {
	t.Helper()
	fence, cut := context.WithCancel(context.Background())
	var once sync.Once
	e := kubeEngine(t, c, own, func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) {
			return cutAt{fc{c}, node, field, func() { once.Do(cut) }}, nil
		}
	})
	var mu sync.Mutex
	var taken []Report
	e.Run(fence, r, Control{Fence: fence, Report: func(rp Report) {
		mu.Lock()
		defer mu.Unlock()
		if fence.Err() == nil {
			taken = append(taken, rp)
		}
	}})
	if c.m(node).kc.prev == nil {
		t.Fatalf("the try of %s is not pending after the fence: %v", field, c.tries())
	}
	mu.Lock()
	defer mu.Unlock()
	return e, taken
}

func (c *cluster) triedTimes(node, field string) int {
	n := 0
	for _, tr := range c.tries() {
		if tr == node+" "+field {
			n++
		}
	}
	return n
}

// A try left pending by a lost Lease, of any field of a control plane, is
// judged at its own field: the session of the same process adopts it,
// reads that field's gates and keeps it (one try); a session of another
// process waits until Talos takes it back and makes the change again (two
// tries). The fields the plan moved before it are not tried again.
func TestKubernetesTakeoverOfEveryField(t *testing.T) {
	for _, field := range []string{"apiServer", "controllerManager", "scheduler", "kubeProxy", "kubelet"} {
		for _, same := range []bool{true, false} {
			name := field + " other process"
			if same {
				name = field + " same process"
			}
			t.Run(name, func(t *testing.T) {
				c := newKubeCluster(1, 1, k8sFrom)
				e, last := fencedAt(t, c, "10.0.1.10", "10.0.0.10", field)
				if !same {
					e = kubeEngine(t, c, "10.0.1.10")
				}
				r := kreq(k8sTo)
				r.Last = last.Machines
				rep := e.Run(context.Background(), r, Control{})
				if rep.End != "" {
					t.Fatalf("takeover: end %q (%q), %v", rep.End, rep.Refused, states(rep))
				}
				want := 2
				if same {
					want = 1
				}
				if n := c.triedTimes("10.0.0.10", field); n != want {
					t.Errorf("%s tried %d times, want %d: %v", field, n, want, c.tries())
				}
				cp := c.m("10.0.0.10")
				for f, image := range cp.kc.stored {
					if f != "other" && imageVersion(image) != k8sTo {
						t.Errorf("%s keeps %q", f, image)
					}
					if f != "other" && f != field && c.triedTimes("10.0.0.10", f) != 1 {
						t.Errorf("%s tried %d times: %v", f, c.triedTimes("10.0.0.10", f), c.tries())
					}
				}
				if cp.kc.prev != nil {
					t.Error("a try is still pending")
				}
			})
		}
	}
}

// A try pending of the controller manager, whose pod does not move to the
// target, is not kept by the session that adopts it at the API server's
// field: the API server's gates say nothing of the controller manager.
func TestKubernetesTakeoverAdoptsOnlyAtItsField(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.0.10").kc.stuck = map[string]bool{"controllerManager": true}
	e, last := fencedAt(t, c, "10.0.1.10", "10.0.0.10", "controllerManager")
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := e.Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.0.10"]; got != "failed/tryRolledBack" {
		t.Errorf("control plane %s (end %q)", got, rep.End)
	}
	if got := c.m("10.0.0.10").kc.stored["controllerManager"]; imageVersion(got) != k8sFrom {
		t.Errorf("the controller manager's try was kept: %q", got)
	}
}

// A machine kept a configuration (staged by someone else) after the try a
// session of this process left pending: the try is not adopted, since
// keeping it would keep that configuration; the machine is refused.
func TestKubernetesTakeoverRefusesAStagedConfiguration(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	e, last := fencedAt(t, c, "10.0.1.10", "10.0.0.10", "apiServer")
	c.mu.Lock()
	c.m("10.0.0.10").kc.stored["other"] = "staged"
	c.mu.Unlock()
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := e.Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.0.10"]; got != "failed/tryPending" {
		t.Errorf("control plane %s (end %q)", got, rep.End)
	}
	if len(c.written("keep")) != 0 {
		t.Errorf("kept %v", c.written("keep"))
	}
}

// Talos took back a worker's kubelet try that a session of this process
// left pending, and someone staged a configuration since. The session that
// takes over does not make the change again: its apply would replace the
// staged configuration. The machine is refused, and what was staged stays.
func TestKubernetesARolledBackTryWithAStagedConfigurationIsNotMadeAgain(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setK8s(c, "10.0.0.10", k8sTo)
	e, last := fencedAt(t, c, "10.0.0.10", "10.0.1.10", "kubelet")
	w := c.m("10.0.1.10")
	_ = c.sleep(context.Background(), DefaultWorkerWindow+time.Second)
	if _, err := (fc{c}).Active(context.Background(), "10.0.1.10"); err != nil || w.kc.prev != nil {
		t.Fatalf("Talos did not take the try back: %v", err)
	}
	c.mu.Lock()
	w.kc.stored["other"] = "staged-by-the-owner"
	c.mu.Unlock()
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := e.Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/tryPending" {
		t.Errorf("worker %s (end %q)", got, rep.End)
	}
	if n := c.triedTimes("10.0.1.10", "kubelet"); n != 1 {
		t.Errorf("the kubelet tried %d times: %v", n, c.tries())
	}
	if got := w.kc.stored["other"]; got != "staged-by-the-owner" {
		t.Errorf("the staged configuration was replaced: %q", got)
	}
}

// A worker's kubelet try that a session of this process left pending is
// adopted by the next session of the same process, whichever report of the
// first session the hub holds last (its drain, or its kubelet's change);
// its gates do not pass, Talos takes it back, and the node stays cordoned,
// as after a try the session made itself.
func TestKubernetesAnAdoptedKubeletTryKeepsItsCordon(t *testing.T) {
	for _, held := range []string{"draining/", "upgradingKubelet/"} {
		t.Run(strings.TrimSuffix(held, "/"), func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			setK8s(c, "10.0.0.10", k8sTo)
			w := c.m("10.0.1.10")
			w.kc.staleNode, w.kc.nodeVersion = true, k8sFrom
			r := kreq(k8sTo)
			r.Drain, r.DrainTimeout = true, 10*time.Minute
			e, taken := fencedRun(t, c, "10.0.0.10", "10.0.1.10", "kubelet", r)
			var last Report
			for _, rp := range taken {
				if strings.HasPrefix(states(rp)["10.0.1.10"], held) {
					last = rp
				}
			}
			if last.Machines == nil {
				t.Fatalf("no report of %s was taken: %d reports", held, len(taken))
			}
			var log bytes.Buffer
			e.cfg.Log = slog.New(slog.NewTextHandler(&log, nil))
			r.Last = last.Machines
			rep := e.Run(context.Background(), r, Control{})
			if got := states(rep)["10.0.1.10"]; got != "failed/tryRolledBack" {
				t.Fatalf("worker %s (end %q)", got, rep.End)
			}
			if n := c.triedTimes("10.0.1.10", "kubelet"); n != 1 {
				t.Errorf("the kubelet tried %d times, want the one adopted: %v", n, c.tries())
			}
			if !c.cordoned["10.0.1.10"] || len(c.written("uncordon")) != 0 {
				t.Errorf("the node of an adopted kubelet taken back was given back: %v", c.written("uncordon"))
			}
			if !strings.Contains(log.String(), "a change this process tried is still pending") {
				t.Errorf("the try was not adopted:\n%s", log.String())
			}
			if !strings.Contains(log.String(), "stays cordoned") {
				t.Errorf("the log does not say the cordon stays:\n%s", log.String())
			}
		})
	}
}

// The session taken over sent a worker's kubelet try before its report
// said so: the report the hub holds says the worker is pending, and the
// worker runs the target under a try. The worker is not already at the
// version: the try is waited out and the change made again and kept, and
// its node given back.
func TestKubernetesTakeoverOfAnUnreportedTry(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setK8s(c, "10.0.0.10", k8sTo)
	w := c.m("10.0.1.10")
	w.kc.prev = maps.Clone(w.kc.active)
	w.kc.active["kubelet"] = "ghcr.io/siderolabs/kubelet:" + k8sTo
	w.kc.rollbackAt = c.clock.Add(DefaultWorkerWindow)
	w.kc.version++
	w.kc.run(w, c.clock)
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout = true, 10*time.Minute
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: AlreadyAt}, {Machine: "10.0.1.10", State: Pending}}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != "" || states(rep)["10.0.1.10"] != "done/" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if got := w.kc.stored["kubelet"]; imageVersion(got) != k8sTo || w.kc.prev != nil {
		t.Errorf("the worker keeps %q, pending %v", got, w.kc.prev != nil)
	}
	if c.cordoned["10.0.1.10"] {
		t.Error("the worker's node stays cordoned")
	}
}

// A report that says a control plane is done while its API server runs the
// old version does not let a kubelet past it: the API servers are read
// right before every kubelet's change.
func TestKubernetesKubeletWaitsForTheAPIServerItReads(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	r := kreq(k8sTo)
	r.Last = []MachineStep{{Machine: "10.0.0.10", ControlPlane: true, State: Done}, {Machine: "10.0.1.10", State: Pending}}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/apiServerBehind" {
		t.Errorf("worker %s (end %q)", got, rep.End)
	}
	if n := c.triedTimes("10.0.1.10", "kubelet"); n != 0 {
		t.Errorf("the kubelet was tried: %v", c.tries())
	}
}

// onRead is a Talos API that does something at the nth read of a node's
// active configuration.
type onRead struct {
	fc
	node string
	at   int
	n    *int
	do   func()
}

func (o onRead) Active(ctx context.Context, node string) ([]byte, error) {
	if node == o.node {
		*o.n++
		if *o.n == o.at {
			o.do()
		}
	}
	return o.fc.Active(ctx, node)
}

// cutAfterTry is a Talos API that ends the fence at the first read of the
// active configuration after a try: the read before the confirmation.
type cutAfterTry struct {
	fc
	armed *bool
	cut   func()
}

func (cc cutAfterTry) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	err := cc.fc.Apply(ctx, node, cfg, try, window)
	if try {
		*cc.armed = true
	}
	return err
}

func (cc cutAfterTry) Active(ctx context.Context, node string) ([]byte, error) {
	if *cc.armed {
		*cc.armed = false
		cc.cut()
	}
	return cc.fc.Active(ctx, node)
}

// Nothing is kept after the fence: a try whose gates passed is left to
// Talos when the fence ends before its confirmation.
func TestKubernetesNothingIsKeptAfterTheFence(t *testing.T) {
	c := newKubeCluster(1, 0, k8sFrom)
	fence, cut := context.WithCancel(context.Background())
	armed := false
	e := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return cutAfterTry{fc{c}, &armed, cut}, nil }
	})
	rep := e.Run(fence, kreq(k8sTo), Control{Fence: fence})
	if fence.Err() == nil {
		t.Fatal("the fence was never cut: the test is not looking")
	}
	if len(c.written("keep")) != 0 {
		t.Errorf("kept after the fence: %v (%v)", c.written("keep"), states(rep))
	}
}

// Nothing is tried once the fence ended, also when it ends between the
// read of the configuration and the try.
func TestKubernetesNothingIsTriedAfterTheFence(t *testing.T) {
	c := newKubeCluster(1, 0, k8sFrom)
	fence, cut := context.WithCancel(context.Background())
	n := 0
	// The plan reads the configuration once, settled once, and the read
	// again right before the try is the third.
	e := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return onRead{fc{c}, "10.0.0.10", 3, &n, cut}, nil }
	})
	rep := e.Run(fence, kreq(k8sTo), Control{Fence: fence})
	if fence.Err() == nil {
		t.Fatal("the fence was never cut: the test is not looking")
	}
	if len(c.tries()) != 0 {
		t.Errorf("tried after the fence: %v (%v)", c.tries(), states(rep))
	}
}

// A configuration changed between the read the change is built on and the
// try is not overwritten: the machine ends configChanged with nothing
// tried.
func TestKubernetesAChangeBetweenTheReadsIsNotOverwritten(t *testing.T) {
	c := newKubeCluster(1, 0, k8sFrom)
	n := 0
	e := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) {
			return onRead{fc{c}, "10.0.0.10", 3, &n, func() {
				c.mu.Lock()
				defer c.mu.Unlock()
				k := c.m("10.0.0.10").kc
				k.active["other"], k.stored["other"] = "owner", "owner"
			}}, nil
		}
	})
	rep := e.Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.0.10"]; got != "failed/configChanged" {
		t.Errorf("control plane %s", got)
	}
	if len(c.tries()) != 0 || c.m("10.0.0.10").kc.active["other"] != "owner" {
		t.Errorf("tried %v; the machine runs other=%q", c.tries(), c.m("10.0.0.10").kc.active["other"])
	}
}

// A kubelet's try Talos did not take (refused, or the configuration stayed
// locked) leaves the machine as it was: its node is given back.
func TestKubernetesAKubeletNotTriedGivesItsNodeBack(t *testing.T) {
	for _, tc := range []struct {
		name, want string
		set        func(k *kfake)
	}{
		{"refused", "failed/applyRefused", func(k *kfake) { k.applyRefused = true }},
		{"locked", "failed/configLocked", func(k *kfake) { k.locked = 100 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			tc.set(c.m("10.0.1.10").kc)
			r := kreq(k8sTo)
			r.Drain, r.DrainTimeout = true, 10*time.Minute
			rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), r, Control{})
			if got := states(rep)["10.0.1.10"]; got != tc.want {
				t.Fatalf("worker %s (end %q)", got, rep.End)
			}
			if c.cordoned["10.0.1.10"] {
				t.Error("the worker's node stays cordoned")
			}
		})
	}
}

// A kubelet that Talos took back after its gates did not pass keeps its
// node cordoned (it is not known to be healthy), and the agent's log says
// so with the command that gives it back.
func TestKubernetesARolledBackKubeletKeepsItsCordonAndSaysIt(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	w.kc.staleNode, w.kc.nodeVersion = true, k8sFrom
	var log bytes.Buffer
	r := kreq(k8sTo)
	r.Drain, r.DrainTimeout = true, 10*time.Minute
	rep := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Log = slog.New(slog.NewTextHandler(&log, nil))
	}).Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/tryRolledBack" {
		t.Fatalf("worker %s (end %q)", got, rep.End)
	}
	if !c.cordoned["10.0.1.10"] {
		t.Error("the node of a kubelet taken back was given back")
	}
	if !strings.Contains(log.String(), "kubectl uncordon") || !strings.Contains(log.String(), "stays cordoned") {
		t.Errorf("the log does not say the cordon stays:\n%s", log.String())
	}
}

const kubePlant = "PLANTED-0wner-value-7f3a"

// leakyConfigs is a Talos API whose every failure quotes the planted
// value, as a Talos refusal may quote a configuration.
type leakyConfigs struct{ Configs }

func (l leakyConfigs) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	if err := l.Configs.Apply(ctx, node, cfg, try, window); err != nil {
		return fmt.Errorf("%w: talos said %s in %s", err, kubePlant, cfg)
	}
	return nil
}

// Nothing of a machine's configuration and no image leaves the Kubernetes
// engine: not its log lines, not its reports. The machines hold a planted
// value and images of a planted repository; Talos's refusals quote them;
// the engine's paths are walked.
func TestNothingOfAConfigurationOrOfAnImageLeavesTheKubeEngine(t *testing.T) {
	type scenario struct {
		name string
		set  func(c *cluster)
	}
	// In the scenario "a repository not checked" the planted repositories
	// stay ones whose signatures the agent does not check, so that the
	// request is refused there; the others take them as checked, to walk
	// the later paths.
	const unchecked = "a repository not checked"
	worker := func(c *cluster) *kfake { return c.m("10.0.1.10").kc }
	scenarios := []scenario{
		{"kept", func(*cluster) {}},
		{"gates fail", func(c *cluster) { k := worker(c); k.staleNode, k.nodeVersion = true, k8sFrom }},
		{"refused", func(c *cluster) { worker(c).applyRefused = true }},
		{"locked", func(c *cluster) { worker(c).locked = 100 }},
		{"try answer lost", func(c *cluster) { worker(c).tryLost = true }},
		{"confirmation lost", func(c *cluster) { worker(c).confirmLost = true }},
		{"static pod stuck", func(c *cluster) { c.m("10.0.0.10").kc.stuck = map[string]bool{"scheduler": true} }},
		{"not built", func(c *cluster) {
			k := c.m("10.0.0.10").kc
			k.active["noBuild"], k.stored["noBuild"] = "controllerManager", "controllerManager"
		}},
		{"pending", func(c *cluster) {
			k := worker(c)
			k.prev, k.rollbackAt = maps.Clone(k.active), c.clock.Add(time.Hour)
			k.active["other"] = "owner-" + kubePlant
		}},
		{"too new", func(c *cluster) { setK8s(c, "10.0.1.10", "v1.37.9") }},
		{unchecked, func(*cluster) {}},
		{"a signature refused", func(c *cluster) {
			c.imageWords = map[string]Reason{}
			for _, m := range c.machines {
				for _, image := range m.kc.active {
					if repo, _, suffix, ok := splitImage(image); ok {
						c.imageWords[repo+":"+k8sTo+suffix] = ReasonImageSigner
					}
				}
			}
		}},
	}
	for _, sc := range scenarios {
		t.Run(sc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			for _, m := range c.machines {
				k := m.kc
				for f, image := range k.active {
					if repo, v, suffix, ok := splitImage(image); ok {
						k.active[f] = strings.Replace(repo, "/", "/planted-7f3a-", 1) + ":" + v + suffix
					}
				}
				k.active["other"] = kubePlant
				k.stored = maps.Clone(k.active)
				k.run(m, c.clock)
			}
			if sc.name != unchecked {
				was := maps.Clone(signedRepository)
				t.Cleanup(func() { signedRepository = was })
				for f, repo := range signedRepository {
					signedRepository[f] = strings.Replace(repo, "/", "/planted-7f3a-", 1)
				}
			}
			sc.set(c)
			var log bytes.Buffer
			var mu sync.Mutex
			var all []Report
			r := kreq(k8sTo)
			r.Drain, r.DrainTimeout = true, 10*time.Minute
			rep := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.Log = slog.New(slog.NewJSONHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
				cfg.OpenConfigs = func(context.Context) (Configs, error) { return leakyConfigs{fc{c}}, nil }
			}).Run(context.Background(), r, Control{Report: func(r Report) {
				mu.Lock()
				defer mu.Unlock()
				all = append(all, r)
			}})
			mu.Lock()
			reports, err := json.Marshal(append(all, rep))
			mu.Unlock()
			if err != nil {
				t.Fatal(err)
			}
			if log.Len() == 0 || len(all) == 0 {
				t.Fatal("no log or no report: the test is not looking")
			}
			if want, ok := map[string]Reason{unchecked: ReasonImageRepository, "a signature refused": ReasonImageSigner}[sc.name]; ok && rep.Refused != want {
				t.Errorf("refused %q, want %q", rep.Refused, want)
			}
			for _, where := range []struct{ name, text string }{{"log", log.String()}, {"reports", string(reports)}} {
				for _, bad := range []string{kubePlant, "planted-7f3a", "registry.k8s.io", "ghcr.io", "owner-"} {
					if strings.Contains(where.text, bad) {
						t.Errorf("%q reached the %s (%v):\n%s", bad, where.name, states(rep), where.text)
					}
				}
			}
		})
	}
}

// A machine that keeps no configuration since its boot runs a kubelet try
// the session taken over sent before its report said so: what it runs is
// all there is to read, and it names the target. It is not already at the
// version while the try is pending: the same process adopts its try, reads
// its gates and keeps it.
func TestKubernetesAPendingTryIsNotAlreadyAt(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	w.kc.stored, w.kc.version = nil, 1
	e, last := fencedAt(t, c, "10.0.1.10", "10.0.1.10", "kubelet")
	r := kreq(k8sTo)
	for _, m := range last.Machines {
		if m.Machine == "10.0.1.10" {
			m.State, m.Reason = Pending, ""
		}
		r.Last = append(r.Last, m)
	}
	rep := e.Run(context.Background(), r, Control{})
	if rep.End != "" || states(rep)["10.0.1.10"] != "done/" {
		t.Fatalf("end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if got := w.kc.stored["kubelet"]; imageVersion(got) != k8sTo || w.kc.prev != nil {
		t.Errorf("the worker keeps %q, pending %v", got, w.kc.prev != nil)
	}
}

// A try that sets a kube-proxy field that was not set, left pending by a
// lost Lease and taken over by another process: the plan reads the field
// at the target from the pending try; Talos takes the try back, the field
// is unset again, and the change is made again, not refused as a change
// made beside the request.
func TestKubernetesTakeoverOfATryThatSetsAnUnsetKubeProxy(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setField(c, "10.0.0.10", "kubeProxy", "")
	_, last := fencedAt(t, c, "10.0.1.10", "10.0.0.10", "kubeProxy")
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != "" {
		t.Fatalf("takeover: end %q (%q), %v", rep.End, rep.Refused, states(rep))
	}
	if n := c.triedTimes("10.0.0.10", "kubeProxy"); n != 2 {
		t.Errorf("kubeProxy tried %d times, want 2: %v", n, c.tries())
	}
	cp := c.m("10.0.0.10")
	if got := cp.kc.stored["kubeProxy"]; got != DefaultProxyRepository+":"+k8sTo {
		t.Errorf("kube-proxy kept %q", got)
	}
	if cp.kc.prev != nil {
		t.Error("a try is still pending")
	}
}

// A session whose fence ends while its report says a control plane is
// preparing its kubelet (its gates, before any try) is taken over from that
// report: the next session, of this process or another, tries that kubelet
// once, moves no static pod again, never reports that control plane at a
// static-pod step, and ends done. In the step mode that control plane is
// between two steps, not in one: the takeover pauses before its kubelet.
func TestKubernetesTakeoverAtPreparingKubelet(t *testing.T) {
	for _, tc := range []struct{ same, steps bool }{{true, false}, {false, false}, {true, true}, {false, true}} {
		same := tc.same
		name := "other process"
		if same {
			name = "same process"
		}
		if tc.steps {
			name += " step mode"
		}
		t.Run(name, func(t *testing.T) {
			c := newKubeCluster(2, 1, k8sFrom)
			fence, cut := context.WithCancel(context.Background())
			e := kubeEngine(t, c, "10.0.1.10")
			var mu sync.Mutex
			var last Report
			var at string
			e.Run(fence, kreq(k8sTo), Control{Fence: fence, Report: func(rp Report) {
				mu.Lock()
				defer mu.Unlock()
				if fence.Err() != nil {
					return
				}
				last = rp
				for _, s := range rp.Machines {
					if s.State == PreparingKubelet {
						at = s.Machine
						cut()
						return
					}
				}
			}})
			mu.Lock()
			defer mu.Unlock()
			if at == "" {
				t.Fatalf("no report said preparingKubelet: %v", c.tries())
			}
			if n := c.triedTimes(at, "kubelet"); n != 0 {
				t.Fatalf("the kubelet of %s was tried before the fence: %v", at, c.tries())
			}
			if !same {
				e = kubeEngine(t, c, "10.0.1.10")
			}
			r := kreq(k8sTo)
			r.Last = last.Machines
			if tc.steps {
				r.Pauses = PausesEachStep
			}
			var seen []string
			kubeletAtPause := -1
			rep := e.Run(context.Background(), r, Control{Resume: func(context.Context) error {
				if kubeletAtPause < 0 {
					kubeletAtPause = c.triedTimes(at, "kubelet")
				}
				return nil
			}, Report: func(rp Report) {
				for _, s := range rp.Machines {
					if s.Machine == at {
						seen = append(seen, string(s.State))
					}
				}
			}})
			if rep.End != "" {
				t.Fatalf("takeover: end %q (%q), %v", rep.End, rep.Refused, states(rep))
			}
			for m, s := range states(rep) {
				if s != "done/" {
					t.Errorf("%s ended %s", m, s)
				}
			}
			for _, cp := range []string{"10.0.0.10", "10.0.0.11"} {
				for _, f := range []string{"apiServer", "controllerManager", "scheduler", "kubeProxy", "kubelet"} {
					if n := c.triedTimes(cp, f); n != 1 {
						t.Errorf("%s %s tried %d times: %v", cp, f, n, c.tries())
					}
				}
			}
			if tc.steps && kubeletAtPause != 0 {
				t.Errorf("the kubelet of %s was tried %d times before the first pause (-1: none)", at, kubeletAtPause)
			}
			for _, s := range seen {
				switch State(s) {
				case PreparingKubelet, UpgradingKubelet, Done:
				default:
					t.Errorf("the takeover reported %s at %s: %v", at, s, seen)
				}
			}
		})
	}
}
