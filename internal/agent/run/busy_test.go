package run

import (
	"context"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// After a Busy answer the agent asks again within 10 seconds, however many
// Busy answers came before: a pod that took the Lease from one that stopped
// hard gets its session within 10 seconds of the old session's end.
func TestBusyWaitsAtMostTenSeconds(t *testing.T) {
	a, err := New(Config{
		Link:          &scripted{},
		Collect:       func(context.Context) (observe.Snapshot, error) { return observe.Snapshot{}, nil },
		KeyGeneration: func(context.Context) (string, error) { return "k1", nil },
		JoinTokenFile: filepath.Join(t.TempDir(), "token"),
		Log:           slog.New(slog.DiscardHandler),
	})
	if err != nil {
		t.Fatal(err)
	}
	if a.cfg.BusyMin != 5*time.Second || a.cfg.BusyMax != 10*time.Second {
		t.Fatalf("the waits after Busy are %v to %v, want 5s to 10s", a.cfg.BusyMin, a.cfg.BusyMax)
	}
	var busy, longest time.Duration
	for range 20 {
		busy = grow(busy, a.cfg.BusyMin, a.cfg.BusyMax)
		longest = max(longest, jitter(busy))
	}
	if longest > 10*time.Second {
		t.Errorf("a wait after Busy of %v", longest)
	}
}
