package upgrade

import (
	"context"
	"errors"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// ran is a container that runs, and what it says once it has ended: the
// kubelet waits to start it again.
type ran struct {
	from, to time.Duration // since the pod's first read on the target
	restarts int
}

// kubeletRestarts is a container that starts and ends at the times of runs,
// waiting between them; the last run goes on when its end is 0.
func kubeletRestarts(runs []ran) func(time.Duration) (observe.ContainerStatus, bool) {
	return func(since time.Duration) (observe.ContainerStatus, bool) {
		at := observe.ContainerStatus{}
		for _, r := range runs {
			if since < r.from {
				break
			}
			at = observe.ContainerStatus{Restarts: r.restarts, LastFailed: r.restarts > 0}
			if r.to != 0 && since >= r.to {
				at = crashing(observe.WaitingCrashLoop, r.restarts)
			} else if r.to == 0 {
				return at, true
			}
		}
		return at, false
	}
}

// awhile is the container of a stand's scheduler on Talos 1.13: its own
// change started the API server anew, which answered nobody for 98 s, and a
// scheduler the API does not answer ends after 10 s. The kubelet waits 10,
// 20 and 40 s before the later starts; the one at 115 s finds the API.
var awhile = []ran{
	{0, 12 * time.Second, 0}, {12 * time.Second, 23 * time.Second, 1}, {33 * time.Second, 44 * time.Second, 2},
	{64 * time.Second, 75 * time.Second, 3}, {115 * time.Second, 0, 4},
}

const apiAway = 98 * time.Second

// since is how long ago the pod of field was first read on the target; false
// while it was not.
func since(c *cluster, field string) (time.Duration, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	at := c.m("10.0.0.10").onTarget[field]
	if at == nil {
		return 0, false
	}
	return c.clock.Sub(at.since), true
}

type apiServerAway struct {
	fa
	away func() bool
}

func (a apiServerAway) Ready(ctx context.Context, addr string, port int) error {
	if a.away() {
		return classErr("refused")
	}
	return a.fa.Ready(ctx, addr, port)
}

// awayFor makes the API answer nobody, or only not at the machine's own API
// server, for the time given after the change of field.
func awayFor(c *cluster, field, who string, long time.Duration) func(*Config) {
	away := func() bool {
		d, ok := since(c, field)
		return ok && d < long
	}
	return func(cfg *Config) {
		if who == "the machine's API server" {
			cfg.APIServer = apiServerAway{fa{c}, away}
			return
		}
		cfg.APIAnswers = func(context.Context) error {
			if away() {
				return errors.New("no answer")
			}
			return nil
		}
	}
}

// A controller manager and a scheduler of a sound image end again and again
// while the Kubernetes API is away, and stay once it answers: the change is
// kept. The crash is read on after the API came back too, while the kubelet
// waits to start the container that finds it.
func TestACrashWhileTheAPIIsAwayIsNoSignal(t *testing.T) {
	for _, field := range []string{"controllerManager", "scheduler"} {
		for _, who := range []string{"the machine's API server", "the API to the agent"} {
			t.Run(field+", "+who, func(t *testing.T) {
				c := newKubeCluster(1, 1, k8sFrom)
				m := c.m("10.0.0.10")
				m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){field: kubeletRestarts(awhile)}
				rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, field, who, apiAway)).Run(context.Background(), kreq(k8sTo), Control{})
				if rep.End != "" || states(rep)["10.0.0.10"] != "done/" {
					t.Errorf("end %q, %v", rep.End, states(rep))
				}
				if n := c.triedTimes("10.0.0.10", field); n != 1 {
					t.Errorf("tried %d times: %v", n, c.tries())
				}
			})
		}
	}
}

// One that ends also after the API came back cannot run: the end of the
// second container started since takes the try back, well before the
// window's end. (The agent keeps its Lease here, as it does with several
// control planes.)
func TestACrashAfterTheAPICameBackRollsBackEarly(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	runs := slices.Clone(awhile)
	runs[4].to = 126 * time.Second
	runs = append(runs, ran{206 * time.Second, 217 * time.Second, 5})
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": kubeletRestarts(runs)}
	at := time.Duration(0)
	h := &hooked{node: "10.0.0.10", field: "scheduler", onActive: func() {
		if d, ok := since(c, "scheduler"); ok && at < 206*time.Second {
			at = d
		}
	}}
	var before map[string]string
	h.afterTry = func(*kfake, time.Time) { before = maps.Clone(m.kc.prev) }
	rep := hookedEngine(t, c, h, awayFor(c, "scheduler", "the API to the agent", apiAway)).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed || states(rep)["10.0.0.10"] != "failed/rolledBackEarly" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	if at < 217*time.Second || at > 230*time.Second {
		t.Errorf("taken back %v after the change, want at the end at 217 s", at)
	}
	restored(t, m, before)
}

