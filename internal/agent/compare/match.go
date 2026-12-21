package compare

import (
	"context"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

// Layers that name their machine by keys (linkclient.Layer.Match). The hub
// never reads a machine's keys: it sends the keys and the address it
// resolved them to from the agent's last answer. The agent matches the
// keys itself, says what it found (IntentMatch), and holds such a layer to
// the hub's address only while its own match gives that machine alone, so
// that neither side guesses.

// HasMatch says whether a part names its machine by keys.
func HasMatch(parts []Part) bool {
	for _, p := range parts {
		if p.target.Match != nil {
			return true
		}
	}
	return false
}

// HoldMatches holds each part that names its machine by keys to the
// address the hub resolved (its Machine) only when the keys, matched
// against seen, give that machine alone, of the role the part says if it
// says one; otherwise the part reaches no machine (Machine ""), as a
// machine layer the hub could not resolve. It
// returns the parts so held and one outcome for each such part. The parts
// given are not changed.
func HoldMatches(parts []Part, seen []machinekeys.Seen) ([]Part, []linkclient.MatchOutcome) {
	out := make([]Part, len(parts))
	copy(out, parts)
	var outcomes []linkclient.MatchOutcome
	for i, p := range out {
		if p.target.Match == nil {
			continue
		}
		state, names := machinekeys.Match(*p.target.Match, seen)
		o := linkclient.MatchOutcome{Layer: p.Layer}
		switch state {
		case machinekeys.Matched:
			o.State, o.Machines = linkclient.MatchMatched, names
		case machinekeys.Several:
			o.State, o.Machines = linkclient.MatchSeveral, names
		case machinekeys.OtherRole:
			o.State, o.Machines = linkclient.MatchOtherRole, names
		case machinekeys.None:
			o.State = linkclient.MatchNone
		default:
			o.State = linkclient.MatchUnread
		}
		outcomes = append(outcomes, o)
		if state != machinekeys.Matched || names[0] != p.target.Machine {
			out[i].target.Machine = ""
		}
	}
	return out, outcomes
}

// HoldMembers matches each member's keys against seen, as HoldMatches
// matches a layer's, and returns the addresses held: those of a member
// whose keys give one machine alone, of its role, the one the hub resolved
// it to. A member whose keys cannot be read, or give another machine, or
// several, or none, holds no machine. It returns one outcome for each
// member, a member's several naming its first
// linkclient.MaxMemberSeveral machines.
func HoldMembers(members []linkclient.Member, seen []machinekeys.Seen) (map[string]bool, []linkclient.MatchOutcome) {
	held := map[string]bool{}
	outcomes := make([]linkclient.MatchOutcome, 0, len(members))
	for _, m := range members {
		state, names := machinekeys.Match(m.Keys, seen)
		o := linkclient.MatchOutcome{Layer: m.ID, Member: true}
		switch state {
		case machinekeys.Matched:
			o.State, o.Machines = linkclient.MatchMatched, names
		case machinekeys.Several:
			o.State, o.Machines = linkclient.MatchSeveral, names[:min(len(names), linkclient.MaxMemberSeveral)]
		case machinekeys.OtherRole:
			o.State, o.Machines = linkclient.MatchOtherRole, names
		case machinekeys.None:
			o.State = linkclient.MatchNone
		default:
			o.State = linkclient.MatchUnread
		}
		outcomes = append(outcomes, o)
		if state == machinekeys.Matched && m.Machine != "" && names[0] == m.Machine {
			held[m.Machine] = true
		}
	}
	return held, outcomes
}

// HeldAway says which parts that name their machine by keys HoldMatches
// held to no machine although the hub had resolved them: the keys no
// longer give the machine the request was made on.
func HeldAway(before, after []Part) bool {
	for i := range before {
		if before[i].target.Match != nil && before[i].target.Machine != "" && after[i].target.Machine == "" {
			return true
		}
	}
	return false
}

// ReadKeys reads the keys of each machine, each within timeout, through r;
// a reader that cannot read keys knows none of them.
func ReadKeys(ctx context.Context, r observe.TalosReader, machines []string, timeout time.Duration) []machinekeys.Seen {
	kr, ok := r.(observe.KeyReader)
	out := make([]machinekeys.Seen, 0, len(machines))
	for _, m := range machines {
		if !ok {
			out = append(out, machinekeys.Seen{Name: m})
			continue
		}
		mctx, cancel := context.WithTimeout(ctx, timeout)
		out = append(out, kr.MachineKeys(mctx, m))
		cancel()
	}
	return out
}

// Match says which machine each layer of the intent that names its
// machine by keys matches among machines: every machine of the cluster's
// snapshot, also those under an apply, so that an answer of one machine
// is never given while a second has the keys. None for an intent of the
// whole form, one this agent's checks refuse, or one without such a
// layer; the layers of the settings form are matched as the patches'. It reads the keys through the Talos API and nothing else.
func (p *Pass) Match(ctx context.Context, in linkclient.Intent, machines []string) []linkclient.MatchOutcome {
	if in.Whole {
		return nil
	}
	read := Parts
	if in.Settings {
		read = SettingsParts
	}
	parts, err := read(in)
	if err != nil || !HasMatch(parts) && len(in.Members) == 0 {
		return nil
	}
	if len(machines) == 0 {
		return unread(parts, in.Members)
	}
	r, err := p.Open(ctx)
	if err != nil {
		p.Log.Warn("agent: the Talos API could not be opened; the layers and members that name their machine by keys are said unread")
		return unread(parts, in.Members)
	}
	defer r.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	seen := ReadKeys(ctx, r, machines, p.timeout())
	_, outcomes := HoldMatches(parts, seen)
	if len(in.Members) > 0 {
		_, members := HoldMembers(in.Members, seen)
		outcomes = append(outcomes, members...)
	}
	return outcomes
}

func (p *Pass) timeout() time.Duration {
	if p.MachineTimeout > 0 {
		return p.MachineTimeout
	}
	return observe.DefaultMachineTimeout
}

// KeyedMachines are the addresses the layers that name their machine by
// keys are held to.
func KeyedMachines(parts []Part) map[string]bool {
	out := map[string]bool{}
	for _, p := range parts {
		if p.target.Match != nil && p.target.Machine != "" {
			out[p.target.Machine] = true
		}
	}
	return out
}

// unread is an outcome of unread for each part that names its machine by
// keys and for each member: nothing was read, so which machine is meant
// cannot be told.
func unread(parts []Part, members []linkclient.Member) []linkclient.MatchOutcome {
	var out []linkclient.MatchOutcome
	for _, p := range parts {
		if p.target.Match != nil {
			out = append(out, linkclient.MatchOutcome{Layer: p.Layer, State: linkclient.MatchUnread})
		}
	}
	for _, m := range members {
		out = append(out, linkclient.MatchOutcome{Layer: m.ID, State: linkclient.MatchUnread, Member: true})
	}
	return out
}
