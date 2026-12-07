package upgrade

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
	"time"
)

// gateOf is one control plane's check on a cluster of one control plane,
// with the engine's log in buf.
func gateOf(t *testing.T, c *cluster, buf *bytes.Buffer) bool {
	t.Helper()
	e := engine(t, c, "10.0.0.10", func(cfg *Config) {
		if buf != nil {
			cfg.Log = slog.New(slog.NewTextHandler(buf, nil))
		}
	})
	en := &entry{addr: "10.0.0.10", hostname: "cp-1", cp: true}
	return e.check(context.Background(), ft{c}, en, []*entry{en})
}

// A control plane's API server passes the gate only when it answers 200
// to /readyz now: a StaticPodStatus that stays Ready over an API server
// that is gone (Talos keeps the last status it read) does not pass it, nor
// does any other answer; the status still refuses when it says not Ready.
func TestTheAPIServerGateAsksTheAPIServer(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(*fm)
		want bool
	}{
		{"200 and a Ready status", func(*fm) {}, true},
		{"a Ready status frozen over a refused connection", func(m *fm) { m.readyz = -1 }, false},
		{"a Ready status and 500", func(m *fm) { m.readyz = 500 }, false},
		{"a Ready status and 401", func(m *fm) { m.readyz = 401 }, false},
		{"a Ready status and 503", func(m *fm) { m.readyz = 503 }, false},
		{"200 and a status that is not Ready", func(m *fm) { m.podNotReady = map[string]bool{"apiServer": true} }, false},
		{"200 and a port that cannot be read", func(m *fm) { m.apiPortFails = true }, false},
		{"200 and a Node without the control-plane role", func(m *fm) { m.nodeNoCPRole = true }, false},
		{"200 and a Node that cannot be read", func(m *fm) { m.nodeCPFails = true }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(1, 0)
			tc.set(c.m("10.0.0.10"))
			if got := gateOf(t, c, nil); got != tc.want {
				t.Errorf("the gate: %v, want %v", got, tc.want)
			}
		})
	}
}

// The read goes to the machine's own address (its node IP, which the
// engine names it by) and to the port its configuration gives, never to
// another address of the machine or to the cluster's endpoint.
func TestTheAPIServerIsAskedAtTheMachinesAddressAndPort(t *testing.T) {
	c := newCluster(1, 0)
	m := c.m("10.0.0.10")
	m.apiPort = 7443
	m.more = nil
	if !gateOf(t, c, nil) {
		t.Fatal("the gate did not pass on 7443")
	}
	eq(t, "asked", c.readyzAsked, []string{"10.0.0.10:7443"})
	// No port read: nothing is asked.
	c = newCluster(1, 0)
	c.m("10.0.0.10").apiPortFails = true
	if gateOf(t, c, nil) {
		t.Error("the gate passed with no port")
	}
	eq(t, "asked without a port", c.readyzAsked, nil)
	// A worker's gate asks no API server.
	c = newCluster(1, 1)
	e := engine(t, c, "10.0.0.10")
	cp := &entry{addr: "10.0.0.10", cp: true}
	if !e.check(context.Background(), ft{c}, &entry{addr: "10.0.1.10"}, []*entry{cp}) {
		t.Error("a worker's gate failed")
	}
	eq(t, "asked for a worker", c.readyzAsked, nil)
}

// The log says the class of an answer that is not ready when it changes,
// once, and never what the API server sent.
func TestTheAPIServerGateLogsTheClassOnly(t *testing.T) {
	c := newCluster(1, 0)
	var buf bytes.Buffer
	e := engine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.Log = slog.New(slog.NewTextHandler(&buf, nil))
		cfg.APIServer = bodyErr{}
	})
	en := &entry{addr: "10.0.0.10", hostname: "cp-1", cp: true}
	for range 3 {
		if e.check(context.Background(), ft{c}, en, []*entry{en}) {
			t.Fatal("passed on a 503")
		}
	}
	out := buf.String()
	if strings.Count(out, "class=\"status 503\"") != 1 {
		t.Errorf("the class is not logged once:\n%s", out)
	}
	if strings.Contains(out, "etcd-failed-body") {
		t.Errorf("the log holds the answer:\n%s", out)
	}
	// Back to ready: said once.
	e.cfg.APIServer = fa{c}
	for range 2 {
		if !e.check(context.Background(), ft{c}, en, []*entry{en}) {
			t.Fatal("did not pass on 200")
		}
	}
	if n := strings.Count(buf.String(), "answers ready again"); n != 1 {
		t.Errorf("ready again said %d times:\n%s", n, buf.String())
	}
}

// bodyErr answers 503 with an error whose text holds what a server sent.
type bodyErr struct{}

type bodyErrErr struct{}

