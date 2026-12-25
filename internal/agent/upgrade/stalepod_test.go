package upgrade

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// lateTalos keeps saying a static pod's status from the try before: ready,
// on the target. until is when the status is read anew, zero before the try
// is made again.
type lateTalos struct {
	ft
	pod   string
	until func() (time.Time, bool)
	// before is what a read of the status says before the try is made
	// again: "" for the one of the try before.
	before string
}

func (l lateTalos) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	pods, err := l.ft.StaticPodStatuses(ctx, node)
	until, tried := l.until()
	if tried && !l.now().Before(until) {
		return pods, err
	}
	if !tried && l.before == "not read" && l.taken(node) {
		return nil, errRead
	}
	image := "registry.k8s.io/" + l.pod + ":" + k8sTo
	for i := range pods {
		if pods[i].ID == "kube-system/"+l.pod+"-"+l.c.m(node).host {
			pods[i].Ready, pods[i].Images = true, []string{image}
			pods[i].Containers = []observe.ContainerStatus{{Image: image}}
		}
	}
	return pods, err
}

// taken says that Talos took the try before back.
func (l lateTalos) taken(node string) bool {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	return l.c.m(node).kc.prev == nil
}

func (l lateTalos) now() time.Time {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	return l.c.clock
}

// A session that takes a run over waits until Talos takes the try before
// back, and makes the change again at once. As a stand showed it: the API
// server from before still answers for 12 s, then none does until the new
// one runs, at 95 s; Talos cannot read the pods meanwhile, and its status
// is the one of the try before, ready on the target, until 15 s after that.
// The change is kept for what this try runs only.
func TestATryMadeAgainIsNotKeptOnTheStatusOfTheOneBefore(t *testing.T) {
	const oldAnswers, newRuns, refresh = 12 * time.Second, 95 * time.Second, 15 * time.Second
	for _, tc := range []struct {
		name   string
		runs   bool
		before string
	}{
		{"the new API server runs", true, ""},
		{"the new API server never runs", false, ""},
		{"the new API server never runs, the status before the try not read", false, "not read"},
		{"the new API server never runs, Talos not reached before the try", false, "not reached"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := tc.runs
			c := newKubeCluster(1, 1, k8sFrom)
			m := c.m("10.0.0.10")
			_, last := fencedAt(t, c, "10.0.1.10", "10.0.0.10", "apiServer")
			var mu sync.Mutex
			var again time.Time
			h := &hooked{node: "10.0.0.10", field: "apiServer", afterTry: func(_ *kfake, at time.Time) {
				mu.Lock()
				defer mu.Unlock()
				again = at
			}}
			since := func() (time.Duration, bool) {
				mu.Lock()
				defer mu.Unlock()
				c.mu.Lock()
				defer c.mu.Unlock()
				return c.clock.Sub(again), !again.IsZero() && m.kc.prev != nil
			}
			away := func() bool {
				d, ok := since()
				return ok && d >= oldAnswers && (!runs || d < newRuns)
			}
			r := kreq(k8sTo)
			r.Last = last.Machines
			rep := hookedEngine(t, c, h, func(cfg *Config) {
				cfg.APIServer = apiServerAway{fa{c}, away}
				cfg.APIAnswers = func(context.Context) error {
					if away() {
						return errors.New("no answer")
					}
					return nil
				}
				cfg.Open = func(context.Context) (Talos, error) {
					if _, tried := since(); tc.before == "not reached" && !tried && (lateTalos{ft: ft{c}}).taken("10.0.0.10") {
						return nil, errRead
					}
					return lateTalos{ft{c}, "kube-apiserver", func() (time.Time, bool) {
						mu.Lock()
						defer mu.Unlock()
						if !runs {
							return again.Add(time.Hour), !again.IsZero()
						}
						return again.Add(newRuns + refresh), !again.IsZero()
					}, tc.before}, nil
				}
			}).Run(context.Background(), r, Control{})
			if n := c.triedTimes("10.0.0.10", "apiServer"); n != 2 {
				t.Fatalf("tried %d times: %v; end %q, %v", n, c.tries(), rep.End, states(rep))
			}
			if !runs {
				if got := states(rep)["10.0.0.10"]; got != "failed/tryRolledBack" || h.kept {
					t.Errorf("%s, kept %v (%v after the try)", got, h.kept, h.keptAt.Sub(again))
				}
				return
			}
			if got := states(rep)["10.0.0.10"]; got != "done/" {
				t.Errorf("%s, end %q", got, rep.End)
			}
			if d := h.keptAt.Sub(again); !h.kept || d < newRuns+refresh {
				t.Errorf("kept %v, %v after the try; its status was read anew at %v", h.kept, d, newRuns+refresh)
			}
		})
	}
}

// late is how old Talos's status may be once the kubelet answers again: it
// is read every 15 s, and one more read of it may fail.
const late = 29 * time.Second

// outageTalos is Talos while the API is away: its status of the pods cannot
// be read.
type outageTalos struct {
	ft
	away func() bool
}

