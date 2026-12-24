package compare

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

func matchLayer(id string, keys machinekeys.Keys, resolved, text string) linkclient.Layer {
	return linkclient.Layer{ID: id, Rank: linkclient.RankMachine, Match: &keys, Machine: resolved, Patches: text}
}

func seenAt(name, host, serial string) machinekeys.Seen {
	return machinekeys.Seen{Name: name, Hostnames: []string{host}, HostnameKnown: true, MACsKnown: true, Serial: serial, SerialKnown: true}
}

// A layer that names its machine by keys is held to the address the hub
// resolved only while the keys give that machine alone: another machine,
// none, several or an unread one hold it to none, and the outcome says
// what was found. The parts given are left as they were.
func TestAMatchLayerIsHeldToTheHubsMachineOnlyWhileItAloneMatches(t *testing.T) {
	seen := []machinekeys.Seen{seenAt("10.0.0.1", "cp-1", "SN1"), seenAt("10.0.0.2", "w-1", "SN2"), seenAt("10.0.0.3", "w-2", "SN2")}
	unread := append([]machinekeys.Seen(nil), seen...)
	unread[2].HostnameKnown = false
	roles := append([]machinekeys.Seen(nil), seen...)
	roles[0].Role, roles[1].Role = machinekeys.RoleControlPlane, machinekeys.RoleWorker
	for _, c := range []struct {
		name     string
		keys     machinekeys.Keys
		resolved string
		seen     []machinekeys.Seen
		held     string
		outcome  linkclient.MatchOutcome
	}{
		{"its machine", machinekeys.Keys{Hostname: "w-1"}, "10.0.0.2", seen, "10.0.0.2", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchMatched, Machines: []string{"10.0.0.2"}}},
		{"another machine now", machinekeys.Keys{Hostname: "w-2"}, "10.0.0.2", seen, "", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchMatched, Machines: []string{"10.0.0.3"}}},
		{"not yet resolved", machinekeys.Keys{Hostname: "w-1"}, "", seen, "", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchMatched, Machines: []string{"10.0.0.2"}}},
		{"several", machinekeys.Keys{Serial: "SN2"}, "10.0.0.2", seen, "", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchSeveral, Machines: []string{"10.0.0.2", "10.0.0.3"}}},
		{"none", machinekeys.Keys{Serial: "SN9"}, "10.0.0.2", seen, "", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchNone}},
		{"unread", machinekeys.Keys{Hostname: "w-1"}, "10.0.0.2", unread, "", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchUnread}},
		{"of the role it says", machinekeys.Keys{Hostname: "w-1", Role: machinekeys.RoleWorker}, "10.0.0.2", roles, "10.0.0.2", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchMatched, Machines: []string{"10.0.0.2"}}},
		{"described a worker, is a control plane", machinekeys.Keys{Hostname: "cp-1", Role: machinekeys.RoleWorker}, "10.0.0.1", roles, "", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchOtherRole, Machines: []string{"10.0.0.1"}}},
		{"its role not read", machinekeys.Keys{Hostname: "w-2", Role: machinekeys.RoleWorker}, "10.0.0.3", roles, "", linkclient.MatchOutcome{Layer: "ly-k", State: linkclient.MatchUnread}},
	} {
		ps := parts(t, label("text"), matchLayer("ly-k", c.keys, c.resolved, label("k")), roleLayer("ly-r", "worker", label("r")))
		k := slices.IndexFunc(ps, func(p Part) bool { return p.Layer == "ly-k" })
		held, outcomes := HoldMatches(ps, c.seen)
		if held[k].target.Machine != c.held || len(outcomes) != 1 || !reflect.DeepEqual(outcomes[0], c.outcome) {
			t.Errorf("%s: held to %q, outcomes %+v; want %q, %+v", c.name, held[k].target.Machine, outcomes, c.held, c.outcome)
		}
		if ps[k].target.Machine != c.resolved {
			t.Errorf("%s: the parts given were changed", c.name)
		}
		if HeldAway(ps, held) != (c.resolved != "" && c.held == "") {
			t.Errorf("%s: HeldAway = %v", c.name, HeldAway(ps, held))
		}
	}
	if !HasMatch(parts(t, "", matchLayer("ly-k", machinekeys.Keys{Hostname: "w"}, "", label("k")))) || HasMatch(parts(t, label("x"), roleLayer("ly-r", "worker", label("r")))) {
		t.Error("HasMatch")
	}
}

// keyReader is the pass's reader with the keys of each machine.
type keyReader struct {
	*reader
	keys  map[string]machinekeys.Seen
	reads []string
}

func (r *keyReader) MachineKeys(_ context.Context, n string) machinekeys.Seen {
	r.reads = append(r.reads, n)
	if s, ok := r.keys[n]; ok {
		return s
	}
	return machinekeys.Seen{Name: n}
}

