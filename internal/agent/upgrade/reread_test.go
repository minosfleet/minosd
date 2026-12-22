package upgrade

import (
	"context"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// unread is the cluster with reads that fail while left is above 0: the
// read named by what, of the machine node. Each failed read counts it down
// and calls onFail.
type unread struct {
	ft
	node, what string
	left       *atomic.Int32
	onFail     func()
}

func (u unread) fails(node, what string) bool {
	if node != u.node || what != u.what || u.left.Load() <= 0 {
		return false
	}
	u.left.Add(-1)
	if u.onFail != nil {
		u.onFail()
	}
	return true
}

func (u unread) KubeletImage(ctx context.Context, node string) (string, error) {
	if u.fails(node, "kubelet") {
		return "", errFake
	}
	if u.fails(node, "no kubelet image") {
		return "", nil
	}
	if u.fails(node, "older kubelet") {
		return "registry.example/kubelet:" + k8sFrom, nil
	}
	return u.ft.KubeletImage(ctx, node)
}

func (u unread) Version(ctx context.Context, node string) (observe.Version, error) {
	if u.fails(node, "version") {
		return observe.Version{}, errFake
	}
	return u.ft.Version(ctx, node)
}

// StaticPodStatuses fails; or, for "hangs", answers nothing until its
// context ends; or, for "answers", calls onFail and answers as it is; or,
// for "made again", shows the pods as the kubelet writes
// them when it has just made them: no container has a status.
func (u unread) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	if u.fails(node, "pods") {
		return nil, errFake
	}
	if u.fails(node, "hangs") {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	u.fails(node, "answers")
	pods, err := u.ft.StaticPodStatuses(ctx, node)
	if u.fails(node, "made again") {
		for i := range pods {
			pods[i].Images, pods[i].Containers, pods[i].Ready = nil, nil, false
		}
	}
	return pods, err
}

// unreadManifests answers with word while left is above 0: what is asked,
// "check" or "sync".
type unreadManifests struct {
	fms
	what   string
	word   Reason
	left   *atomic.Int32
	onFail func()
}

func (u unreadManifests) fails(what string) bool {
	if what != u.what || u.left.Load() <= 0 {
		return false
	}
	u.left.Add(-1)
	if u.onFail != nil {
		u.onFail()
	}
	return true
}

func (u unreadManifests) Check(ctx context.Context, from, to string, cps, workers []string) Reason {
	if u.fails("check") {
		return u.word
	}
	return u.fms.Check(ctx, from, to, cps, workers)
}

func (u unreadManifests) Sync(ctx context.Context, node, target string, cps []string, nodes int, proxies []string) Reason {
	if u.fails("sync") {
		return u.word
	}
	return u.fms.Sync(ctx, node, target, cps, nodes, proxies)
}

// failing makes the read what of node fail while left is above 0, or, for
// "check" and "sync", the manifests answer word.
func failing(e *Engine, c *cluster, node, what string, word Reason, left *atomic.Int32, onFail func()) {
	if what == "check" || what == "sync" {
		e.cfg.Manifests = unreadManifests{fms{c}, what, word, left, onFail}
		return
	}
	e.cfg.Open = func(context.Context) (Talos, error) { return unread{ft{c}, node, what, left, onFail}, nil }
}

// always is more failed reads than any wait makes.
const always = 1 << 20

// planReads are the reads of a Kubernetes request's plan and the word a
// plan ends with when one keeps failing.
var planReads = []struct {
	what string
	word Reason
}{
	{"pods", ReasonK8sUnknown}, {"made again", ReasonK8sUnknown}, {"kubelet", ReasonK8sUnknown}, {"no kubelet image", ReasonK8sUnknown},
	{"version", ReasonUnreachable},
	{"check", ReasonManifestsUnread}, {"check", ReasonPreCheckUnread},
}

// A session that takes a Kubernetes upgrade over while a control plane's
// healthy try is pending reads its plan again when one read fails: it goes
// on, keeps the try and ends the request done. One that gave up would leave
// the try to Talos, which takes it back, and the upgrade half done. A read
// that keeps failing ends the request with its word, after ReadRetry; a
// call-off ends the wait at once.
func TestATakeoversPlanReadsAgain(t *testing.T) {
	for _, tc := range planReads {
		takeover := func(t *testing.T, fails int32, onFail func()) (c *cluster, e *Engine, r Request, left *atomic.Int32) {
			c = newKubeCluster(3, 1, k8sFrom)
			e, last := fencedAt(t, c, "10.0.1.10", "10.0.0.11", "apiServer")
			r = kreq(k8sTo)
			r.Last = last.Machines
			left = &atomic.Int32{}
			left.Store(fails)
			failing(e, c, "10.0.0.11", tc.what, tc.word, left, onFail)
			return c, e, r, left
		}
		name := tc.what + " " + string(tc.word)
		t.Run(name+", once", func(t *testing.T) {
			c, e, r, left := takeover(t, 1, nil)
			rep := e.Run(context.Background(), r, Control{})
			if left.Load() != 0 {
				t.Fatal("the read was not made")
			}
			if rep.End != "" {
				t.Fatalf("the takeover ended %q (refused %q): %v", rep.End, rep.Refused, states(rep))
			}
			if n := c.triedTimes("10.0.0.11", "apiServer"); n != 1 {
				t.Errorf("the pending change was made %d times, want the one kept", n)
			}
		})
		t.Run(name+", always", func(t *testing.T) {
			c, e, r, _ := takeover(t, always, nil)
			start := c.now()
			rep := e.Run(context.Background(), r, Control{})
			if rep.End != EndMachineFailed || rep.Refused != tc.word {
				t.Errorf("ended %q (refused %q), want %q and %q", rep.End, rep.Refused, EndMachineFailed, tc.word)
			}
			if d := c.now().Sub(start); d < DefaultReadRetry-DefaultPoll || d > DefaultReadRetry {
				t.Errorf("gave up after %s", d)
			}
		})
		t.Run(name+", called off", func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			c, e, r, left := takeover(t, always, stop)
			start := c.now()
			rep := e.Run(ctx, r, Control{})
			if rep.End != EndCanceled {
				t.Errorf("ended %q (refused %q), want %q", rep.End, rep.Refused, EndCanceled)
			}
			if n, d := always-left.Load(), c.now().Sub(start); n != 1 || d != 0 {
				t.Errorf("read %d times over %s after the call-off", n-1, d)
			}
		})
	}
}

