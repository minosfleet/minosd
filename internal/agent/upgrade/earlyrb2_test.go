package upgrade

import (
	"context"
	"errors"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// hooked is the fake Configs with hooks: after the try of field on node is
// applied, and around an apply without try on node after it. keepAnswers,
// when set, answers the apply without try in its place.
type hooked struct {
	fc
	node, field string
	afterTry    func(k *kfake, at time.Time)
	afterKeep   func(k *kfake)
	keepAnswers func() error
	// onActive is called at each read of the active configuration.
	onActive func()
	// After the first apply without try on node: activeFor is how long a
	// read of the active configuration fails, storedFails says that a read
	// of the stored one fails.
	activeFor   time.Duration
	storedFails bool
	tried       bool
	kept        bool
	keptAt      time.Time
}

var errRead = errors.New("a read that fails")

func (h *hooked) Active(ctx context.Context, node string) ([]byte, error) {
	if h.onActive != nil {
		h.onActive()
	}
	h.c.mu.Lock()
	fails := node == h.node && h.kept && h.c.clock.Before(h.keptAt.Add(h.activeFor))
	h.c.mu.Unlock()
	if fails {
		return nil, errRead
	}
	return h.fc.Active(ctx, node)
}

func (h *hooked) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	h.c.mu.Lock()
	fails := node == h.node && h.kept && h.storedFails
	h.c.mu.Unlock()
	if fails {
		return nil, false, errRead
	}
	return h.fc.Stored(ctx, node)
}

func (h *hooked) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	if !try && node == h.node && h.tried {
		h.c.mu.Lock()
		if !h.kept {
			h.kept, h.keptAt = true, h.c.clock
		}
		h.c.mu.Unlock()
	}
	if !try && node == h.node && h.tried && h.keepAnswers != nil {
		h.c.mu.Lock()
		h.c.write("keep %s", node)
		h.c.mu.Unlock()
		return h.keepAnswers()
	}
	h.c.mu.Lock()
	was := h.c.m(node).kc.active[h.field]
	h.c.mu.Unlock()
	err := h.fc.Apply(ctx, node, cfg, try, window)
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	k := h.c.m(node).kc
	switch {
	case try && node == h.node && decodeCfg(cfg)[h.field] != was && !h.tried:
		h.tried = true
		if h.afterTry != nil {
			h.afterTry(k, h.c.clock)
		}
	case !try && node == h.node && h.tried && h.afterKeep != nil:
		h.afterKeep(k)
	}
	return err
}

// hookedEngine is an engine whose Configs is h.
func hookedEngine(t *testing.T, c *cluster, h *hooked, edit ...func(*Config)) *Engine {
	t.Helper()
	h.c = c
	return kubeEngine(t, c, "10.0.1.10", append([]func(*Config){func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return h, nil }
	}}, edit...)...)
}

// apiServerCrashes makes the control plane's API server crash on the target.
func apiServerCrashes(c *cluster) *fm {
	m := c.m("10.0.0.10")
	m.podSig = map[string]observe.ContainerStatus{"apiServer": crashing(observe.WaitingCrashLoop, 3)}
	return m
}

// On a single control plane the agent loses its Lease about 20 seconds
// after the API server goes down, long before a crash can be read (about
// 76 seconds): the fenced run applies nothing, and the try is left to
// Talos's window, as before. With the Lease kept, the same crash is rolled
// back early: the stated limit is the fence's.
func TestASingleControlPlaneLosesItsLeaseBeforeTheSignal(t *testing.T) {
	for _, lease := range []bool{false, true} {
		c := newKubeCluster(1, 1, k8sFrom)
		m := apiServerCrashes(c)
		m.sigAt = 76 * time.Second
		var mu sync.Mutex
		var triedAt time.Time
		h := &hooked{node: "10.0.0.10", field: "apiServer", afterTry: func(_ *kfake, at time.Time) {
			mu.Lock()
			triedAt = at
			mu.Unlock()
		}}
		live := func() bool {
			mu.Lock()
			at := triedAt
			mu.Unlock()
			return lease || at.IsZero() || c.now().Before(at.Add(20*time.Second))
		}
		rep := hookedEngine(t, c, h).Run(context.Background(), kreq(k8sTo), Control{Live: live})
		got := states(rep)["10.0.0.10"]
		if lease {
			if got != "failed/rolledBackEarly" {
				t.Errorf("with the Lease kept: %s", got)
			}
			continue
		}
		if slices.Contains(c.written("keep"), "10.0.0.10") {
			t.Errorf("a fenced run applied a configuration: %v", c.writes)
		}
		if got != "failed/canceled" || m.kc.prev == nil {
			t.Errorf("the Lease lost: %s, try pending %v", got, m.kc.prev != nil)
		}
	}
}