// A pass holds a machine to a match layer only when the keys give it
// alone and it is the hub's; Match answers among every machine it is given
// and reads keys only for an intent with such a layer.
func TestAPassHoldsAMatchLayerToItsMachine(t *testing.T) {
	made := lineCluster(t, "1.13", "", label("k"))
	r := &keyReader{
		reader: &reader{tags: map[string]string{"10.0.0.1": "v1.13.12", "10.0.0.2": "v1.13.12", "10.0.0.3": "v1.13.12"},
			configs: map[string][]byte{"10.0.0.1": made[0], "10.0.0.2": made[1], "10.0.0.3": made[1]}},
		keys: map[string]machinekeys.Seen{"10.0.0.1": seenAt("10.0.0.1", "cp-1", "SN1"), "10.0.0.2": seenAt("10.0.0.2", "w-1", "SN2"), "10.0.0.3": seenAt("10.0.0.3", "w-2", "SN3")},
	}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, MachineTimeout: 5 * time.Second,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	in := linkclient.Intent{Contract: "1.13", Version: 5, Digest: intent.Digest("set"), Layers: []linkclient.Layer{
		matchLayer("ly-k", machinekeys.Keys{Hostname: "w-1"}, "10.0.0.2", label("k")),
	}}
	machines := []string{"10.0.0.2", "10.0.0.3", "10.0.0.1"}
	// Held to its layer, a machine matches; reached by none, it holds a
	// label the base does not.
	held := func(r linkclient.IntentReport) bool { return !r.NotCompared && len(r.Paths) == 0 && r.Unnamed == 0 }
	none := func(r linkclient.IntentReport) bool { return !r.NotCompared && len(r.Paths) == 0 && r.Unnamed == 1 }
	if got := p.Match(context.Background(), in, machines); len(got) != 1 || got[0].State != linkclient.MatchMatched || strings.Join(got[0].Machines, ",") != "10.0.0.2" {
		t.Errorf("Match = %+v", got)
	}
	got := p.Compare(context.Background(), in, machines)
	if len(got) != 3 || !held(got[0]) || !none(got[1]) {
		t.Errorf("held to its machine: %+v", got)
	}
	// The host name moved: the layer reaches neither machine until the hub
	// resolves it again.
	r.keys["10.0.0.2"], r.keys["10.0.0.3"] = seenAt("10.0.0.2", "w-9", "SN2"), seenAt("10.0.0.3", "w-1", "SN3")
	if got := p.Compare(context.Background(), in, machines); len(got) != 3 || !none(got[0]) || !none(got[1]) {
		t.Errorf("moved: %+v", got)
	}
	if got := p.Match(context.Background(), in, machines); len(got) != 1 || strings.Join(got[0].Machines, ",") != "10.0.0.3" {
		t.Errorf("Match after the move = %+v", got)
	}
	// No match layer: no key is read, nothing is said.
	r.reads = nil
	plain := settingsIntent("1.13", label("k"), nil)
	if got := p.Match(context.Background(), plain, machines); got != nil || len(r.reads) != 0 {
		t.Errorf("an intent without a match layer: %+v, %d reads", got, len(r.reads))
	}
	p.Compare(context.Background(), plain, machines)
	if len(r.reads) != 0 {
		t.Errorf("keys were read for an intent that names no machine by keys: %v", r.reads)
	}
}