// A worker the request does not name went off after the session taken over
// had checked it: the takeover goes on without it at once, keeps the pending
// try, and the pre-checks ask the others only. A new request is refused for
// it, and so is a takeover for a machine the request names.
func TestATakeoverGoesOnWithoutAWorkerNotNamed(t *testing.T) {
	named := func() Request {
		r := kreq(k8sTo)
		r.Machines = []string{"10.0.0.10", "10.0.0.11", "10.0.0.12", "10.0.1.10"}
		return r
	}
	left := func() *atomic.Int32 { n := &atomic.Int32{}; n.Store(always); return n }
	t.Run("at a takeover", func(t *testing.T) {
		c := newKubeCluster(3, 2, k8sFrom)
		e, taken := fencedRun(t, c, "10.0.1.10", "10.0.0.11", "apiServer", named())
		r := named()
		r.Last = taken[len(taken)-1].Machines
		failing(e, c, "10.0.1.11", "kubelet", "", left(), nil)
		start, n := c.now(), len(c.checks)
		var planned time.Time
		rep := e.Run(context.Background(), r, Control{Proceed: func(context.Context) error {
			if planned.IsZero() {
				planned = c.now()
			}
			return nil
		}})
		if rep.End != "" {
			t.Fatalf("the takeover ended %q (refused %q): %v", rep.End, rep.Refused, states(rep))
		}
		if d := planned.Sub(start); planned.IsZero() || d >= DefaultReadRetry-DefaultPoll {
			t.Errorf("the first machine's turn came after %s", d)
		}
		if n := c.triedTimes("10.0.0.11", "apiServer"); n != 1 {
			t.Errorf("the pending change was made %d times, want the one kept", n)
		}
		if got := c.checks[n:]; len(got) != 1 || !strings.HasSuffix(got[0], " 3+1") {
			t.Errorf("the pre-checks asked %v, want 3 control planes and 1 worker", got)
		}
	})
	t.Run("a new request", func(t *testing.T) {
		c := newKubeCluster(3, 2, k8sFrom)
		e := kubeEngine(t, c, "10.0.1.10")
		failing(e, c, "10.0.1.11", "kubelet", "", left(), nil)
		rep := e.Run(context.Background(), named(), Control{})
		if rep.End != EndRefused || rep.Refused != ReasonK8sUnknown || len(c.tries()) != 0 {
			t.Errorf("ended %q (refused %q), tries %v", rep.End, rep.Refused, c.tries())
		}
	})
	// taken is a takeover of a run that left a try pending on 10.0.0.11,
	// with the request's machines chosen.
	taken := func(t *testing.T, chosen []string) (*cluster, *Engine, Request) {
		c := newKubeCluster(3, 2, k8sFrom)
		r := kreq(k8sTo)
		r.Machines = chosen
		e, reports := fencedRun(t, c, "10.0.1.10", "10.0.0.11", "apiServer", r)
		r.Last = reports[len(reports)-1].Machines
		return c, e, r
	}
	t.Run("silent after its first answer", func(t *testing.T) {
		c, e, r := taken(t, named().Machines)
		failing(e, c, "10.0.1.11", "version", "", left(), nil)
		if rep := e.Run(context.Background(), r, Control{}); rep.End != "" {
			t.Errorf("ended %q (refused %q)", rep.End, rep.Refused)
		}
	})
	t.Run("called off at its read", func(t *testing.T) {
		c, e, r := taken(t, named().Machines)
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		failing(e, c, "10.0.1.11", "kubelet", "", left(), stop)
		if rep := e.Run(ctx, r, Control{}); rep.End != EndCanceled {
			t.Errorf("ended %q (refused %q)", rep.End, rep.Refused)
		}
	})
	for name, node := range map[string]string{"a named worker": "10.0.1.10", "a control plane not named": "10.0.0.12"} {
		t.Run(name+" at a takeover", func(t *testing.T) {
			chosen := []string{"10.0.0.10", "10.0.0.11", "10.0.1.10"}
			c, e, _ := taken(t, named().Machines)
			r := kreq(k8sTo)
			r.Machines, r.Last = chosen, []MachineStep{
				{Machine: "10.0.0.10", ControlPlane: true, State: Done}, {Machine: "10.0.0.11", ControlPlane: true, State: UpgradingAPIServer},
				{Machine: "10.0.0.12", ControlPlane: true, State: NotChosen}, {Machine: "10.0.1.10", State: Pending}, {Machine: "10.0.1.11", State: NotChosen}}
			failing(e, c, node, "kubelet", "", left(), nil)
			if rep := e.Run(context.Background(), r, Control{}); rep.Refused != ReasonK8sUnknown {
				t.Errorf("ended %q (refused %q)", rep.End, rep.Refused)
			}
		})
	}
	t.Run("an answer without a version", func(t *testing.T) {
		c, e, r := taken(t, named().Machines)
		c.m("10.0.1.11").kubelet = "registry.example/kubelet:latest"
		if rep := e.Run(context.Background(), r, Control{}); rep.Refused != ReasonK8sUnknown {
			t.Errorf("ended %q (refused %q)", rep.End, rep.Refused)
		}
	})
	// The session taken over was gone before its plan: nobody checked the
	// worker, whose kubelet is two minors below the target.
	t.Run("nothing had begun", func(t *testing.T) {
		c := newKubeCluster(3, 2, "v1.36.4")
		w := c.m("10.0.1.11")
		w.kubelet = "registry.example/kubelet:v1.35.9"
		e := kubeEngine(t, c, "10.0.1.10")
		r := named()
		r.ToVersion = "v1.37.3"
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		e.Run(ctx, r, Control{Report: func(rp Report) {
			if len(r.Last) == 0 {
				r.Last = rp.Machines
				stop()
			}
		}})
		failing(e, c, "10.0.1.11", "kubelet", "", left(), nil)
		if rep := e.Run(context.Background(), r, Control{}); rep.End != EndRefused || rep.Refused != ReasonK8sUnknown || len(c.tries()) != 0 {
			t.Errorf("ended %q (refused %q), tries %v", rep.End, rep.Refused, c.tries())
		}
	})
}

