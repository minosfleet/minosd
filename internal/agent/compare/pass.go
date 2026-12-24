package compare

import (
	"context"
	"log/slog"
	"sync"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// Pass compares the machines of a cluster with an intent: it reads each
// machine's version and configuration through the Talos API, and nothing
// else. TalosReader has no call that writes.
type Pass struct {
	// Open returns a reader for one pass, as the collector's does.
	Open func(ctx context.Context) (observe.TalosReader, error)
	// MachineTimeout bounds the reads of one machine; zero means
	// observe.DefaultMachineTimeout.
	MachineTimeout time.Duration
	Log            *slog.Logger
	// NamesExtra says that a comparison names the paths
	// only a machine holds: only where the owner allows config imports.
	NamesExtra bool
	// Key returns the cluster's digest key: a config import sends with
	// each machine's read its keyed digest (ReadDigest), a comparison one
	// of the values at the paths it names (ValuesDigest). Nil, or an
	// error: they go without one, and no request can be bound to it.
	Key func(ctx context.Context) (*observe.Key, error)
	// Memory, when set, is what the machines held at the last comparisons
	// the hub took: a path that does not match is marked where the machine
	// held another value then.
	Memory *Memory

	// said is what the log last said of a machine the settings' merge
	// refuses (its intent's digest and paths), so that a pass says it
	// once, not on every pass.
	saidMu sync.Mutex
	said   map[string]string
}

// Compare compares each machine, named by the address it was read at in the
// snapshot, with the intent: with the text and the layers that reach it
// over Talos's base. The cluster's secrets bundle is read from the first
// control plane whose configuration gives one. It returns a report for
// every machine; one that could not be decided is reported not compared. An
// intent this program's checks refuse in any part, or whose digest is not
// its text's when it has no layer, is compared on no machine. Node labels
// are read only when a layer selects by them, before the machine is
// compared. Log lines name the machine's address and a fixed reason, never
// what Talos answered.
func (p *Pass) Compare(ctx context.Context, in linkclient.Intent, machines []string) []linkclient.IntentReport {
	return p.CompareAmong(ctx, in, machines, machines)
}

// CompareAmong is Compare of machines, a layer that names its machine by
// keys matched among all, every machine of the snapshot: a second machine
// with the keys counts also when it is not compared (it is under an
// apply).
func (p *Pass) CompareAmong(ctx context.Context, in linkclient.Intent, machines, all []string) []linkclient.IntentReport {
	if len(in.Layers) == 0 && intent.Digest(in.Patches) != in.Digest {
		p.Log.Warn("agent: the intent's digest is not that of its text; nothing is compared", "version", in.Version)
		return nil
	}
	parts, err := Parts(in)
	if err != nil {
		p.Log.Warn("agent: this agent's checks refuse the intent (its version may be older than the hub's); nothing is compared", "version", in.Version)
		return refusedAll(in, machines)
	}
	p.keepSaid(all)
	if len(machines) == 0 {
		return nil
	}
	r, err := p.Open(ctx)
	if err != nil {
		p.Log.Warn("agent: the Talos API could not be opened; nothing is compared")
		return nil
	}
	defer r.Close() //nolint:errcheck // a reader that does not close has nothing to lose

	timeout := p.timeout()
	c := p.clusterOf(ctx, r, parts, all, timeout)
	if HasMatch(parts) {
		// Matched again on what is read now, among the machines compared:
		// a layer is held to the hub's machine only while its keys give
		// that machine alone.
		parts, _ = HoldMatches(parts, ReadKeys(ctx, r, all, timeout))
	}
	k := p.key(ctx)
	var out []linkclient.IntentReport
	for _, m := range machines {
		if ctx.Err() != nil {
			return nil
		}
		rep, no := p.machine(ctx, r, m, timeout, parts, c, in.Digest, k)
		if no.words != "" {
			// The hub is told, so that a report it kept of this machine
			// does not stand as current.
			p.Log.Info("agent: a machine was not compared with the intent", "machine", m, "why", no.words)
			rep = linkclient.IntentReport{Machine: m, NotCompared: true, Why: no.reason}
		}
		rep.IntentVersion, rep.IntentDigest = in.Version, in.Digest
		out = append(out, rep)
	}
	return out
}

// why is why a machine was not compared: the reason the hub is told, and
// the words of the agent's log. Neither names a path or a value.
type why struct {
	reason linkclient.NotComparedReason
	words  string
}

// refusedAll says of every machine that this agent's checks refuse the
// intent, so that the hub does not wait for a comparison that never comes.
func refusedAll(in linkclient.Intent, machines []string) []linkclient.IntentReport {
	out := make([]linkclient.IntentReport, 0, len(machines))
	for _, m := range machines {
		out = append(out, linkclient.IntentReport{Machine: m, IntentVersion: in.Version, IntentDigest: in.Digest,
			NotCompared: true, Why: linkclient.IntentRefused})
	}
	return out
}

// key is the cluster's digest key; nil when there is none now: the reports
// then go without a digest of the machines' values.
func (p *Pass) key(ctx context.Context) *observe.Key {
	if p.Key == nil {
		return nil
	}
	k, err := p.Key(ctx)
	if err != nil {
		p.Log.Warn("agent: the digest key could not be read; an apply request made now is not bound to the values this comparison saw")
		return nil
	}
	return k
}

func valuesDigest(k *observe.Key, addr string, held []Held) string {
	if k == nil {
		return ""
	}
	return ValuesDigest(k, addr, held)
}
