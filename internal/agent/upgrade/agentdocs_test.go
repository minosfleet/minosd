package upgrade

import (
	"context"
	"strings"
	"testing"
)

// leftOutConfigs is a Talos API whose reads of node's configuration, the
// one it runs or the one it keeps, say that the machine holds documents of
// the agent's names (ErrLeftOut, with the owner's part), counting the
// reads.
type leftOutConfigs struct {
	fc
	node   string
	stored bool
	reads  *int
}

func (l leftOutConfigs) Active(ctx context.Context, node string) ([]byte, error) {
	raw, err := l.fc.Active(ctx, node)
	if node == l.node && !l.stored && err == nil {
		*l.reads++
		return raw, ErrLeftOut
	}
	return raw, err
}

func (l leftOutConfigs) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	raw, found, err := l.fc.Stored(ctx, node)
	if node == l.node && l.stored && err == nil && found {
		*l.reads++
		return raw, found, ErrLeftOut
	}
	return raw, found, err
}

// A Kubernetes upgrade refuses a machine that holds documents of the
// agent's names, in what it runs or in what it keeps: a change built on
// the owner's part and sent whole would remove them, so it would change
// more than the one image field (imageNotBuilt). Nothing is tried, pulled
// or kept, and the read is not waited on again.
func TestAKubernetesUpgradeRefusesAMachineWithTheAgentsDocuments(t *testing.T) {
	for name, stored := range map[string]bool{"run": false, "kept": true} {
		t.Run(name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			reads := 0
			e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.OpenConfigs = func(context.Context) (Configs, error) {
					return leftOutConfigs{fc{c}, "10.0.1.10", stored, &reads}, nil
				}
			})
			began := c.now()
			rep := e.Run(context.Background(), kreq(k8sTo), Control{})
			if rep.End != EndRefused || rep.Refused != ReasonImageNotBuilt {
				t.Fatalf("end %q refused %q, want %q %q; %v", rep.End, rep.Refused, EndRefused, ReasonImageNotBuilt, states(rep))
			}
			if len(c.tries()) != 0 || len(c.written("pull")) != 0 || len(c.written("pullcri")) != 0 || len(c.written("keep")) != 0 {
				t.Errorf("a machine changed: %v", c.writes)
			}
			if reads == 0 {
				t.Error("the machine's configuration was not read: the test proves nothing")
			}
			if waited := c.now().Sub(began); waited >= DefaultReadRetry/2 {
				t.Errorf("the refusal waited %s: a machine with the agent's documents was read again as a failed read", waited)
			}
		})
	}
}

// leftOn is a Talos API that says of node's reads what the agent's says of
// a machine that holds documents of the agent's names: the owner's part,
// with ErrLeftOut.
type leftOn struct {
	Configs
	node  string
	reads *int
}

func (l leftOn) Active(ctx context.Context, node string) ([]byte, error) {
	raw, err := l.Configs.Active(ctx, node)
	if node == l.node && err == nil {
		*l.reads++
		return raw, ErrLeftOut
	}
	return raw, err
}

func (l leftOn) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	raw, found, err := l.Configs.Stored(ctx, node)
	if node == l.node && err == nil && found {
		*l.reads++
		return raw, found, ErrLeftOut
	}
	return raw, found, err
}

// A Talos upgrade sends no configuration: a machine that holds documents of
// the agent's names is upgraded as any other, its owner's part checked as
// the installer would; one whose owner's part the installer refuses still
// stops the request first.
func TestATalosUpgradeGoesOnOverTheAgentsDocuments(t *testing.T) {
	for _, k := range []struct {
		name string
		raw  []byte
		why  Reason
	}{
		{"the owner's part passes", nil, ""},
		{"the owner's part is refused", conflicting(), ReasonKernelArgs},
	} {
		t.Run(k.name, func(t *testing.T) {
			c := newCluster(1, 2)
			if k.raw != nil {
				c.m("10.0.1.11").raw = k.raw
			}
			reads := 0
			e := engine(t, c, "10.0.0.10", func(cfg *Config) {
				cfg.OpenConfigs = func(context.Context) (Configs, error) { return leftOn{tc{fc{c}}, "10.0.1.11", &reads}, nil }
			})
			rep := e.Run(context.Background(), req(), Control{})
			if reads == 0 {
				t.Fatal("the machine's configuration was not read: the test proves nothing")
			}
			if k.why != "" {
				if rep.End != EndRefused || rep.Refused != k.why || len(c.writes) != 0 {
					t.Errorf("ended %q (%q), wrote %v; want refused %q, nothing written", rep.End, rep.Refused, c.writes, k.why)
				}
				return
			}
			if got := states(rep); rep.End != "" || got["10.0.1.11"] != "done/" {
				t.Errorf("ended %q (%q): %v", rep.End, rep.Refused, got)
			}
		})
	}
}

// A Kubernetes upgrade of the workers reads a control plane it leaves out,
// already at the target, only to see that it is: such a control plane that
// holds documents of the agent's names (every one on Talos 1.15) lets the
// workers be upgraded, and nothing is tried on it.
func TestAKubernetesUpgradeOfWorkersGoesOnOverAControlPlaneWithTheAgentsDocuments(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	setK8s(c, "10.0.0.10", k8sTo)
	reads := 0
	e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return leftOn{fc{c}, "10.0.0.10", &reads}, nil }
	})
	r := kreq(k8sTo)
	r.Machines = []string{"10.0.1.10"}
	rep := e.Run(context.Background(), r, Control{})
	if reads == 0 {
		t.Fatal("the control plane's configuration was not read: the test proves nothing")
	}
	if got := states(rep); rep.End != "" || got["10.0.1.10"] != "done/" || got["10.0.0.10"] != "notChosen/" {
		t.Errorf("ended %q (%q): %v", rep.End, rep.Refused, got)
	}
	for _, try := range c.tries() {
		if strings.HasPrefix(try, "10.0.0.10 ") {
			t.Errorf("the control plane left out was tried: %v", c.tries())
		}
	}
	if len(c.tries()) == 0 {
		t.Error("the worker was not tried")
	}
}