// One failed open of the machines' API, one failed read of the members, or
// one ask of a machine whose it is that got no answer does not end a run
// before it began. What keeps failing ends it with its word after ReadRetry,
// and a call-off meanwhile ends it canceled.
func TestTheRunsFirstReadsAreMadeAgain(t *testing.T) {
	for what, want := range map[string]Reason{
		"open": ReasonUnreachable, "second open": ReasonUnreachable, "members": ReasonMembers,
		"node IP": ReasonUnreachable, "node IP, discovery off": ReasonMembers,
	} {
		// run fails the read fails times and calls failed at each.
		run := func(t *testing.T, ctx context.Context, fails int32, failed func()) (*cluster, Report, time.Duration) {
			c := newKubeCluster(1, 1, k8sFrom)
			left := &atomic.Int32{}
			left.Store(fails)
			opens := 0
			for _, m := range c.machines {
				m.fromNode = what == "node IP, discovery off"
			}
			e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.Open = func(context.Context) (Talos, error) {
					opens++
					if (what == "open" || what == "second open" && opens > 1) && left.Add(-1) >= 0 {
						failed()
						return nil, errFake
					}
					return lostFirst{ft{c}, what, left, failed}, nil
				}
			})
			start := c.now()
			rep := e.Run(ctx, kreq(k8sTo), Control{})
			return c, rep, c.now().Sub(start)
		}
		t.Run(what+", once", func(t *testing.T) {
			if _, rep, _ := run(t, context.Background(), 1, func() {}); rep.End != "" {
				t.Errorf("ended %q (refused %q)", rep.End, rep.Refused)
			}
		})
		t.Run(what+", always", func(t *testing.T) {
			if c, rep, d := run(t, context.Background(), always, func() {}); rep.Refused != want || d > DefaultReadRetry || len(c.tries()) != 0 {
				t.Errorf("refused %q after %s, want %q; tries %v", rep.Refused, d, want, c.tries())
			}
		})
		t.Run(what+", called off", func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			if _, rep, d := run(t, ctx, always, stop); rep.End != EndCanceled || d != 0 {
				t.Errorf("ended %q (refused %q) after %s", rep.End, rep.Refused, d)
			}
		})
	}
}