// Talos may keep a status from before the outage until 15 s after it: the
// two restarts it then says at once were made while the API was away.
func TestAStatusFromBeforeTheOutageIsNoCount(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	real := kubeletRestarts([]ran{{0, 12 * time.Second, 0}, {12 * time.Second, 23 * time.Second, 1}, {33 * time.Second, 44 * time.Second, 2}, {84 * time.Second, 0, 3}})
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": func(since time.Duration) (observe.ContainerStatus, bool) {
		if since < 70*time.Second {
			return real(0)
		}
		return real(since)
	}}
	rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, "scheduler", "the API to the agent", 55*time.Second)).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || states(rep)["10.0.0.10"] != "done/" {
		t.Errorf("end %q, %v", rep.End, states(rep))
	}
}

// The last container started while the API was away may be read as running
// after the API came back, and as ended a status later: its end is the
// outage's still.
func TestTheLastEndOfTheOutageIsReadLate(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": kubeletRestarts([]ran{
		{0, 12 * time.Second, 0}, {12 * time.Second, 23 * time.Second, 1}, {54 * time.Second, 80 * time.Second, 2}, {86 * time.Second, 0, 3},
	})}
	rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, "scheduler", "the API to the agent", 55*time.Second)).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || states(rep)["10.0.0.10"] != "done/" {
		t.Errorf("end %q, %v", rep.End, states(rep))
	}
}

// On a single control plane the API away for 98 s costs the agent its Lease
// after 75 s without a renewal. A scheduler that cannot run is then left to
// Talos's window: nothing is applied, and the try stays pending.
func TestTheLeaseIsLostBeforeASchedulersCrashCounts(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	runs := slices.Clone(awhile)
	runs[4].to = 126 * time.Second
	runs = append(runs, ran{206 * time.Second, 217 * time.Second, 5})
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": kubeletRestarts(runs)}
	live := func() bool {
		d, ok := since(c, "scheduler")
		return !ok || d < 75*time.Second
	}
	rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, "scheduler", "the API to the agent", apiAway)).Run(context.Background(), kreq(k8sTo), Control{Live: live})
	if got := states(rep)["10.0.0.10"]; got != "failed/canceled" {
		t.Errorf("%s", got)
	}
	if m.kc.prev == nil || c.triedTimes("10.0.0.10", "scheduler") != 1 {
		t.Errorf("the try pending: %v; tries %v", m.kc.prev != nil, c.tries())
	}
}

// A pod made anew counts its restarts from 0: two of them are a signal, as
// many as the earlier pod had before.
func TestANewPodsCrashAfterTheAPICameBackCounts(t *testing.T) {
	// The API answers from 98 s, and a status may be from before that until
	// 30 s later: a pod made within that time, and one made after it. The
	// pod before it did not come up either.
	before := slices.Clone(awhile)
	before[4].to = 126 * time.Second
	for _, made := range []time.Duration{105 * time.Second, 135 * time.Second} {
		c := newKubeCluster(1, 1, k8sFrom)
		m := c.m("10.0.0.10")
		m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": func(since time.Duration) (observe.ContainerStatus, bool) {
			if since < made {
				return kubeletRestarts(before)(since)
			}
			return kubeletRestarts([]ran{{0, 12 * time.Second, 0}, {12 * time.Second, 23 * time.Second, 1}, {33 * time.Second, 44 * time.Second, 2}})(since - made)
		}}
		rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, "scheduler", "the API to the agent", apiAway)).Run(context.Background(), kreq(k8sTo), Control{})
		if rep.End != EndGateFailed || states(rep)["10.0.0.10"] != "failed/rolledBackEarly" {
			t.Errorf("made after %s: end %q, %v", made, rep.End, states(rep))
		}
	}
}

// What the silence of the API does not explain is a signal during it: an
// API server that ends by itself, and an image nothing can be started from.
func TestTheAPIAwayHidesNoOtherSignal(t *testing.T) {
	for field, sig := range map[string]observe.ContainerStatus{
		"apiServer": crashing(observe.WaitingCrashLoop, 2),
		"scheduler": {Waiting: observe.WaitingInvalidImageName},
	} {
		t.Run(field, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			m := c.m("10.0.0.10")
			m.podSig = map[string]observe.ContainerStatus{field: sig}
			rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, field, "the machine's API server", time.Hour)).Run(context.Background(), kreq(k8sTo), Control{})
			if got := states(rep)["10.0.0.10"]; got != "failed/rolledBackEarly" {
				t.Errorf("%s", got)
			}
			if s := step(rep, "10.0.0.10"); s.Ended.Sub(s.Started) > DefaultControlPlaneWindow {
				t.Errorf("the machine ended %v after it began, past the window", s.Ended.Sub(s.Started))
			}
		})
	}
}
