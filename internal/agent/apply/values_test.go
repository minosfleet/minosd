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
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// valuesCluster is a cluster of one control plane and two workers whose
// sysctl is 4096, and an intent of the form that sets it to 1024 on the
// workers.
func valuesCluster(t *testing.T, form string) (*cluster, linkclient.Intent, []compare.Part) {
	t.Helper()
	c := newCluster(t, "1.14", "cp", "worker", "worker")
	cpRaw, wRaw := settingsMachines(t, "1.14", settingsOwner["1.14"], settingsOwner["1.14"])
	for _, n := range c.nodes {
		raw := wRaw
		if n.cp {
			raw = cpRaw
		}
		n.active, n.stored = raw, raw
	}
	const was, is = "net.core.somaxconn: \"4096\"", "net.core.somaxconn: \"1024\""
	in := linkclient.Intent{Version: 3, Digest: "sha256:" + strings.Repeat("0", 64)}
	worker := func(text string) linkclient.Layer {
		return linkclient.Layer{ID: "workers", Rank: linkclient.RankRole, Role: "worker", Patches: text}
	}
	read := compare.Parts
	switch form {
	case "patches":
		in.Layers = []linkclient.Layer{worker(sysctl)}
	case "whole":
		text, _, err := intent.ReadWhole(wRaw)
		if err != nil {
			t.Fatal(err)
		}
		in.Whole, in.Layers, read = true, []linkclient.Layer{worker(replaceOnce(t, text, was, is))}, compare.WholeParts
	case "settings":
		in.Settings, in.Contract, read = true, "1.14", compare.SettingsParts
		in.Layers = []linkclient.Layer{
			{ID: "cps", Rank: linkclient.RankRole, Role: "controlplane", Patches: importedSettings(t, "1.14", cpRaw, cpRaw)},
			worker(replaceOnce(t, importedSettings(t, "1.14", cpRaw, wRaw), was, is))}
	}
	parts, err := read(in)
	if err != nil {
		t.Fatal(err)
	}
	return c, in, parts
}

// compared is what a request is bound to by the workers' comparison, as the
// agent's own pass sends it and the hub gives it back.
func (c *cluster) compared(t *testing.T, in linkclient.Intent, key *observe.Key) Batch {
	t.Helper()
	p := &compare.Pass{Log: slog.New(slog.NewTextHandler(io.Discard, nil)), NamesExtra: true,
		Open: func(ctx context.Context) (observe.TalosReader, error) { return c.open(ctx) },
		Key:  func(context.Context) (*observe.Key, error) { return key, nil }}
	b := Batch{Acknowledged: livelist.Words, Shown: map[string]string{}, Values: map[string]string{}}
	workers := []string{c.byHost("worker-b").addr, c.byHost("worker-c").addr}
	for _, r := range p.CompareAmong(context.Background(), in, workers, c.order) {
		if r.NotCompared || !intent.ReadDigestForm.MatchString(r.Values) {
			t.Fatalf("the comparison of %s: not compared %v, values %q", r.Machine, r.NotCompared, r.Values)
		}
		var named []intent.Shown
		for _, d := range r.Paths {
			st := map[linkclient.PathState]string{linkclient.Differs: "differs", linkclient.Absent: "absent", linkclient.Extra: "extra"}[d.State]
			if st != "" {
				named = append(named, intent.Shown{Document: d.Document, Path: d.Path, State: st, Layer: d.Layer})
			}
		}
		b.Shown[r.Machine], b.Values[r.Machine] = intent.ShownDigest(named), r.Values
	}
	return b
}

func (n *fnode) byHand(t *testing.T, value string) {
	t.Helper()
	raw := patched(t, n.stored, "machine:\n  sysctls:\n    net.core.somaxconn: \""+value+"\"\n")
	n.active, n.stored = raw, raw
}

// A value changed by hand after the comparison a request was judged on is
// not overwritten, in every form, also at a path that differed already: not
// when it changed while the machine waited its turn, not when it changed
// before the rollout began. A request that came without the digest of the
// values (a hub or an agent before it) is held to what the machines held
// when it was planned.
func TestAValueChangedAfterTheComparisonIsNotOverwritten(t *testing.T) {
	t.Parallel()
	for _, form := range []string{"patches", "whole", "settings"} {
		for _, digest := range []bool{true, false} {
			t.Run(form+map[bool]string{true: "", false: ", no digest"}[digest], func(t *testing.T) {
				t.Parallel()
				c, in, parts := valuesCluster(t, form)
				key, err := observe.NewKey()
				if err != nil {
					t.Fatal(err)
				}
				b := c.compared(t, in, key)
				if !digest {
					b.Values = nil
				}
				e := c.engineWith(t, &events{}, func(cfg *Config) {
					long(cfg)
					cfg.Key = func(context.Context) (*observe.Key, error) { return key, nil }
				})
				last := c.byHost("worker-c")
				turn := 0
				r := e.RunBatched(context.Background(), parts, nil, b, func(context.Context) error {
					if turn++; c.byHost("worker-b").stored != nil && bytes.Contains(c.byHost("worker-b").stored, []byte("1024")) {
						last.byHand(t, "2048")
					}
					return nil
				})
				if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-b"}) {
					t.Fatalf("confirmed: %v; the rollout: %v", got, outcome(c, r))
				}
				if got := hosts(c, r, Refused, ReasonChangedCompared); !slices.Equal(got, []string{"worker-c"}) || !bytes.Contains(last.stored, []byte("2048")) {
					t.Fatalf("a value changed while its machine waited (%d turns): the rollout %v; kept: %v", turn, outcome(c, r), bytes.Contains(last.stored, []byte("2048")))
				}
				if !digest {
					return
				}
				// Changed before the rollout began: refused as it is planned.
				last.byHand(t, "4096")
				b = c.compared(t, in, key)
				last.byHand(t, "8192")
				r = e.RunBatched(context.Background(), parts, nil, b, nil)
				if got := hosts(c, r, Refused, ReasonChangedCompared); !slices.Equal(got, []string{"worker-c"}) || !bytes.Contains(last.stored, []byte("8192")) {
					t.Fatalf("a value changed before the rollout: %v", outcome(c, r))
				}
				// Compared again, it is applied.
				r = e.RunBatched(context.Background(), parts, nil, c.compared(t, in, key), nil)
				if got := hosts(c, r, Confirmed, ""); !slices.Equal(got, []string{"worker-c"}) {
					t.Fatalf("compared again: %v", outcome(c, r))
				}
			})
		}
	}
}

// The digest is the cluster's own: one made with another key, or checked
// without one, holds nothing, and the machine is not changed.
func TestValuesUnderAnotherKeyHoldNoMachine(t *testing.T) {
	t.Parallel()
	c, in, parts := valuesCluster(t, "patches")
	key, _ := observe.NewKey()
	other, _ := observe.NewKey()
	b := c.compared(t, in, key)
	for name, k := range map[string]func(context.Context) (*observe.Key, error){
		"another key": func(context.Context) (*observe.Key, error) { return other, nil },
		"no key":      nil,
	} {
		e := c.engineWith(t, &events{}, func(cfg *Config) { long(cfg); cfg.Key = k })
		r := e.RunBatched(context.Background(), parts, nil, b, nil)
		if got := hosts(c, r, Refused, ReasonChangedCompared); !slices.Equal(got, []string{"worker-b"}) || len(hosts(c, r, Confirmed, "")) > 0 {
			t.Errorf("%s: %v", name, outcome(c, r))
		}
	}
}