// lostFirst is the cluster whose list of members, or whose worker's node
// IP, fails while left is above 0.
type lostFirst struct {
	ft
	what   string
	left   *atomic.Int32
	failed func()
}

func (l lostFirst) Members(ctx context.Context) ([]observe.Member, error) {
	if l.what == "members" && l.left.Add(-1) >= 0 {
		l.failed()
		return nil, errFake
	}
	return l.ft.Members(ctx)
}

func (l lostFirst) NodeIP(ctx context.Context, node string) ([]netip.Addr, error) {
	if strings.HasPrefix(l.what, "node IP") && node == "10.0.1.10" && l.left.Add(-1) >= 0 {
		l.failed()
		return nil, errFake
	}
	return l.ft.NodeIP(ctx, node)
}

// An image whose tag is no version is the machine's answer, not a failed
// read: the request is refused at once.
func TestAnImageWithoutAVersionIsNotReadAgain(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").kubelet = "registry.example/kubelet:latest"
	start := c.now()
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndRefused || rep.Refused != ReasonK8sUnknown {
		t.Errorf("ended %q (refused %q)", rep.End, rep.Refused)
	}
	if d := c.now().Sub(start); d != 0 {
		t.Errorf("refused after %s", d)
	}
}

// Once every machine is done, a read that fails before the manifests sync
// is made again, in a cluster whose one control plane is all there is to
// sync from. One that keeps failing ends the sync manifestsUnread; only a
// control plane that was read, on another version, ends it
// noControlPlaneOnTarget. A call-off during the wait skips the sync, and
// nothing is applied. A fence that ends during the wait, or between the read
// and the apply, ends the sync halted, and nothing is applied either.
func TestTheSyncReadsItsControlPlaneAgain(t *testing.T) {
	runWith := func(t *testing.T, what string, fails int32, stop func(), ctx context.Context, ctl Control) (*cluster, Report) {
		c := newKubeCluster(1, 1, k8sFrom)
		e := kubeEngine(t, c, "10.0.1.10")
		left := &atomic.Int32{}
		failing(e, c, "10.0.0.10", what, ReasonManifestsUnread, left, stop)
		began := false
		ctl.Report = func(rp Report) {
			if rp.Manifests != nil && rp.Manifests.State == SyncingManifests && !began {
				began = true
				left.Store(fails)
			}
		}
		rep := e.Run(ctx, kreq(k8sTo), ctl)
		if !began {
			t.Fatalf("the sync did not begin: %q %v", rep.End, states(rep))
		}
		return c, rep
	}
	run := func(t *testing.T, what string, fails int32, stop func(), ctx context.Context) (*cluster, Report) {
		return runWith(t, what, fails, stop, ctx, Control{})
	}
	for _, what := range []string{"pods", "made again", "kubelet", "no kubelet image", "sync"} {
		t.Run(what+", once", func(t *testing.T) {
			c, rep := run(t, what, 1, nil, context.Background())
			if rep.End != "" || rep.Manifests.State != Done || len(c.syncs) != 1 {
				t.Errorf("ended %q, the manifests %s/%s, synced %v", rep.End, rep.Manifests.State, rep.Manifests.Reason, c.syncs)
			}
		})
		t.Run(what+", always", func(t *testing.T) {
			c, rep := run(t, what, always, nil, context.Background())
			if rep.End != EndManifests || rep.Manifests.State != Failed || rep.Manifests.Reason != ReasonManifestsUnread {
				t.Errorf("ended %q, the manifests %s/%s", rep.End, rep.Manifests.State, rep.Manifests.Reason)
			}
			if d := rep.Manifests.Ended.Sub(rep.Manifests.Started); d < DefaultReadRetry-DefaultPoll || d > DefaultReadRetry {
				t.Errorf("gave up after %s", d)
			}
			if len(c.syncs) != 0 {
				t.Errorf("synced %v", c.syncs)
			}
		})
		t.Run(what+", called off", func(t *testing.T) {
			ctx, stop := context.WithCancel(context.Background())
			defer stop()
			c, rep := run(t, what, always, stop, ctx)
			if rep.End != EndCanceled || rep.Manifests.State != Skipped || rep.Manifests.Reason != ReasonCanceled {
				t.Errorf("ended %q, the manifests %s/%s", rep.End, rep.Manifests.State, rep.Manifests.Reason)
			}
			if d := rep.Manifests.Ended.Sub(rep.Manifests.Started); d != 0 || len(c.syncs) != 0 {
				t.Errorf("ended %s after the call-off, synced %v", d, c.syncs)
			}
		})
	}
	t.Run("called off while a read hangs", func(t *testing.T) {
		ctx, stop := context.WithCancel(context.Background())
		defer stop()
		start := time.Now()
		c, rep := run(t, "hangs", 1, stop, ctx)
		if rep.End != EndCanceled || len(c.syncs) != 0 {
			t.Errorf("ended %q, synced %v", rep.End, c.syncs)
		}
		if d := time.Since(start); d > DefaultReadTimeout/2 {
			t.Errorf("the call-off waited %s for the read", d)
		}
	})
	for _, tc := range []struct{ name, what string }{
		{"the fence ends during the wait", "pods"},
		{"the fence ends right before the apply", "answers"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fence, cut := context.WithCancel(context.Background())
			defer cut()
			c, rep := runWith(t, tc.what, always, cut, fence, Control{Fence: fence})
			if rep.Manifests.State != Failed || rep.Manifests.Reason != ReasonHalted {
				t.Errorf("ended %q, the manifests %s/%s, want failed/halted", rep.End, rep.Manifests.State, rep.Manifests.Reason)
			}
			if len(c.syncs) != 0 {
				t.Errorf("synced %v past the fence", c.syncs)
			}
		})
	}
	t.Run("on another version, once", func(t *testing.T) {
		c, rep := run(t, "older kubelet", 1, nil, context.Background())
		if rep.End != "" || rep.Manifests.State != Done || len(c.syncs) != 1 {
			t.Errorf("ended %q, the manifests %s/%s, synced %v", rep.End, rep.Manifests.State, rep.Manifests.Reason, c.syncs)
		}
	})
	t.Run("on another version", func(t *testing.T) {
		c := newKubeCluster(1, 1, k8sFrom)
		e := kubeEngine(t, c, "10.0.1.10")
		began := false
		rep := e.Run(context.Background(), kreq(k8sTo), Control{Report: func(rp Report) {
			if rp.Manifests != nil && rp.Manifests.State == SyncingManifests && !began {
				began = true
				setK8s(c, "10.0.0.10", k8sFrom)
			}
		}})
		if !began || rep.Manifests.State != Failed || rep.Manifests.Reason != ReasonNoCPOnTarget {
			t.Errorf("the manifests %s/%s", rep.Manifests.State, rep.Manifests.Reason)
		}
	})
}