func (o outageTalos) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	if o.away() {
		return nil, errRead
	}
	return o.ft.StaticPodStatuses(ctx, node)
}

// The status says a scheduler ready that ended while the API was away, until
// Talos reads the pods again after the API came back at 98 s. This one does
// not start again: the change is not kept, whatever the agent could read
// meanwhile.
func TestAReadyStatusFromBeforeTheOutageKeepsNothing(t *testing.T) {
	for _, tc := range []string{"the status is read", "the status is not read", "Talos is not reached"} {
		t.Run(tc, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			m := c.m("10.0.0.10")
			m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": func(since time.Duration) (observe.ContainerStatus, bool) {
				if since < apiAway+late {
					return observe.ContainerStatus{}, true
				}
				return observe.ContainerStatus{Restarts: 4}, false
			}}
			away := func() bool {
				d, ok := since(c, "scheduler")
				return ok && d < apiAway
			}
			h := &hooked{node: "10.0.0.10", field: "scheduler"}
			rep := hookedEngine(t, c, h, awayFor(c, "scheduler", "the API to the agent", apiAway), func(cfg *Config) {
				cfg.Open = func(context.Context) (Talos, error) {
					switch {
					case tc == "the status is read" || !away():
						return ft{c}, nil
					case tc == "the status is not read":
						return outageTalos{ft{c}, away}, nil
					}
					return nil, errRead
				}
			}).Run(context.Background(), kreq(k8sTo), Control{})
			if got := states(rep)["10.0.0.10"]; got != "failed/tryRolledBack" || h.kept {
				t.Errorf("%s, end %q, kept %v", got, rep.End, h.kept)
			}
		})
	}
}

// An agent that lost its Lease while the API was away takes its own try up
// again, and reads at first the pod's status from before: ready. The pod
// does not run since, and the change is not kept.
func TestATryTakenUpAgainIsNotKeptOnAnOldStatus(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	e, last := fencedAt(t, c, "10.0.1.10", "10.0.0.10", "apiServer")
	c.mu.Lock()
	c.clock = c.clock.Add(100 * time.Second)
	stale := c.clock.Add(late)
	m.onTarget = nil
	c.mu.Unlock()
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"apiServer": func(time.Duration) (observe.ContainerStatus, bool) {
		return observe.ContainerStatus{Restarts: 1}, c.clock.Before(stale) // under c.mu, as every read of the fake
	}}
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := e.Run(context.Background(), r, Control{})
	if n := c.triedTimes("10.0.0.10", "apiServer"); n != 1 {
		t.Fatalf("tried %d times: %v", n, c.tries())
	}
	if got := states(rep)["10.0.0.10"]; got != "failed/tryRolledBack" {
		t.Errorf("%s, end %q", got, rep.End)
	}
	for _, node := range c.written("keep") {
		if node == "10.0.0.10" {
			t.Errorf("kept: %v", c.writes)
		}
	}
}

// A try the status did not show before is kept as soon as its pod was read
// ready three times, 5 s apart: at 30 s when the pod needs 20 s. No age of a
// status is waited for.
func TestAFirstTryWaitsForNoOldStatus(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"apiServer": func(since time.Duration) (observe.ContainerStatus, bool) {
		return observe.ContainerStatus{}, since >= 20*time.Second
	}}
	var tried time.Time
	h := &hooked{node: "10.0.0.10", field: "apiServer", afterTry: func(_ *kfake, at time.Time) { tried = at }}
	rep := hookedEngine(t, c, h).Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.0.10"]; got != "done/" {
		t.Fatalf("%s, end %q", got, rep.End)
	}
	if d := h.keptAt.Sub(tried); d < 30*time.Second || d > 35*time.Second {
		t.Errorf("kept %v after the try, want its third ready read, at 30 s", d)
	}
}

// A kubelet's try has no static pod whose status could be old: taken up
// again, it is kept after its own three reads, 5 s apart.
func TestAKubeletsTryTakenUpAgainWaitsForNoOldStatus(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	e, last := fencedAt(t, c, "10.0.1.10", "10.0.0.10", "kubelet")
	c.mu.Lock()
	c.clock = c.clock.Add(100 * time.Second)
	again := c.clock
	var kept time.Time
	c.onWrite = func(n int) { // under c.mu
		if c.writes[n-1] == "keep 10.0.0.10" {
			kept = c.clock
		}
	}
	c.mu.Unlock()
	r := kreq(k8sTo)
	r.Last = last.Machines
	rep := e.Run(context.Background(), r, Control{})
	if got := states(rep)["10.0.0.10"]; got != "done/" || c.triedTimes("10.0.0.10", "kubelet") != 1 {
		t.Fatalf("%s, end %q, tries %v", got, rep.End, c.tries())
	}
	// Before it come the run's first gates and those of the three static pods
	// kept already, 10 s each.
	if d := kept.Sub(again); kept.IsZero() || d > 55*time.Second {
		t.Errorf("kept %v after it was taken up again, want at 50 s", d)
	}
}