// Each guard of the restoring apply.
func TestTheRestoringApplysGuards(t *testing.T) {
	t.Run("the owner changed the configuration during the try: nothing is applied", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		m := apiServerCrashes(c)
		h := &hooked{node: "10.0.0.10", field: "apiServer", afterTry: func(k *kfake, _ time.Time) { k.active["other"] = "owner" }}
		rep := hookedEngine(t, c, h).Run(context.Background(), kreq(k8sTo), Control{})
		if got := states(rep)["10.0.0.10"]; got != "failed/configChanged" {
			t.Errorf("%s", got)
		}
		if slices.Contains(c.written("keep"), "10.0.0.10") || m.kc.active["other"] != "owner" {
			t.Errorf("applied over the owner's change: %v, %v", c.writes, m.kc.active)
		}
	})
	t.Run("the fence ends between the signal and the apply: nothing is applied", func(t *testing.T) {
		// The fence ends at the first read of the configuration after a
		// signal was shown: the rollback's own read, after the watch's
		// last look at the fence.
		c := newKubeCluster(1, 1, k8sFrom)
		apiServerCrashes(c)
		var signalled, fenced atomic.Bool
		h := &hooked{node: "10.0.0.10", field: "apiServer", onActive: func() {
			if signalled.Load() {
				fenced.Store(true)
			}
		}}
		e := hookedEngine(t, c, h, func(cfg *Config) {
			cfg.Open = func(context.Context) (Talos, error) { return signalTalos{ft{c}, &signalled}, nil }
		})
		rep := e.Run(context.Background(), kreq(k8sTo), Control{Live: func() bool { return !fenced.Load() }})
		if got := states(rep)["10.0.0.10"]; got != "failed/canceled" {
			t.Errorf("%s", got)
		}
		if slices.Contains(c.written("keep"), "10.0.0.10") {
			t.Errorf("a fenced run applied a configuration: %v", c.writes)
		}
	})
	t.Run("Talos answers the apply and changes nothing: the window decides", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		m := apiServerCrashes(c)
		before := maps.Clone(m.kc.active)
		h := &hooked{node: "10.0.0.10", field: "apiServer", keepAnswers: func() error { return nil }}
		rep := hookedEngine(t, c, h).Run(context.Background(), kreq(k8sTo), Control{})
		if got := states(rep)["10.0.0.10"]; got != "failed/tryRolledBack" {
			t.Errorf("%s", got)
		}
		restored(t, m, before)
	})
	t.Run("Talos takes the apply and keeps another configuration: configChanged", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		apiServerCrashes(c)
		h := &hooked{node: "10.0.0.10", field: "apiServer", afterKeep: func(k *kfake) { k.stored["other"] = "staged" }}
		rep := hookedEngine(t, c, h).Run(context.Background(), kreq(k8sTo), Control{})
		if got := states(rep)["10.0.0.10"]; got != "failed/configChanged" {
			t.Errorf("%s", got)
		}
	})
	t.Run("Talos takes the apply, its first read-back fails, and it keeps another configuration: configChanged", func(t *testing.T) {
		// The machine is read running the configuration from before only
		// after the first read-back failed: what it keeps still decides.
		c := newKubeCluster(1, 1, k8sFrom)
		apiServerCrashes(c)
		h := &hooked{node: "10.0.0.10", field: "apiServer", activeFor: DefaultReadRetry,
			afterKeep: func(k *kfake) { k.stored["other"] = "staged" }}
		rep := hookedEngine(t, c, h).Run(context.Background(), kreq(k8sTo), Control{})
		if got := states(rep)["10.0.0.10"]; got != "failed/configChanged" {
			t.Errorf("%s", got)
		}
	})
	t.Run("Talos takes the apply and what it keeps cannot be read: configUnread", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		m := apiServerCrashes(c)
		before := maps.Clone(m.kc.active)
		h := &hooked{node: "10.0.0.10", field: "apiServer", storedFails: true}
		rep := hookedEngine(t, c, h).Run(context.Background(), kreq(k8sTo), Control{})
		if got := states(rep)["10.0.0.10"]; got != "failed/configUnread" {
			t.Errorf("%s", got)
		}
		restored(t, m, before)
	})
	t.Run("the machine applies another configuration: the apply is asked again", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		m := apiServerCrashes(c)
		before := maps.Clone(m.kc.active)
		h := &hooked{node: "10.0.0.10", field: "apiServer", afterTry: func(k *kfake, _ time.Time) { k.locked = 1 }}
		rep := hookedEngine(t, c, h).Run(context.Background(), kreq(k8sTo), Control{})
		if got := states(rep)["10.0.0.10"]; got != "failed/rolledBackEarly" {
			t.Errorf("%s", got)
		}
		if got := c.written("keep"); !slices.Equal(got, []string{"10.0.0.10", "10.0.0.10"}) {
			t.Errorf("applies without a try %v", got)
		}
		restored(t, m, before)
		s := step(rep, "10.0.0.10")
		if s.Ended.Sub(s.Started) >= DefaultControlPlaneWindow {
			t.Error("not early")
		}
	})
}

