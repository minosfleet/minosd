package apply

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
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
	// The refusal loses nothing: the comparison after it names the change,
	// and the next request is asked about it by the hub.
	if got, _ := changedOf(t, p, c, other(in, "2048")); len(got) != 1 {
		t.Errorf("the comparison after the refusal: changed on the machine: %v", got)
	}
	compared()
	for _, v := range []string{"2048", "3072"} { // the second with no comparison after the first
		r = run(other(in, v))
		if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-c"}) || !bytes.Contains(w.stored, []byte(v)) {
			t.Fatalf("to %s: %v", v, outcome(c, r))
		}
	}
}

// A machine changed while it waited its turn is refused with nothing
// written, and what is remembered of it stands: the next comparison names
// the change.
func TestAMachineRefusedInItsTurnIsStillRemembered(t *testing.T) {
	t.Parallel()
	c, in, _ := valuesCluster(t, "patches")
	b, w := c.byHost("worker-b"), c.byHost("worker-c")
	m := &compare.Memory{}
	p := &compare.Pass{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Memory: m,
		Open: func(ctx context.Context) (observe.TalosReader, error) { return c.open(ctx) }}
	changedOf(t, p, c, in)
	m.Taken(w.addr)
	parts, err := compare.Parts(other(in, "2048"))
	if err != nil {
		t.Fatal(err)
	}
	e := c.engineWith(t, &events{}, func(cfg *Config) { long(cfg); cfg.Memory = m })
	r := e.RunBatched(context.Background(), parts, []string{b.addr, w.addr}, Batch{Acknowledged: livelist.Words}, func(context.Context) error {
		if bytes.Contains(b.stored, []byte("2048")) {
			w.byHand(t, "9000")
		}
		return nil
	})
	if got := hosts(c, r, Refused, ReasonChangedCompared); !slices.Equal(got, []string{"worker-c"}) || !slices.Equal(hosts(c, r, Confirmed, ""), []string{"worker-b"}) {
		t.Fatalf("%v", outcome(c, r))
	}
	if got, _ := changedOf(t, p, c, other(in, "2048")); len(got) != 1 {
		t.Errorf("the comparison after the refusal: changed on the machine: %v", got)
	}
}

// A comparison that was running when an apply began can read a machine under
// its try, and Talos may take the try back afterwards. What it read is not
// remembered past the machine's step, or the owner would be asked about a
// change nobody made.
func TestATryTakenBackIsNoChangeMadeOnTheMachine(t *testing.T) {
	t.Parallel()
	c, in, _ := valuesCluster(t, "patches")
	w := c.byHost("worker-c")
	w.sickAfterTry = true
	m := &compare.Memory{}
	p := &compare.Pass{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Memory: m,
		Open: func(ctx context.Context) (observe.TalosReader, error) { return c.open(ctx) }}
	under := 0
	changedOf(t, p, c, in)
	m.Taken(w.addr)
	e := c.engineWith(t, &events{}, func(cfg *Config) {
		cfg.Memory = m
		cfg.Sleep = func(ctx context.Context, d time.Duration) error {
			if raw := readOf(t, c, w.addr); under == 0 && bytes.Contains(raw, []byte("1024")) {
				under++
				// A version saved meanwhile: what the try wrote is the agent's.
				if got, _ := changedOf(t, p, c, other(in, "2048")); len(got) > 0 {
					t.Errorf("what the try wrote is said to be a change made on the machine: %v", got)
				}
				m.Taken(w.addr)
			}
			return c.clock.Sleep(ctx, d)
		}
	})
	parts, err := compare.Parts(in)
	if err != nil {
		t.Fatal(err)
	}
	r := e.RunBatched(context.Background(), parts, []string{w.addr}, Batch{Acknowledged: livelist.Words}, nil)
	if got := hosts(c, r, RolledBack, ReasonGates); !slices.Equal(got, []string{"worker-c"}) || under != 1 {
		t.Fatalf("%v; compared under the try %d times", outcome(c, r), under)
	}
	if got, _ := changedOf(t, p, c, other(in, "2048")); len(got) > 0 {
		t.Errorf("the try taken back is said to be a change made on the machine: %v", got)
	}
}

func readOf(t *testing.T, c *cluster, addr string) []byte {
	t.Helper()
	r, err := c.open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = r.Close() }()
	raw, err := r.MachineConfig(context.Background(), addr)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// A machine taken over under another agent's try can have been compared
// under it before the takeover. However the takeover ends, refused
// included, what Talos took back is no change made on the machine.
func TestATakenOverMachineIsForgottenHoweverItEnds(t *testing.T) {
	c := newCluster(t, "1.13", "worker")
	addr := c.byHost("worker-a").addr
	_, last := abandonedAt(t, c, 1)
	c.byHost("worker-a").keptRes = false // an agent before keepRunning, after a boot
	m := &compare.Memory{}
	p := &compare.Pass{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Memory: m,
		Open: func(ctx context.Context) (observe.TalosReader, error) { return c.open(ctx) }}
	in := linkclient.Intent{Patches: sysctl, Version: 1, Digest: intent.Digest(sysctl)}
	if r := p.Compare(context.Background(), in, []string{addr}); len(r) != 1 || r[0].NotCompared || r[0].Paths[0].State != linkclient.Matches {
		t.Fatalf("under the try: %+v", r)
	}
	m.Taken(addr)
	c.clock.Sleep(context.Background(), 2*time.Hour) //nolint:errcheck // the test's clock
	e := c.engineWith(t, &events{}, func(cfg *Config) { long(cfg); cfg.Memory, cfg.Key = m, hubKey })
	r := e.RunBatched(context.Background(), []compare.Part{{Leaves: leaves(t, sysctl)}}, nil, Batch{Last: last, Values: c.sysctlValues(t)}, nil)
	wantOutcome(t, c, r, "worker-a rolledBack tryPending")
	again := p.Compare(context.Background(), in, []string{addr})
	if len(again) != 1 || again[0].NotCompared || again[0].Paths[0].State == linkclient.Matches || again[0].Paths[0].Changed {
		t.Errorf("after the try went back: %+v", again)
	}
}
