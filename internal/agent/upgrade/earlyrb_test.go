package upgrade

import (
	"bytes"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// step is the machine's step in the report.
func step(rep Report, addr string) MachineStep {
	for _, m := range rep.Machines {
		if m.Machine == addr {
			return m
		}
	}
	return MachineStep{}
}

// restored says that the machine runs and keeps exactly the configuration
// it had before the request, with no try pending.
func restored(t *testing.T, m *fm, before map[string]string) {
	t.Helper()
	if !maps.Equal(m.kc.active, before) || !maps.Equal(m.kc.stored, before) || m.kc.prev != nil {
		t.Errorf("%s: runs %v, keeps %v, pending %v; want %v", m.addr, m.kc.active, m.kc.stored, m.kc.prev != nil, before)
	}
}

// crashing is a container of the target image that cannot start: restarted
// twice, its last run failed, the kubelet waiting on it with reason.
func crashing(reason string, restarts int) observe.ContainerStatus {
	return observe.ContainerStatus{Restarts: restarts, Waiting: reason, LastFailed: true}
}

// Each terminal signal ends the try at once: the configuration from before
// is applied without a reboot, the machine ends failed rolledBackEarly long
// before the try's window, and the request stops as after a failed gate.
func TestEachSignalRollsBackEarly(t *testing.T) {
	for _, tc := range []struct {
		name   string
		addr   string
		field  string
		window time.Duration
		edit   func(m *fm)
	}{
		{"a crashing API server", "10.0.0.10", "apiServer", DefaultControlPlaneWindow, func(m *fm) {
			m.podSig = map[string]observe.ContainerStatus{"apiServer": crashing(observe.WaitingCrashLoop, 2)}
		}},
		{"an API server that cannot run its container", "10.0.0.10", "apiServer", DefaultControlPlaneWindow, func(m *fm) {
			m.podSig = map[string]observe.ContainerStatus{"apiServer": crashing(observe.WaitingRunContainerError, 4)}
		}},
		{"a controller manager of an invalid image name", "10.0.0.10", "controllerManager", DefaultControlPlaneWindow, func(m *fm) {
			m.podSig = map[string]observe.ContainerStatus{"controllerManager": {Waiting: observe.WaitingInvalidImageName}}
		}},
		{"a scheduler whose image is never pulled", "10.0.0.10", "scheduler", DefaultControlPlaneWindow, func(m *fm) {
			m.podSig = map[string]observe.ContainerStatus{"scheduler": {Waiting: observe.WaitingErrImageNeverPull}}
		}},
		{"a kubelet service that failed", "10.0.1.10", "kubelet", DefaultWorkerWindow, func(m *fm) {
			m.kubeletFailedOn, m.kubeletPreparing = "ghcr.io/siderolabs/kubelet:"+k8sTo, 2
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			m := c.m(tc.addr)
			before := maps.Clone(m.kc.active)
			tc.edit(m)
			r := kreq(k8sTo)
			r.Drain, r.DrainTimeout = true, 10*time.Minute
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), r, Control{})
			if rep.End != EndGateFailed || states(rep)[tc.addr] != "failed/rolledBackEarly" {
				t.Fatalf("end %q, %v", rep.End, states(rep))
			}
			if tc.addr == "10.0.0.10" {
				// The control plane's fields before this one were kept.
				for _, f := range []string{"apiServer", "controllerManager", "scheduler"} {
					if f == tc.field {
						break
					}
					before[f] = strings.Replace(before[f], k8sFrom, k8sTo, 1)
				}
			}
			if tc.addr == "10.0.1.10" {
				// Every field of the control plane was moved and kept.
				cp := c.m("10.0.0.10")
				if imageVersion(cp.kc.stored["kubelet"]) != k8sTo {
					t.Errorf("the control plane keeps %v", cp.kc.stored)
				}
			}
			restored(t, m, before)
			s := step(rep, tc.addr)
			if took := s.Ended.Sub(s.Started); took >= tc.window/2 {
				t.Errorf("the machine ended %v after it began: not early (window %v)", took, tc.window)
			}
			if n := c.triedTimes(tc.addr, tc.field); n != 1 {
				t.Errorf("%s tried %d times", tc.field, n)
			}
			if tc.field == "kubelet" {
				// The node of a kubelet that was tried and did not end done
				// stays cordoned.
				if !c.cordoned[tc.addr] || slices.Contains(c.written("uncordon"), tc.addr) {
					t.Errorf("the worker was given back: cordoned %v, %v", c.cordoned[tc.addr], c.writes)
				}
			}
		})
	}
}

