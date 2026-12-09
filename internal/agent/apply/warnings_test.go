package apply

import (
	"context"
	"errors"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
)

// mirror is a change that carries one warning on both lines: registries
// may block the machine's pulls.
const mirror = "machine:\n  registries:\n    mirrors:\n      example.com:\n        endpoints:\n          - https://mirror.example.com\n"

// A change whose warnings the request did not acknowledge is refused on
// the machine, whatever else it holds; the same change acknowledged, or
// acknowledged with more words than it needs, is built.
func TestBuildRefusesAWarningNotAcknowledged(t *testing.T) {
	raw := node(t, "1.13", machine.TypeWorker, "")
	l := leaves(t, mirror)
	for _, c := range []struct {
		name string
		ack  []livelist.Word
		want Reason
	}{
		{"nothing acknowledged", nil, ReasonNotAcknowledged},
		{"another word", []livelist.Word{livelist.MayCutNetwork}, ReasonNotAcknowledged},
		{"its word", []livelist.Word{livelist.MayBlockImages}, ""},
		{"its word and more", []livelist.Word{livelist.MayCutNetwork, livelist.MayBlockImages}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			if _, why := Build(raw, "v1.13.12", l, c.ack); why != c.want {
				t.Errorf("Build gives %q, want %q", why, c.want)
			}
		})
	}
	// A change of no warning needs none.
	if _, why := Build(raw, "v1.13.12", leaves(t, labels["1.13"]), nil); why != "" {
		t.Errorf("a label without acknowledgement: Build gives %q", why)
	}
}

// The batch's acknowledgement reaches the engine's build: unacknowledged,
// no machine is tried; acknowledged, the change goes.
func TestTheBatchCarriesTheAcknowledgement(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	r := c.engineWith(t, &events{}, long).RunBatched(context.Background(), []compare.Part{{Leaves: leaves(t, mirror)}}, nil, Batch{}, nil)
	if len(c.applies) != 0 {
		t.Errorf("an unacknowledged change was tried: %v", c.applies)
	}
	if got := outcome(c, r); len(got) != 1 || got[0] != "worker-a refused warningNotAcknowledged" {
		t.Errorf("the rollout ended %v (refused %q)", got, r.Refused)
	}
	c = newCluster(t, "1.13", "worker")
	r = c.engineWith(t, &events{}, long).RunBatched(context.Background(), []compare.Part{{Leaves: leaves(t, mirror)}}, nil,
		Batch{Acknowledged: []livelist.Word{livelist.MayBlockImages}}, nil)
	wantOutcome(t, c, r, "worker-a confirmed")
}

// After a try, a port that took a new connection before it and takes none
// now fails the gates, and the try is not kept; ports that were closed
// before the try are not asked again.
func TestANewConnectionRefusedFailsTheGates(t *testing.T) {
	refused := errors.New("connection refused")
	for _, c := range []struct {
		name string
		dial func(c *cluster, port int) error
		want string
	}{
		{"Talos's port closes after the try", func(c *cluster, port int) error {
			if port == talosPort && len(c.applies) > 0 {
				return refused
			}
			return nil
		}, "worker-a rolledBack gatesFailed"},
		{"the kubelet's port closes after the try", func(c *cluster, port int) error {
			if port == kubeletPort && len(c.applies) > 0 {
				return refused
			}
			return nil
		}, "worker-a rolledBack gatesFailed"},
		{"both stay open", func(*cluster, int) error { return nil }, "worker-a confirmed"},
		{"both closed from the start", func(*cluster, int) error { return refused }, "worker-a confirmed"},
		{"both closed before the try and open after it", func(c *cluster, _ int) error {
			if len(c.applies) == 0 {
				return refused
			}
			return nil
		}, "worker-a confirmed"},
		{"the kubelet's closed from the start", func(_ *cluster, port int) error {
			if port == kubeletPort {
				return refused
			}
			return nil
		}, "worker-a confirmed"},
	} {
		t.Run(c.name, func(t *testing.T) {
			cl := newCluster(t, "1.13", "worker")
			e := cl.engineWith(t, &events{}, func(cfg *Config) {
				long(cfg)
				cfg.Dial = func(_ context.Context, _ string, port int) error { return c.dial(cl, port) }
			})
			r := e.RunBatched(context.Background(), []compare.Part{{Leaves: leaves(t, sysctl)}}, nil, Batch{}, nil)
			wantOutcome(t, cl, r, c.want)
		})
	}
}

// A change of a control-plane component through a 1.14 document restarts
// its static pod, as the same change through the legacy fields does.
func TestTheDocumentsRestartTheirStaticPods(t *testing.T) {
	raw := node(t, "1.14", machine.TypeControlPlane, "")
	for kind, part := range map[string]string{
		"KubeAPIServerConfig":         "apiServer",
		"KubeControllerManagerConfig": "controllerManager",
		"KubeSchedulerConfig":         "scheduler",
	} {
		sent := patched(t, raw, "apiVersion: v1alpha1\nkind: "+kind+"\nextraArgs:\n  v: \"3\"\n")
		if got := restarts(raw, sent); len(got) != 1 || got[0] != restartedBy[part] {
			t.Errorf("%s restarts %v, want %s", kind, got, restartedBy[part])
		}
	}
}

// A control plane is never renamed: the change is refused before any try.
func TestAControlPlaneIsNotRenamed(t *testing.T) {
	text := "machine:\n  kubelet:\n    registerWithFQDN: true\n"
	if _, why := Build(node(t, "1.13", machine.TypeControlPlane, ""), "v1.13.12", leaves(t, text), livelist.Words); why != ReasonNotLive {
		t.Errorf("a control plane: Build gives %q, want %q", why, ReasonNotLive)
	}
	if _, why := Build(node(t, "1.13", machine.TypeWorker, ""), "v1.13.12", leaves(t, text), livelist.Words); why != "" {
		t.Errorf("a worker: Build gives %q", why)
	}
}

// With no port reached before the try, a request that acknowledges a cut
// of the network tries nothing; one that does not is tried.
func TestNoBaselineRefusesACutOfTheNetwork(t *testing.T) {
	refused := errors.New("connection refused")
	for _, c := range []struct {
		ack  []livelist.Word
		want string
	}{
		{[]livelist.Word{livelist.MayCutNetwork}, "worker-a refused notHealthyBefore"},
		{nil, "worker-a confirmed"},
	} {
		cl := newCluster(t, "1.13", "worker")
		e := cl.engineWith(t, &events{}, func(cfg *Config) {
			long(cfg)
			cfg.Dial = func(context.Context, string, int) error { return refused }
		})
		r := e.RunBatched(context.Background(), []compare.Part{{Leaves: leaves(t, sysctl)}}, nil, Batch{Acknowledged: c.ack}, nil)
		wantOutcome(t, cl, r, c.want)
	}
}