// Right before a kubelet change a control plane's API server that was not
// read is read again; one that keeps from being read stops the machine, a
// call-off ends the wait, and one read on an older version is the answer.
func TestTheAPIServersAreReadAgainBeforeAKubelet(t *testing.T) {
	at := func(t *testing.T, ctx context.Context, what string, fails int32, stop func()) (*cluster, Reason, int32) {
		c := newKubeCluster(2, 1, k8sTo)
		e := kubeEngine(t, c, "10.0.1.10")
		r := &run{e: e, req: kreq(k8sTo), toEnd: context.Background()}
		r.entries, _ = e.members(context.Background(), ft{c}, nil)
		left := &atomic.Int32{}
		left.Store(fails)
		failing(e, c, "10.0.0.11", what, "", left, stop)
		start := c.now()
		why := r.apiServersAt(ctx)
		if d := c.now().Sub(start); d > DefaultReadRetry {
			t.Errorf("waited %s", d)
		}
		return c, why, fails - left.Load()
	}
	for _, what := range []string{"pods", "made again"} {
		if _, why, n := at(t, context.Background(), what, 1, nil); why != "" || n != 1 {
			t.Errorf("%s, once: %q after %d failed reads", what, why, n)
		}
		if _, why, n := at(t, context.Background(), what, always, nil); why != ReasonNotHealthy || n < 2 {
			t.Errorf("%s, always: %q after %d failed reads", what, why, n)
		}
		ctx, stop := context.WithCancel(context.Background())
		if _, _, n := at(t, ctx, what, always, stop); n != 1 {
			t.Errorf("%s, called off: read %d times", what, n)
		}
		stop()
	}
	c := newKubeCluster(1, 1, k8sFrom)
	e := kubeEngine(t, c, "10.0.1.10")
	r := &run{e: e, req: kreq(k8sTo), toEnd: context.Background()}
	r.entries, _ = e.members(context.Background(), ft{c}, nil)
	start := c.now()
	if why := r.apiServersAt(context.Background()); why != ReasonAPIServerBehind || !c.now().Equal(start) {
		t.Errorf("an older API server: %q after %s", why, c.now().Sub(start))
	}
}

// A machine that missed the first ask and then answers with another of its
// addresses as its node IP is not the one the list named: nothing is sent to
// it under that name.
func TestAMachineThatAnswersUnderAnotherNameIsRefused(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.1.10").more = []netip.Addr{netip.MustParseAddr("10.9.0.10")}
	missed := false
	e := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) { return renamed{ft{c}, &missed}, nil }
	})
	rep := e.Run(context.Background(), kreq(k8sTo), Control{})
	if rep.Refused != ReasonUnreachable || len(c.tries()) != 0 || !missed {
		t.Errorf("ended %q (refused %q), tries %v", rep.End, rep.Refused, c.tries())
	}
}

// renamed is the cluster whose worker misses its first ask, and then says
// that its node IP is its second address.
type renamed struct {
	ft
	missed *bool
}

func (r renamed) NodeIP(ctx context.Context, node string) ([]netip.Addr, error) {
	if node != "10.0.1.10" && node != "10.9.0.10" {
		return r.ft.NodeIP(ctx, node)
	}
	if !*r.missed {
		*r.missed = true
		return nil, errFake
	}
	return []netip.Addr{netip.MustParseAddr("10.9.0.10")}, nil
}
