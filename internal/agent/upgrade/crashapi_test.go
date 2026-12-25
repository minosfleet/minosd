package upgrade

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"maps"
	"slices"
	"strings"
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
	var log bytes.Buffer
	h := &hooked{node: "10.0.0.10", field: "scheduler", onActive: func() {
		if d, ok := since(c, "scheduler"); ok && at < 206*time.Second {
			at = d
		}
	}}
	var before map[string]string
	h.afterTry = func(*kfake, time.Time) { before = maps.Clone(m.kc.prev) }
	rep := hookedEngine(t, c, h, awayFor(c, "scheduler", "the API to the agent", apiAway), func(cfg *Config) {
		cfg.Log = slog.New(slog.NewTextHandler(&log, nil))
	}).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed || states(rep)["10.0.0.10"] != "failed/rolledBackEarly" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	if at < 217*time.Second || at > 230*time.Second {
		t.Errorf("taken back %v after the change, want at the end at 217 s", at)
	}
	if n := strings.Count(log.String(), "a component ended while the Kubernetes API was away"); n != 1 {
		t.Errorf("the log names the crashes not counted %d times, want once:\n%s", n, log.String())
	}
	restored(t, m, before)
}

// Talos may keep a status from before the outage until 15 s after it: the
// two restarts it then says at once were made while the API was away.
func TestAStatusFromBeforeTheOutageIsNoCount(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	real := kubeletRestarts([]ran{{0, 11 * time.Second, 0}, {11 * time.Second, 22 * time.Second, 1}, {32 * time.Second, 43 * time.Second, 2}, {63 * time.Second, 0, 3}})
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": func(since time.Duration) (observe.ContainerStatus, bool) {
		if since < 59*time.Second {
			return real(0)
		}
		return real(since)
	}}
	rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, "scheduler", "the API to the agent", 44*time.Second)).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || states(rep)["10.0.0.10"] != "done/" {
		t.Errorf("end %q, %v", rep.End, states(rep))
	}
}

// Talos's status is up to 15 s old. The end of the last container started
// while the API was away is first read after the API came back: it is the
// outage's still.
func TestTheLastEndOfTheOutageIsReadLate(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	real := kubeletRestarts([]ran{
		{0, 12 * time.Second, 0}, {12 * time.Second, 23 * time.Second, 1}, {33 * time.Second, 44 * time.Second, 2}, {64 * time.Second, 0, 3},
	})
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": func(since time.Duration) (observe.ContainerStatus, bool) {
		return real(since.Truncate(15 * time.Second))
	}}
	rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, "scheduler", "the API to the agent", 40*time.Second)).Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || states(rep)["10.0.0.10"] != "done/" {
		t.Errorf("end %q, %v", rep.End, states(rep))
	}
}

// On a single control plane the API away for 98 s costs the agent its Lease
// after 75 s without a renewal. A scheduler that cannot run is then left as
// it is: this session applies nothing, and the try stays pending for Talos's
// window or for the agent that takes the request up.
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

// Without an outage a new pod's crash is a signal at the first read that
// shows it, though the pod before it had been started more often.
func TestANewPodsCrashCountsAtOnceWhenTheAPIAnswered(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	m.podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": func(since time.Duration) (observe.ContainerStatus, bool) {
		if since < 10*time.Second {
			return observe.ContainerStatus{Restarts: 5}, false
		}
		return crashing(observe.WaitingCrashLoop, 2), false
	}}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.0.10"]; got != "failed/rolledBackEarly" {
		t.Errorf("%s", got)
	}
}

// boundTalos is a Talos whose read of the static pods fails once its bound
// has passed, as a real one does.
type boundTalos struct{ ft }

func (t boundTalos) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	// By the clock: the context's own timer may not have run yet.
	if dl, ok := ctx.Deadline(); ok && !time.Now().Before(dl) {
		return nil, context.DeadlineExceeded
	}
	return t.ft.StaticPodStatuses(ctx, node)
}

// An API that takes the question and gives no answer uses up the bound of
// its own read, not that of the pod's status: an image nothing can be
// started from is a signal still.
func TestAnAPIThatHangsHidesNoImageSignal(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.0.10").podSig = map[string]observe.ContainerStatus{"scheduler": {Waiting: observe.WaitingInvalidImageName}}
	rep := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.ReadTimeout = 20 * time.Millisecond
		cfg.Open = func(context.Context) (Talos, error) { return boundTalos{ft{c}}, nil }
		cfg.APIAnswers = func(ctx context.Context) error {
			if _, ok := since(c, "scheduler"); !ok {
				return nil
			}
			<-ctx.Done()
			return ctx.Err()
		}
	}).Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.0.10"]; got != "failed/rolledBackEarly" {
		t.Errorf("%s", got)
	}
}

// slowNodes is the Kubernetes API that answers no read while it is away, and
// each only after the time of slow.
type slowNodes struct {
	fn
	away func() bool
	slow time.Duration
}

func (n slowNodes) ControlPlane(ctx context.Context, m Machine) (bool, error) {
	if n.away() {
		_ = n.fn.c.sleep(ctx, n.slow)
		return false, errors.New("no answer")
	}
	return n.fn.ControlPlane(ctx, m)
}

// slowTalos takes the time of slow for each read of the static pods.
type slowTalos struct {
	ft
	slow time.Duration
}

func (t slowTalos) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	_ = t.c.sleep(ctx, t.slow)
	return t.ft.StaticPodStatuses(ctx, node)
}

// Slow reads, of the API while it is away or of Talos, make the last one
// without an answer old. The status from before the outage is held against
// the time the API was first read to answer: a sound scheduler is kept,
// wherever between two reads the API came back.
func TestSlowReadsMakeNoCrashOfTheOutageCount(t *testing.T) {
	for _, slow := range []string{"the API", "Talos"} {
		for long := 80 * time.Second; long < 95*time.Second; long += time.Second {
			c := newKubeCluster(1, 1, k8sFrom)
			real := kubeletRestarts([]ran{
				{0, 11 * time.Second, 0}, {11 * time.Second, 22 * time.Second, 1}, {32 * time.Second, 43 * time.Second, 2},
				{63 * time.Second, 74 * time.Second, 3}, {114 * time.Second, 0, 4},
			})
			c.m("10.0.0.10").podAt = map[string]func(time.Duration) (observe.ContainerStatus, bool){"scheduler": func(since time.Duration) (observe.ContainerStatus, bool) {
				if since < long+15*time.Second {
					return real(0)
				}
				return real(since)
			}}
			rep := kubeEngine(t, c, "10.0.1.10", awayFor(c, "scheduler", "the API to the agent", long), func(cfg *Config) {
				if slow == "Talos" {
					cfg.Open = func(context.Context) (Talos, error) { return slowTalos{ft{c}, 9 * time.Second}, nil }
					return
				}
				cfg.Nodes = slowNodes{fn{c}, func() bool {
					d, ok := since(c, "scheduler")
					return ok && d < long
				}, 10 * time.Second}
			}).Run(context.Background(), kreq(k8sTo), Control{})
			if rep.End != "" || states(rep)["10.0.0.10"] != "done/" {
				t.Errorf("slow reads of %s, the API away for %s: end %q, %v", slow, long, rep.End, states(rep))
			}
		}
	}
}