// signalTalos marks when a static pod's status it gives says a container
// waits with a reason.
type signalTalos struct {
	ft
	signalled *atomic.Bool
}

func (s signalTalos) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	pods, err := s.ft.StaticPodStatuses(ctx, node)
	for _, p := range pods {
		for _, c := range p.Containers {
			if c.Waiting != "" {
				s.signalled.Store(true)
			}
		}
	}
	return pods, err
}

// A takeover that makes the change again, after Talos took the earlier try
// back, reads at first the crash of the earlier try (the status keeps it
// for about 30 seconds): a status that does not move since this try's
// first read is not this try's signal, and the try waits for its window.
func TestAnEarlierTrysCrashIsNotThisTrys(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := apiServerCrashes(c)
	m.staleSig = true
	before := maps.Clone(m.kc.active)
	_, last := fencedAt(t, c, "10.0.1.10", "10.0.0.10", "apiServer")
	// Talos takes the first try back at its window's end; the next session
	// then makes the change again.
	c.mu.Lock()
	c.clock = c.clock.Add(DefaultControlPlaneWindow + time.Minute)
	m.kc.tick(m, c.clock)
	c.mu.Unlock()
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
	if n := c.triedTimes("10.0.0.10", "apiServer"); n != 2 {
		t.Fatalf("tried %d times: %v; end %q, %v", n, c.tries(), rep.End, states(rep))
	}
	if got := states(rep)["10.0.0.10"]; got != "failed/tryRolledBack" {
		t.Errorf("the second try: %s", got)
	}
	if slices.Contains(c.written("keep"), "10.0.0.10") {
		t.Errorf("a configuration was applied without a try: %v", c.writes)
	}
	restored(t, m, before)
}

// A kubelet service that shows Failed for one read at a time (an error
// stopping it, on Talos 1.13) is no signal: it must be Failed twice in a
// row.
func TestAKubeletFailedOnceIsNoSignal(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	w.kubeletFailedOn = "ghcr.io/siderolabs/kubelet:" + k8sTo
	w.kubeletSeq = []string{"Preparing", "Failed"}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/tryRolledBack" {
		t.Errorf("%s", got)
	}
	if slices.Contains(c.written("keep"), "10.0.1.10") {
		t.Errorf("a configuration was applied without a try: %v", c.writes)
	}
}

// A crash already shown at the watch's first read counts once the
// container restarts again: its restart count grew.
func TestACrashThatRestartsAgainIsThisTrys(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := apiServerCrashes(c)
	m.staleSig, m.sigGrows = true, true
	before := maps.Clone(m.kc.active)
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.0.10"]; got != "failed/rolledBackEarly" {
		t.Errorf("%s", got)
	}
	restored(t, m, before)
}

// A crash already shown at the watch's first read, then a read without it
// (the container started again), then the same crash with the same restart
// count: the later crash is this try's.
func TestACrashAfterAClearReadIsThisTrys(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := apiServerCrashes(c)
	// Each poll reads the status twice, the watch first: the watch's
	// reads are the first, third and fifth.
	m.staleSig, m.sigGap = true, 3
	before := maps.Clone(m.kc.active)
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.0.10"]; got != "failed/rolledBackEarly" {
		t.Errorf("%s", got)
	}
	restored(t, m, before)
}