// A member is held to the hub's machine only while its keys give that
// machine alone, of its role; a member that matches several names its
// first eight; a pass says the members' outcomes after the layers', also
// for an intent without a layer by keys, and unread when nothing can be
// read.
func TestAMemberIsHeldToTheHubsMachineOnlyWhileItAloneMatches(t *testing.T) {
	seen := []machinekeys.Seen{seenAt("10.0.0.1", "cp-1", "SN1"), seenAt("10.0.0.2", "w-1", "SN2")}
	seen[0].Role, seen[1].Role = machinekeys.RoleControlPlane, machinekeys.RoleWorker
	for i := range 9 {
		s := seenAt(fmt.Sprintf("10.0.1.%d", i+1), fmt.Sprintf("x-%d", i), "SN-X")
		s.Role = machinekeys.RoleWorker
		seen = append(seen, s)
	}
	members := []linkclient.Member{
		{ID: "cp", Keys: machinekeys.Keys{Hostname: "cp-1", Role: machinekeys.RoleControlPlane}, Machine: "10.0.0.1"},
		{ID: "moved", Keys: machinekeys.Keys{Hostname: "w-1", Role: machinekeys.RoleWorker}, Machine: "10.0.0.9"},
		{ID: "other-role", Keys: machinekeys.Keys{Hostname: "cp-1", Role: machinekeys.RoleWorker}, Machine: "10.0.0.1"},
		{ID: "several", Keys: machinekeys.Keys{Serial: "SN-X", Role: machinekeys.RoleWorker}, Machine: "10.0.1.1"},
		{ID: "none", Keys: machinekeys.Keys{Serial: "SN-9", Role: machinekeys.RoleWorker}, Machine: "10.0.0.2"},
	}
	held, outcomes := HoldMembers(members, seen)
	if len(held) != 1 || !held["10.0.0.1"] {
		t.Errorf("held: %v, want 10.0.0.1 alone", held)
	}
	want := []linkclient.MatchOutcome{
		{Layer: "cp", State: linkclient.MatchMatched, Machines: []string{"10.0.0.1"}, Member: true},
		{Layer: "moved", State: linkclient.MatchMatched, Machines: []string{"10.0.0.2"}, Member: true},
		{Layer: "other-role", State: linkclient.MatchOtherRole, Machines: []string{"10.0.0.1"}, Member: true},
		{Layer: "several", State: linkclient.MatchSeveral, Machines: []string{"10.0.1.1", "10.0.1.2", "10.0.1.3", "10.0.1.4", "10.0.1.5", "10.0.1.6", "10.0.1.7", "10.0.1.8"}, Member: true},
		{Layer: "none", State: linkclient.MatchNone, Member: true},
	}
	if !reflect.DeepEqual(outcomes, want) {
		t.Errorf("outcomes:\n got %+v\nwant %+v", outcomes, want)
	}

	r := &keyReader{reader: &reader{}, keys: map[string]machinekeys.Seen{"10.0.0.1": seen[0], "10.0.0.2": seen[1]}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, MachineTimeout: 5 * time.Second,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	in := linkclient.Intent{Version: 5, Digest: intent.Digest("set"), Contract: "1.14", Members: members[:1]}
	if got := p.Match(context.Background(), in, []string{"10.0.0.1", "10.0.0.2"}); len(got) != 1 || !got[0].Member || got[0].State != linkclient.MatchMatched {
		t.Errorf("Match of members alone = %+v", got)
	}
	p.Open = func(context.Context) (observe.TalosReader, error) { return nil, errors.New("gone") }
	if got := p.Match(context.Background(), in, []string{"10.0.0.1"}); len(got) != 1 || !got[0].Member || got[0].State != linkclient.MatchUnread {
		t.Errorf("Match with nothing read = %+v", got)
	}
}

// A second machine with the keys counts also when it is not compared; when
// nothing can be read, Match says unread, never none; a reader that cannot
// read keys knows none.
func TestAMatchIsNeverAGuess(t *testing.T) {
	made := lineCluster(t, "1.13", "", label("k"))
	r := &keyReader{
		reader: &reader{tags: map[string]string{"10.0.0.1": "v1.13.12", "10.0.0.2": "v1.13.12", "10.0.0.3": "v1.13.12"},
			configs: map[string][]byte{"10.0.0.1": made[0], "10.0.0.2": made[1], "10.0.0.3": made[1]}},
		keys: map[string]machinekeys.Seen{"10.0.0.1": seenAt("10.0.0.1", "cp-1", "SN1"), "10.0.0.2": seenAt("10.0.0.2", "w-1", "SN2"), "10.0.0.3": seenAt("10.0.0.3", "w-1", "SN3")},
	}
	open := func(context.Context) (observe.TalosReader, error) { return r, nil }
	p := &Pass{Open: open, MachineTimeout: 5 * time.Second, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	in := linkclient.Intent{Contract: "1.13", Version: 5, Digest: intent.Digest("set"), Layers: []linkclient.Layer{
		matchLayer("ly-k", machinekeys.Keys{Hostname: "w-1"}, "10.0.0.2", label("k")),
	}}
	all := []string{"10.0.0.2", "10.0.0.3", "10.0.0.1"}
	// 10.0.0.3 is under an apply: not compared, but it has the keys too.
	if got := p.CompareAmong(context.Background(), in, all[:1], all); len(got) != 1 || got[0].NotCompared || got[0].Unnamed != 1 {
		t.Errorf("a second holder not compared: %+v", got)
	}

	for name, q := range map[string]*Pass{
		"the Talos API does not open": {Open: func(context.Context) (observe.TalosReader, error) { return nil, errors.New("no") }, MachineTimeout: 5 * time.Second, Log: p.Log},
		"a reader without keys":       {Open: func(context.Context) (observe.TalosReader, error) { return r.reader, nil }, MachineTimeout: 5 * time.Second, Log: p.Log},
	} {
		if got := q.Match(context.Background(), in, all); len(got) != 1 || got[0].State != linkclient.MatchUnread || len(got[0].Machines) != 0 {
			t.Errorf("%s: %+v", name, got)
		}
	}
	if got := p.Match(context.Background(), in, nil); len(got) != 1 || got[0].State != linkclient.MatchUnread {
		t.Errorf("no machine listed: %+v", got)
	}
}
