package apply

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/agent/observe"
)

// TestATakeoverOfABoundRequestJudgesItsOwnChangeAsUnbound holds that the
// binding to the values compared does not change what a takeover finds: a
// machine the earlier session changed no longer holds them, and holds the
// request's change. A bound request ends as the same unbound one does.
func TestATakeoverOfABoundRequestJudgesItsOwnChangeAsUnbound(t *testing.T) {
	run := func(t *testing.T, at int, bound, keptRes, lag bool) []string {
		t.Helper()
		c := newCluster(t, "1.13", "worker", "worker")
		key, err := theKey()
		if err != nil {
			t.Fatal(err)
		}
		var values map[string]string
		if bound {
			values = c.sysctlValues(t)
		}
		withKey := func(cfg *Config) {
			long(cfg)
			cfg.Key = func(context.Context) (*observe.Key, error) { return key, nil }
		}
		ctx, cancel := context.WithCancelCause(context.Background())
		defer cancel(nil)
		c.abandon, c.cancelAt = cancel, at
		r := c.engineWith(t, &events{}, withKey).rollout(ctx, parts(t, "1.13", sysctl), nil, Batch{Acknowledged: livelist.Words, Values: values}, nil)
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
		r = c.engineWith(t, &events{}, withKey).rollout(context.Background(), parts(t, "1.13", sysctl), nil, Batch{Acknowledged: livelist.Words, Values: values, Last: last}, nil)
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
				if strings.Contains(m, string(ReasonChangedCompared)) {
					t.Fatalf("a machine the request changed was refused as changed since compared: %v", bound)
				}
			}
		})
	}
}