func (bodyErrErr) Error() string { return "status 503: [-]etcd-failed-body" }
func (bodyErrErr) Class() string { return "status 503" }

func (bodyErr) Ready(context.Context, string, int) error { return bodyErrErr{} }

// A control plane whose API server does not come back after its reboot,
// while Talos's status of its pod stays Ready, fails its gates: the
// request stops there.
func TestAControlPlaneWhoseAPIServerStaysDownFailsTheRun(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.0.10").apiDownAfter = true
	rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{})
	got := states(rep)
	if got["10.0.0.10"] != "failed/gatesFailed" || rep.End != EndGateFailed {
		t.Errorf("the control plane: %s, ended %q", got["10.0.0.10"], rep.End)
	}
	if got["10.0.1.10"] != "skipped/halted" {
		t.Errorf("the worker after it: %s", got["10.0.1.10"])
	}
}

// The port is the one Talos gives its API server: the 1.14 document's
// apiPort, the earlier contract's localAPIServerPort, 6443 when the
// configuration gives none; nothing for a configuration that does not
// load.
func TestTheAPIServerPortIsTheConfigurations(t *testing.T) {
	for name, tc := range map[string]struct {
		raw  string
		want int
	}{
		"the earlier contract":          {"version: v1alpha1\nmachine:\n  type: controlplane\ncluster:\n  controlPlane:\n    endpoint: https://cp.example.test:6443\n    localAPIServerPort: 7443\n", 7443},
		"the earlier contract, no port": {"version: v1alpha1\nmachine:\n  type: controlplane\ncluster:\n  controlPlane:\n    endpoint: https://cp.example.test:6443\n", 6443},
		"the 1.14 document":             {"version: v1alpha1\nmachine:\n  type: controlplane\n---\napiVersion: v1alpha1\nkind: KubeAPIServerConfig\napiPort: 8443\n", 8443},
		"the 1.14 document, no port":    {"version: v1alpha1\nmachine:\n  type: controlplane\n---\napiVersion: v1alpha1\nkind: KubeAPIServerConfig\nimage: registry.k8s.io/kube-apiserver:v1.36.0\n", 6443},
		"out of range":                  {"version: v1alpha1\nmachine:\n  type: controlplane\ncluster:\n  controlPlane:\n    localAPIServerPort: 70000\n", 0},
		"not a configuration":           {"{{", 0},
	} {
		if got := configuredAPIPort([]byte(tc.raw)); got != tc.want {
			t.Errorf("%s: %d, want %d", name, got, tc.want)
		}
	}
}

// The token goes to no machine whose Node is not a control plane's: a
// member that says it is a control plane (discovery is each member's own
// word) is not asked when its Node lacks the role, nor when the Node
// cannot be read; the log says notControlPlaneNode.
func TestAMachineWithoutAControlPlaneNodeIsNotAsked(t *testing.T) {
	for name, set := range map[string]func(*fm){
		"no role":  func(m *fm) { m.nodeNoCPRole = true },
		"not read": func(m *fm) { m.nodeCPFails = true },
	} {
		c := newCluster(1, 0)
		set(c.m("10.0.0.10"))
		var buf bytes.Buffer
		if gateOf(t, c, &buf) {
			t.Errorf("%s: the gate passed", name)
		}
		eq(t, name+": asked", c.readyzAsked, nil)
		if !strings.Contains(buf.String(), `class=notControlPlaneNode`) {
			t.Errorf("%s: the log does not say notControlPlaneNode:\n%s", name, buf.String())
		}
	}
}

// deadlineOf records how long the read was given.
type deadlineOf struct{ left *time.Duration }

func (d deadlineOf) Ready(ctx context.Context, _ string, _ int) error {
	if dl, ok := ctx.Deadline(); ok {
		*d.left = time.Until(dl)
	}
	return nil
}

// One read of /readyz is bounded by ReadyzTimeout, inside the gate's read
// timeout.
func TestTheReadyzReadIsBounded(t *testing.T) {
	c := newCluster(1, 0)
	var left time.Duration
	e := engine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.APIServer = deadlineOf{&left}
		cfg.ReadyzTimeout = 2 * time.Second
		cfg.ReadTimeout = time.Minute
	})
	en := &entry{addr: "10.0.0.10", hostname: "cp-1", cp: true}
	if !e.check(context.Background(), ft{c}, en, []*entry{en}) {
		t.Fatal("the gate failed")
	}
	if left <= 0 || left > 2*time.Second {
		t.Errorf("the read was given %v, want at most 2s", left)
	}
	if e2 := engine(t, c, "10.0.0.10"); e2.cfg.ReadyzTimeout != DefaultReadyzTimeout || DefaultReadyzTimeout >= DefaultReadTimeout {
		t.Errorf("the default: %v (read timeout %v)", e2.cfg.ReadyzTimeout, DefaultReadTimeout)
	}
}
