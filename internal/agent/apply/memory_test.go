package apply

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// changedOf are the paths a comparison of worker-c says were changed on it.
func changedOf(t *testing.T, p *compare.Pass, c *cluster, in linkclient.Intent) (paths []string, differ int) {
	t.Helper()
	addr := c.byHost("worker-c").addr
	rs := p.CompareAmong(context.Background(), in, []string{addr}, c.order)
	if len(rs) != 1 || rs[0].NotCompared {
		t.Fatalf("the comparison: %+v", rs)
	}
	for _, r := range rs[0].Paths {
		if r.State != linkclient.Matches {
			differ++
		}
		if r.Changed {
			paths = append(paths, r.Path)
		}
	}
	return paths, differ
}

// during is a reader with something that happens as a configuration is read.
type during struct {
	observe.TalosReader
	then func()
}

func (d during) MachineConfig(ctx context.Context, n string) ([]byte, error) {
	raw, err := d.TalosReader.MachineConfig(ctx, n)
	d.then()
	return raw, err
}

// other is the intent with another value of the sysctl: a new version.
func other(in linkclient.Intent, value string) linkclient.Intent {
	in.Version++
	in.Layers = slices.Clone(in.Layers)
	l := &in.Layers[len(in.Layers)-1]
	l.Patches = strings.Replace(l.Patches, "1024", value, 1)
	return in
}

// A comparison with a new version says which of its differences the machine
// made since the last one the hub took, in every form: those are asked
// about, the save's are not.
func TestAComparisonOfANewVersionTellsAChangeMadeOnTheMachine(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"patches", "whole", "settings"} {
		t.Run(form, func(t *testing.T) {
			t.Parallel()
			c, in, _ := valuesCluster(t, form)
			w := c.byHost("worker-c")
			m := &compare.Memory{}
			p := &compare.Pass{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), NamesExtra: true, Memory: m,
				Open: func(ctx context.Context) (observe.TalosReader, error) { return c.open(ctx) }}
			says := func(what string, in linkclient.Intent, want bool) {
				t.Helper()
				got, differ := changedOf(t, p, c, in)
				if differ == 0 {
					t.Fatalf("%s: nothing differs", what)
				}
				if (len(got) == 1 && strings.Contains(got[0], "somaxconn")) != want || (len(got) > 0) != want {
					t.Errorf("%s: changed on the machine: %v, want %v", what, got, want)
				}
			}
			w.byHand(t, "1024") // what the version gives
			says("nothing remembered", other(in, "1"), false)
			if _, differ := changedOf(t, p, c, in); differ != 0 {
				t.Fatal("the machine does not match the version")
			}
			m.Taken(w.addr)

			says("a save alone", other(in, "2048"), false)
			w.byHand(t, "4096")
			says("changed by hand, then a save", other(in, "2048"), true)
			// That comparison was not taken: the intent changed again.
			says("its report not taken, a second save", other(in, "3072"), true)
			m.Taken(w.addr)
			says("told once, a save after it", other(in, "512"), false)

			w.byHand(t, "8192")
			m.Forget(w.addr)
			says("forgotten: an apply wrote to it", other(in, "2048"), false)
			m.Taken(w.addr)

			// An apply began to write while a comparison read the machine:
			// that read is of before it, and is not remembered.
			p.Open = func(ctx context.Context) (observe.TalosReader, error) {
				r, err := c.open(ctx)
				return during{r, func() { m.Forget(w.addr) }}, err
			}
			says("an apply during the read", in, false)
			m.Taken(w.addr)
			p.Open = func(ctx context.Context) (observe.TalosReader, error) { return c.open(ctx) }
			w.byHand(t, "4096")
			says("after it", other(in, "2048"), false)
			m.Taken(w.addr)

			w.byHand(t, "1")
			m.Clear()
			says("another session", other(in, "2048"), false)
		})
	}
}

// A request of a version nobody compared yet, which only an intent of
// patches allows: a value changed since the last comparison was asked about
// by nobody and is not overwritten. An apply writes, and the machine is
// forgotten: its own value is not taken for a hand change.
func TestARequestBeforeItsComparisonKeepsAChangeMadeOnTheMachine(t *testing.T) {
	t.Parallel()
	c, in, _ := valuesCluster(t, "patches")
	w := c.byHost("worker-c")
	m := &compare.Memory{}
	p := &compare.Pass{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Memory: m,
		Open: func(ctx context.Context) (observe.TalosReader, error) { return c.open(ctx) }}
	compared := func() {
		t.Helper()
		changedOf(t, p, c, in)
		m.Taken(w.addr)
	}
	e := c.engineWith(t, &events{}, func(cfg *Config) { long(cfg); cfg.Memory = m })
	run := func(in linkclient.Intent) Report {
		t.Helper()
		parts, err := compare.Parts(in)
		if err != nil {
			t.Fatal(err)
		}
		return e.RunBatched(context.Background(), parts, []string{w.addr}, Batch{Acknowledged: livelist.Words}, nil)
	}
	compared()
	w.byHand(t, "9000")
	r := run(other(in, "2048"))
	if got := hosts(c, r, Refused, ReasonChangedCompared); !slices.Equal(got, []string{"worker-c"}) || !bytes.Contains(w.stored, []byte("9000")) {
		t.Fatalf("changed by hand, saved, applied at once: %v", outcome(c, r))
	}
	compared()
	for _, v := range []string{"2048", "3072"} { // the second with no comparison after the first
		r = run(other(in, v))
		if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-c"}) || !bytes.Contains(w.stored, []byte(v)) {
			t.Fatalf("to %s: %v", v, outcome(c, r))
		}
	}
}