// What is not a terminal signal never ends a try early: the try waits for
// its gates, and Talos takes it back at the end of its window, as before.
func TestNoSignalWaitsForTheWindow(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(m *fm)
	}{
		{"a status Talos has not refreshed: the old image, Ready, crashing", func(m *fm) {
			// The pod stays on the image from before (its status not
			// refreshed since the try), and says it crashed.
			m.kc.stuck = map[string]bool{"apiServer": true}
			stale := crashing(observe.WaitingCrashLoop, 5)
			stale.Image = "registry.k8s.io/kube-apiserver:" + k8sFrom
			m.podSig = map[string]observe.ContainerStatus{"apiServer": stale}
		}},
		{"one restart", func(m *fm) {
			m.podSig = map[string]observe.ContainerStatus{"apiServer": crashing(observe.WaitingCrashLoop, 1)}
		}},
		{"restarts without a failed exit", func(m *fm) {
			m.podSig = map[string]observe.ContainerStatus{"apiServer": {Restarts: 4, Waiting: observe.WaitingCrashLoop}}
		}},
		{"an image that is pulled again", func(m *fm) {
			m.podSig = map[string]observe.ContainerStatus{"apiServer": crashing("ErrImagePull", 5)}
		}},
		{"an image whose pull backs off", func(m *fm) {
			m.podSig = map[string]observe.ContainerStatus{"apiServer": crashing("ImagePullBackOff", 5)}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			m := c.m("10.0.0.10")
			before := maps.Clone(m.kc.active)
			tc.edit(m)
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
			if rep.End != EndGateFailed || states(rep)["10.0.0.10"] != "failed/tryRolledBack" {
				t.Fatalf("end %q, %v", rep.End, states(rep))
			}
			if slices.Contains(c.written("keep"), "10.0.0.10") {
				t.Errorf("a configuration was applied without a try: %v", c.writes)
			}
			restored(t, m, before)
			s := step(rep, "10.0.0.10")
			if took := s.Ended.Sub(s.Started); took < DefaultControlPlaneWindow {
				t.Errorf("the machine ended %v after it began, before the window", took)
			}
		})
	}

	// A kubelet service read Failed only before it was seen in another
	// state since the try may be the kubelet's from before: no signal.
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	w.kubeletFailedOn = "ghcr.io/siderolabs/kubelet:" + k8sTo
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != EndGateFailed || states(rep)["10.0.1.10"] != "failed/tryRolledBack" {
		t.Fatalf("a kubelet Failed at the first read: end %q, %v", rep.End, states(rep))
	}
}

// A healthy restart, as every stand showed it (no restart counted, no
// waiting reason), is no signal: the change is kept.
func TestAHealthyRestartIsKept(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	c.m("10.0.0.10").podSig = map[string]observe.ContainerStatus{"apiServer": {}, "controllerManager": {}, "scheduler": {}}
	rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
	if rep.End != "" || states(rep)["10.0.0.10"] != "done/" || states(rep)["10.0.1.10"] != "done/" {
		t.Fatalf("a healthy restart: end %q, %v", rep.End, states(rep))
	}
	if len(c.written("keep")) != 6 {
		t.Errorf("kept %v", c.written("keep"))
	}
}

