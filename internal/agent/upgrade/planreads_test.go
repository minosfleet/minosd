package upgrade

import (
	"context"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// missing is a fake Talos API and a fake registry whose reads of one kind
// fail so many times.
type missing struct {
	ft
	fr
	kind string
	left *int
}

func (m missing) miss(kind string) bool {
	if m.kind != kind || *m.left == 0 {
		return false
	}
	*m.left--
	return true
}

func (m missing) Version(ctx context.Context, node string) (observe.Version, error) {
	if m.miss("version") {
		return observe.Version{}, errFake
	}
	return m.ft.Version(ctx, node)
}

func (m missing) KubeletImage(ctx context.Context, node string) (string, error) {
	if m.miss("kubelet") {
		return "", errFake
	}
	return m.ft.KubeletImage(ctx, node)
}

func (m missing) StaticPodStatuses(ctx context.Context, node string) ([]observe.StaticPodStatus, error) {
	if m.miss("static pods") {
		return nil, errFake
	}
	return m.ft.StaticPodStatuses(ctx, node)
}

func (m missing) Source(ctx context.Context, node, version string) (Source, error) {
	if m.miss("source") {
		return Source{}, errFake
	}
	return m.ft.Source(ctx, node, version)
}

func (m missing) Schematic(ctx context.Context, id string) ([]byte, error) {
	if m.miss("schematic") || id != other && m.miss("own schematic") {
		return nil, ErrRegistryUnreachable
	}
	return m.fr.Schematic(ctx, id)
}

func (m missing) Resolve(ctx context.Context, repo, tag string) (string, error) {
	if m.miss("installer") {
		return "", ErrRegistryUnreachable
	}
	return m.fr.Resolve(ctx, repo, tag)
}

func (m missing) Bundles(ctx context.Context, repo, d string, n int) ([][]byte, error) {
	if m.miss("signature") {
		return nil, ErrRegistryUnreachable
	}
	return m.fr.Bundles(ctx, repo, d, n)
}

// missingConfigs is the fake configurations with the same misses.
type missingConfigs struct {
	tc
	m missing
}

func (c missingConfigs) Active(ctx context.Context, node string) ([]byte, error) {
	if c.m.miss("configuration") {
		return nil, errFake
	}
	return c.tc.Active(ctx, node)
}

// A read of the plan that Talos or the factory missed once is made again;
// one missed all through ReadRetry refuses the request, and nothing changes.
// A call-off ends the wait as canceled.
func TestThePlansReadsAreMadeAgain(t *testing.T) {
	for kind, why := range map[string]Reason{
		"version": ReasonUnreachable, "kubelet": ReasonK8sUnknown, "static pods": ReasonK8sUnknown,
		"source": ReasonUnreachable, "schematic": ReasonRegistry, "own schematic": ReasonRegistry,
		"configuration": ReasonConfigUnread, "installer": ReasonRegistry, "signature": ReasonRegistry,
	} {
		run := func(misses int, sleep func(cancel func())) (*cluster, Report, int) {
			c := newCluster(1, 1)
			left := misses
			m := missing{ft: ft{c}, fr: fr{c}, kind: kind, left: &left}
			r := req()
			switch kind {
			case "schematic":
				r.Schematic = c.m("10.0.1.10").src.Schematic
			case "own schematic":
				// The named one takes the place of the machines' own.
				r.Schematic, r.SchematicOverride = other, true
				for _, m := range c.machines {
					m.src.Schematic = empty
				}
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			rep := engine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.Open = func(context.Context) (Talos, error) { return m, nil }
				cfg.Registry = m
				cfg.OpenConfigs = func(context.Context) (Configs, error) { return missingConfigs{tc{fc{c}}, m}, nil }
				if kind == "own schematic" {
					cfg.Verifier = namedVerifier{c, other, new([]string)}
				}
				if sleep != nil {
					cfg.Sleep = func(ctx context.Context, d time.Duration) error { sleep(cancel); return c.sleep(ctx, d) }
				}
			}).Run(ctx, r, Control{})
			return c, rep, misses - left
		}
		if c, rep, missed := run(1, nil); rep.End != "" || missed != 1 || len(c.written("reboot")) != 2 {
			t.Errorf("%s missed once: ended %q (%q), rebooted %v", kind, rep.End, rep.Refused, c.written("reboot"))
		}
		if c, rep, missed := run(1<<20, nil); rep.End != EndRefused || rep.Refused != why || len(c.writes) != 0 || missed > int(DefaultReadRetry/DefaultPoll)+1 {
			t.Errorf("%s never read: ended %q (%q) after %d reads, wrote %v", kind, rep.End, rep.Refused, missed, c.writes)
		}
		if c, rep, missed := run(1<<20, func(cancel func()) { cancel() }); rep.End != EndCanceled || len(c.writes) != 0 || missed != 1 {
			t.Errorf("%s, called off while it is read again: ended %q (%q) after %d reads, wrote %v", kind, rep.End, rep.Refused, missed, c.writes)
		}
	}
}

// What the machine or the factory does say is never asked again: a refusal
// comes at once.
func TestAnAnswerIsNotAskedAgain(t *testing.T) {
	for name, set := range map[string]func(c *cluster){
		"no installer":      func(c *cluster) { c.notFound = true },
		"no signature":      func(c *cluster) { c.noSig = true },
		"a refused signer":  func(c *cluster) { c.refuse = "signerNotFactory" },
		"another factory":   func(c *cluster) { c.m("10.0.1.10").src.Factory = "https://factory.example.test" },
		"a kubelet too old": func(c *cluster) { c.m("10.0.1.10").kubelet = "ghcr.io/siderolabs/kubelet:v1.31.4" },
	} {
		c := newCluster(1, 1)
		set(c)
		began := c.now()
		rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{})
		if rep.Refused == "" || !c.now().Equal(began) || len(c.writes) != 0 {
			t.Errorf("%s: refused %q after %s, wrote %v", name, rep.Refused, c.now().Sub(began), c.writes)
		}
	}
}
