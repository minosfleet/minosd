package apply

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/apigate"
)

// gateOf is one read of the gates of the machine of host, with the log in
// buf: the gate that did not pass, "" when all passed.
func gateOf(t *testing.T, c *cluster, host string, buf *bytes.Buffer) Gate {
	t.Helper()
	e := c.engine(t, &events{}, buf)
	var tg target
	var cps []target
	for _, a := range c.order {
		n := c.nodes[a]
		x := target{addr: a, hostname: n.hostname, controlPlane: n.cp}
		if n.cp {
			cps = append(cps, x)
		}
		if n.hostname == host {
			tg = x
		}
	}
	g, _ := e.check(context.Background(), &fake{c: c}, tg, cps)
	return g
}

// A control plane's API server passes only when /readyz answers 200 at
// the machine's address and the port of its configuration, its Node read
// as a control plane's first; a worker's API server is not asked, nor is
// another control plane's.
func TestAControlPlanesAPIServerIsAskedForReadyz(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "cp", "worker")
	if g := gateOf(t, c, "cp-a", nil); g != "" {
		t.Fatalf("a ready control plane: %s", g)
	}
	cpA := c.byHost("cp-a").addr
	if want := []string{"role " + cpA, "readyz " + cpA + ":6443"}; !slices.Equal(c.asks, want) {
		t.Errorf("asked %v, want %v", c.asks, want)
	}
	c.asks = nil
	if g := gateOf(t, c, "worker-c", nil); g != "" || len(c.asks) != 0 {
		t.Errorf("a worker: %s, asked %v", g, c.asks)
	}
}

// Each control plane is asked for its own API server: with only the
// second one's /readyz down, its gate fails and the first one's passes.
func TestEachControlPlaneIsAskedForItsOwnAPIServer(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "cp", "worker")
	c.byHost("cp-b").readyzDown = true
	if g := gateOf(t, c, "cp-b", nil); g != GateAPIServer {
		t.Errorf("cp-b, its API server down: %q", g)
	}
	if want := []string{"role " + c.byHost("cp-b").addr, "readyz " + c.byHost("cp-b").addr + ":6443"}; !slices.Equal(c.asks, want) {
		t.Errorf("cp-b: asked %v, want %v", c.asks, want)
	}
	c.asks = nil
	if g := gateOf(t, c, "cp-a", nil); g != "" {
		t.Errorf("cp-a, its API server up: %q", g)
	}
}

// A control plane that fails the API server's gate stops a request before
// any machine changes: with a control plane to change, that control plane
// is refused notHealthyBefore with the gate and the failing machine in its
// log, and the rest are skipped halted; with only workers to change, they
// are skipped controlPlanesUnhealthy and no machine records a gate.
func TestAnAPIServerDownStopsARequestBeforeAnyChange(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "cp", "worker")
	c.byHost("cp-b").readyzDown = true
	logs := map[string][]LogStep{}
	var mu sync.Mutex
	e := c.engineWith(t, &events{}, func(cfg *Config) {
		cfg.Steps = func(m string, steps []LogStep, _ int) {
			mu.Lock()
			defer mu.Unlock()
			logs[m] = slices.Clone(steps)
		}
	})
	r := e.Run(context.Background(), leaves(t, labels["1.14"]))
	wantOutcome(t, c, r, "cp-a refused notHealthyBefore", "cp-b skipped halted", "worker-c skipped halted")
	if len(c.applies) != 0 {
		t.Errorf("applied: %v", c.applies)
	}
	steps := logs[c.byHost("cp-a").addr]
	if len(steps) == 0 || steps[len(steps)-1].Gate != GateAPIServer || steps[len(steps)-1].GateMachine != c.byHost("cp-b").addr {
		t.Errorf("cp-a's log: %+v", steps)
	}

	c = newCluster(t, "1.14", "cp", "cp", "worker")
	c.byHost("cp-b").readyzDown = true
	logs = map[string][]LogStep{}
	e = c.engineWith(t, &events{}, func(cfg *Config) {
		cfg.Steps = func(m string, steps []LogStep, _ int) {
			mu.Lock()
			defer mu.Unlock()
			logs[m] = slices.Clone(steps)
		}
	})
	r = e.RunGated(context.Background(), leaves(t, labels["1.14"]), []string{c.byHost("worker-c").addr}, nil)
	wantOutcome(t, c, r, "cp-a notChosen", "cp-b notChosen", "worker-c skipped controlPlanesUnhealthy")
	if len(c.applies) != 0 {
		t.Errorf("applied: %v", c.applies)
	}
	for m, steps := range logs {
		for _, s := range steps {
			if s.Gate != "" {
				t.Errorf("%s recorded the gate %s", m, s.Gate)
			}
		}
	}
}

// Talos's status of the API server's static pod Ready is no proof: an API
// server that does not answer /readyz fails the gate, and the log says the
// class, never more.
func TestAStaticPodReadyIsNotEnough(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	c.byHost("cp-a").readyzDown = true
	var buf bytes.Buffer
	if g := gateOf(t, c, "cp-a", &buf); g != GateAPIServer {
		t.Errorf("an API server that does not answer: %q, want %s", g, GateAPIServer)
	}
	if !strings.Contains(buf.String(), `"class":"refused"`) {
		t.Errorf("the log does not say the class:\n%s", buf.String())
	}
}

// The static pod's status can still refuse: not Ready fails the gate
// whatever /readyz says.
func TestTheStaticPodStatusCanStillRefuse(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	n := c.byHost("cp-a")
	n.apiNotReady, n.tryUntil = true, c.clock.Now().Add(time.Hour)
	if g := gateOf(t, c, "cp-a", nil); g != GateAPIServer {
		t.Errorf("a pod not Ready: %q", g)
	}
}