// The apply of the configuration from before is not taken as asked:
//   - its answer is lost and the machine runs it: rolledBackEarly;
//   - refused while Talos's timer still runs (Talos 1.14.1 and later):
//     Talos takes the try back at the end of its window, tryRolledBack;
//   - refused, and the refusal ended the timer (Talos 1.13 and 1.14.0):
//     the machine still runs the failed change at the end of the window,
//     rollbackUnconfirmed, never done, and nothing else is applied.
func TestARefusedRestore(t *testing.T) {
	for _, tc := range []struct {
		name  string
		edit  func(k *kfake)
		want  string
		early bool
	}{
		{"its answer lost", func(k *kfake) { k.confirmLost = true }, "failed/rolledBackEarly", true},
		{"refused, the timer runs", func(k *kfake) { k.keepRefused = true }, "failed/tryRolledBack", false},
		{"refused, the timer ended", func(k *kfake) { k.keepRefused, k.endsTimer = true, true }, "failed/rollbackUnconfirmed", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			m := c.m("10.0.0.10")
			before := maps.Clone(m.kc.active)
			m.podSig = map[string]observe.ContainerStatus{"apiServer": crashing(observe.WaitingCrashLoop, 3)}
			tc.edit(m.kc)
			rep := kubeEngine(t, c, "10.0.1.10").Run(context.Background(), kreq(k8sTo), Control{})
			if got := states(rep)["10.0.0.10"]; got != tc.want {
				t.Fatalf("end %q, control plane %s", rep.End, got)
			}
			if got := c.written("keep"); !slices.Equal(got, []string{"10.0.0.10"}) {
				t.Errorf("applies without a try %v, want one", got)
			}
			s := step(rep, "10.0.0.10")
			took := s.Ended.Sub(s.Started)
			if tc.early != (took < DefaultControlPlaneWindow) {
				t.Errorf("the machine ended %v after it began", took)
			}
			if tc.want == "failed/rollbackUnconfirmed" {
				if rep.End != EndMachineFailed || imageVersion(m.kc.active["apiServer"]) != k8sTo {
					t.Errorf("end %q, runs %v", rep.End, m.kc.active)
				}
				if took < DefaultControlPlaneWindow+DefaultRollbackWait {
					t.Errorf("ended %v after it began, before the window and its wait", took)
				}
				return
			}
			if rep.End != EndGateFailed {
				t.Errorf("end %q", rep.End)
			}
			restored(t, m, before)
		})
	}
}

// A session that takes over a request whose machine ended rolledBackEarly
// never tries the change again: the report is final. What holds it is the
// takeover's rule for any machine reported failed (endedBefore): the run
// ends at once, machineFailed, and changes nothing. This test pins that an
// early rollback is reported so, failed and not in a step a takeover
// would go on with, and that the takeover writes nothing at all.
func TestATakeoverAfterAnEarlyRollbackDoesNotRetry(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	m := c.m("10.0.0.10")
	m.podSig = map[string]observe.ContainerStatus{"apiServer": crashing(observe.WaitingCrashLoop, 2)}
	e := kubeEngine(t, c, "10.0.1.10")
	first := e.Run(context.Background(), kreq(k8sTo), Control{})
	if states(first)["10.0.0.10"] != "failed/rolledBackEarly" {
		t.Fatalf("first run: end %q, %v", first.End, states(first))
	}
	tries := c.tries()
	writes := len(c.writes)
	for _, again := range []*Engine{e, kubeEngine(t, c, "10.0.1.10")} {
		r := kreq(k8sTo)
		r.Last = first.Machines
		rep := again.Run(context.Background(), r, Control{})
		if rep.End != EndMachineFailed || states(rep)["10.0.0.10"] != "failed/rolledBackEarly" {
			t.Errorf("takeover: end %q, %v", rep.End, states(rep))
		}
		if len(c.writes) != writes {
			t.Errorf("the takeover wrote %v", c.writes[writes:])
		}
		if got := c.tries(); !slices.Equal(got, tries) {
			t.Errorf("the takeover tried again: %v", got)
		}
	}
}

// Nothing Talos says of a failed component reaches the report or the
// agent's log: only the word of the signal and the machine's reason.
func TestNothingOfTalosTextLeavesWithASignal(t *testing.T) {
	var log syncBuffer
	c := newKubeCluster(1, 1, k8sFrom)
	w := c.m("10.0.1.10")
	w.kubeletFailedOn, w.kubeletPreparing = "ghcr.io/siderolabs/kubelet:"+k8sTo, 1
	w.kubeletMsg = "LEAK failed to pull image: rpc error: unauthorized for token s3cr3t"
	var reps reports
	rep := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.Log = slog.New(slog.NewTextHandler(&log, &slog.HandlerOptions{Level: slog.LevelDebug}))
	}).Run(context.Background(), kreq(k8sTo), Control{Report: reps.add})
	if states(rep)["10.0.1.10"] != "failed/rolledBackEarly" {
		t.Fatalf("end %q, %v", rep.End, states(rep))
	}
	if !strings.Contains(log.String(), "signal="+signalKubelet) {
		t.Errorf("the log does not name the signal: %s", log.String())
	}
	if strings.Contains(log.String(), "LEAK") || strings.Contains(log.String(), "s3cr3t") {
		t.Errorf("the log carries Talos's text: %s", log.String())
	}
	for _, rp := range append(reps.all, rep) {
		for _, m := range rp.Machines {
			if strings.Contains(string(m.Reason), "LEAK") || !slices.Contains(Reasons, m.Reason) && m.Reason != "" {
				t.Errorf("a report's reason %q", m.Reason)
			}
		}
	}
}

// syncBuffer is a log writer the engine's goroutines may share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
