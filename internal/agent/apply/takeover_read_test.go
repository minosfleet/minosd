package apply

import (
	"context"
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

// TestATakeoverOfABoundRequestJudgesItsOwnChangeAsUnbound holds that the
// binding to a read does not change what a takeover finds: a machine the
// earlier session changed no longer reads as it was read, and still holds
// the request's change. A bound request ends as the same unbound one does.
func TestATakeoverOfABoundRequestJudgesItsOwnChangeAsUnbound(t *testing.T) {
	run := func(t *testing.T, at int, bound, keptRes, lag bool) []string {
		t.Helper()
		c := newCluster(t, "1.13", "worker", "worker")
		worker := c.byHost("worker-a")
		text, _, err := intent.ReadWhole(worker.stored)
		if err != nil {
			t.Fatal(err)
		}
		edited := strings.Replace(text, "machine:\n", "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n", 1)
		in := linkclient.Intent{Whole: true, Version: 3, Digest: "sha256:" + strings.Repeat("0", 64),
			Layers: []linkclient.Layer{{ID: "workers", Rank: linkclient.RankRole, Role: "worker", Patches: edited}}}
		parts, err := compare.WholeParts(in)
		if err != nil {
			t.Fatal(err)
		}
		key, _ := observe.NewKey()
		shown, reads := map[string]string{}, map[string]string{}
		for _, h := range []string{"worker-a", "worker-b"} {
			n := c.byHost(h)
			shown[n.addr] = shownDigest(t, parts, n.addr, false, n.stored)
			read, _, err := intent.ReadWhole(n.stored)
			if err != nil {
				t.Fatal(err)
			}
			reads[n.addr] = compare.ReadDigest(key, n.addr, read)
		}
		if !bound {
			reads = nil
		}
		withKey := func(cfg *Config) {
			long(cfg)
			cfg.Key = func(context.Context) (*observe.Key, error) { return key, nil }
		}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		c.abandon, c.cancelAt = cancel, at
		r := c.engineWith(t, &events{}, withKey).RunBatched(ctx, parts, nil, Batch{Acknowledged: livelist.Words, Shown: shown, Reads: reads}, nil)
		c.abandon, c.cancelAt = nil, 0
		if !keptRes && at == 1 {
			// The run taken over was of an agent that did not keep what the
			// machine ran before its first try after a boot.
			c.byHost("worker-a").keptRes = false
		}
		last := make([]MachineResult, 0, len(r.Machines))
		for _, m := range r.Machines {
			if m.State == Failed && m.Reason == ReasonCanceled {
				m.State, m.Reason, m.Ended = Applying, "", time.Time{}
			}
			if lag && m.State == Confirmed {
				// The hub's last report lagged behind the keep: it still
				// says applying.
				m.State, m.Reason, m.Ended = Applying, "", time.Time{}
			}
			if m.State == Skipped {
				m.State, m.Reason, m.Steps = Pending, "", nil
			}
			last = append(last, m)
		}
		r = c.engineWith(t, &events{}, withKey).RunBatched(context.Background(), parts, nil, Batch{Acknowledged: livelist.Words, Shown: shown, Reads: reads, Last: last}, nil)
		return outcome(c, r)
	}
	for _, tc := range []struct {
		name    string
		at      int
		keptRes bool
		lag     bool
	}{
		{"the change kept before the session ended", 2, false, false},
		{"the change kept, the last report still applying", 2, false, true},
		{"the change kept, the last report still applying, a kept resource", 2, true, true},
		{"a pending try, no kept resource", 1, false, false},
		{"a pending try, a kept resource", 1, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			unbound, bound := run(t, tc.at, false, tc.keptRes, tc.lag), run(t, tc.at, true, tc.keptRes, tc.lag)
			if !slices.Equal(bound, unbound) {
				t.Fatalf("a bound request taken over ends %v, the same request unbound %v", bound, unbound)
			}
			for _, m := range bound {
				if strings.Contains(m, string(ReasonChangedShown)) {
					t.Fatalf("a machine the request changed was refused as changed since shown: %v", bound)
				}
			}
		})
	}
}