// The port is the configuration's; one that cannot be read asks nothing.
func TestTheReadyzPortIsTheConfigurations(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	n := c.byHost("cp-a")
	n.port = 7443
	if g := gateOf(t, c, "cp-a", nil); g != "" || !slices.Contains(c.asks, "readyz "+n.addr+":7443") {
		t.Errorf("port 7443: %q, asked %v", g, c.asks)
	}
	c.asks = nil
	n.portErr = true
	var buf bytes.Buffer
	if g := gateOf(t, c, "cp-a", &buf); g != GateAPIServer || slices.ContainsFunc(c.asks, func(s string) bool { return strings.HasPrefix(s, "readyz ") }) {
		t.Errorf("no port: %q, asked %v", g, c.asks)
	}
	if !strings.Contains(buf.String(), `"class":"`+apigate.ClassPortUnread+`"`) {
		t.Errorf("the log does not say portUnread:\n%s", buf.String())
	}
}

// The token goes to no machine whose Node is not a control plane's: a
// member that says it is a control plane (discovery is each member's own
// word) is not asked when its Node lacks the role, nor when the Node
// cannot be read; the log says notControlPlaneNode.
func TestAMachineWithoutAControlPlaneNodeIsNotAsked(t *testing.T) {
	for name, set := range map[string]func(*fnode){
		"no role":  func(n *fnode) { n.noCPRole = true },
		"not read": func(n *fnode) { n.roleErr = true },
	} {
		c := newCluster(t, "1.14", "cp", "worker")
		set(c.byHost("cp-a"))
		var buf bytes.Buffer
		if g := gateOf(t, c, "cp-a", &buf); g != GateAPIServer {
			t.Errorf("%s: %q", name, g)
		}
		if want := []string{"role " + c.byHost("cp-a").addr}; !slices.Equal(c.asks, want) {
			t.Errorf("%s: asked %v, want %v", name, c.asks, want)
		}
		if !strings.Contains(buf.String(), `"class":"`+apigate.ClassNotControlPlaneNode+`"`) {
			t.Errorf("%s: the log does not say notControlPlaneNode:\n%s", name, buf.String())
		}
	}
}

// One read of /readyz is bounded by ReadyzTimeout, inside the gate's read
// timeout; the default is the upgrade engine's.
func TestTheReadyzReadIsBounded(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	e := c.engineWith(t, &events{}, func(cfg *Config) {
		cfg.ReadyzTimeout = 2 * time.Second
		cfg.ReadTimeout = time.Minute
	})
	tg := target{addr: c.byHost("cp-a").addr, hostname: "cp-a", controlPlane: true}
	if g, _ := e.check(context.Background(), &fake{c: c}, tg, []target{tg}); g != "" {
		t.Fatalf("the gate failed: %s", g)
	}
	if c.readyzLeft <= 0 || c.readyzLeft > 2*time.Second {
		t.Errorf("the read was given %v, want at most 2s", c.readyzLeft)
	}
	if e := c.engine(t, &events{}, nil); e.cfg.ReadyzTimeout != apigate.DefaultTimeout || DefaultReadyzTimeout >= DefaultReadTimeout {
		t.Errorf("the default: %v (read timeout %v)", e.cfg.ReadyzTimeout, DefaultReadTimeout)
	}
}

// The log says a class when it changes, not every read, and says when the
// API server answers again.
func TestTheLogSaysAChangeOnce(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	e := c.engine(t, &events{}, nil)
	var buf bytes.Buffer
	e.cfg.Log = slog.New(slog.NewJSONHandler(&buf, nil))
	tg := target{addr: c.byHost("cp-a").addr, hostname: "cp-a", controlPlane: true}
	c.byHost("cp-a").readyzDown = true
	for range 3 {
		e.check(context.Background(), &fake{c: c}, tg, []target{tg})
	}
	c.byHost("cp-a").readyzDown = false
	e.check(context.Background(), &fake{c: c}, tg, []target{tg})
	if n := strings.Count(buf.String(), "does not answer ready"); n != 1 {
		t.Errorf("said %d times:\n%s", n, buf.String())
	}
	if !strings.Contains(buf.String(), "answers ready again") {
		t.Errorf("the return is not said:\n%s", buf.String())
	}
}

// An API server that goes away under the try while Talos's status of its
// pod stays Ready is not confirmed: the try rolls back, the rollout stops.
func TestAnAPIServerGoneUnderTheTryRollsBack(t *testing.T) {
	c := newCluster(t, "1.14", "cp", "worker")
	c.byHost("cp-a").apiGone = true
	r, _ := run(t, c, "1.14")
	wantOutcome(t, c, r, "cp-a rolledBack gatesFailed", "worker-b skipped halted")
}

// An engine is not made without the read of the API servers or of the
// Nodes' roles.
func TestAnEngineNeedsTheAPIServersRead(t *testing.T) {
	c := &cluster{}
	base := Config{Open: c.open, Events: &events{}, Log: slog.New(slog.DiscardHandler), APIAnswers: c.apiAnswers, APIServer: c, Roles: c}
	if _, err := New(base); err != nil {
		t.Fatalf("the whole config: %v", err)
	}
	noAPI, noRoles := base, base
	noAPI.APIServer, noRoles.Roles = nil, nil
	for name, cfg := range map[string]Config{"no reader": noAPI, "no roles": noRoles} {
		if _, err := New(cfg); err == nil {
			t.Errorf("%s: an engine was made", name)
		}
	}
}
