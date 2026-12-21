package linkclient

import (
	"fmt"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

func matchLayer(m *linkv1alpha1.IntentLayerMatch) *linkv1alpha1.IntentLayer {
	text := "machine:\n  sysctls:\n    vm.keys: \"1\"\n"
	return &linkv1alpha1.IntentLayer{Id: "ly-k", Rank: RankMachine, Patches: text, Digest: textDigest(text),
		Target: &linkv1alpha1.IntentLayer_Match{Match: m}}
}

// A layer that names its machine by keys is taken only with keys in the
// form the hub keeps them, at the rank of a machine, and a resolved
// address in its canonical form or none: a key this agent would read
// otherwise than the hub is not matched at all.
func TestAMatchLayerIsTakenInTheHubsFormOnly(t *testing.T) {
	l, ok := readLayer(matchLayer(&linkv1alpha1.IntentLayerMatch{Hostname: "w-1", Mac: "aa:bb:cc:00:00:01", Serial: "SN1", Resolved: "10.5.0.3"}))
	if !ok || l.Match == nil || *l.Match != (machinekeys.Keys{Hostname: "w-1", MAC: "aa:bb:cc:00:00:01", Serial: "SN1"}) || l.Machine != "10.5.0.3" {
		t.Fatalf("a layer in the form: %+v %v", l, ok)
	}
	if l, ok := readLayer(matchLayer(&linkv1alpha1.IntentLayerMatch{Hostname: "n1", Role: "worker"})); !ok || l.Match == nil || l.Match.Role != "worker" {
		t.Errorf("a layer that gives its machine's role: %+v %v", l, ok)
	}
	if l, ok := readLayer(matchLayer(&linkv1alpha1.IntentLayerMatch{Address: "10.5.0.3"})); !ok || l.Machine != "" {
		t.Errorf("a layer not resolved yet: %+v %v", l, ok)
	}
	for name, m := range map[string]*linkv1alpha1.IntentLayerMatch{
		"no key":                    {},
		"a MAC in another form":     {Mac: "AA-BB-CC-00-00-01"},
		"an address not in form":    {Address: "::ffff:10.5.0.3"},
		"a placeholder serial":      {Serial: "Default string"},
		"a resolved non-address":    {Hostname: "w-1", Resolved: "w-1"},
		"a resolved, not canonical": {Hostname: "w-1", Resolved: "::ffff:10.5.0.3"},
		"a role off the list":       {Hostname: "w-1", Role: "init"},
		"a role and no key":         {Role: "worker"},
	} {
		if _, ok := readLayer(matchLayer(m)); ok {
			t.Errorf("%s: taken", name)
		}
	}
	wrong := matchLayer(&linkv1alpha1.IntentLayerMatch{Hostname: "w-1"})
	wrong.Rank = RankRole
	if _, ok := readLayer(wrong); ok {
		t.Error("a match layer at the rank of a role: taken")
	}
}

// Members are taken only on an intent of the settings form, each once,
// with an id of a described machine's name, keys in the hub's form with a
// role, and a resolved address in its canonical form or none; an intent
// of members alone is one.
func TestMembersAreTakenInTheHubsFormOnly(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	of := func(form string, ms ...*linkv1alpha1.IntentMember) *linkv1alpha1.ClusterIntent {
		in := &linkv1alpha1.ClusterIntent{Version: 3, Digest: digest, Form: form, Members: ms}
		if form == "settings" {
			in.Contract = "1.14"
		}
		return in
	}
	m := func(id string, k *linkv1alpha1.IntentLayerMatch) *linkv1alpha1.IntentMember {
		return &linkv1alpha1.IntentMember{Id: id, Match: k}
	}
	cp := m("cp-0", &linkv1alpha1.IntentLayerMatch{Hostname: "node-0", Role: "controlplane", Resolved: "10.5.0.2"})
	in, ok := readIntent(of("settings", cp, m("wk-1", &linkv1alpha1.IntentLayerMatch{Serial: "SN1", Role: "worker"})))
	if !ok || len(in.Members) != 2 || in.Members[0] != (Member{ID: "cp-0", Keys: machinekeys.Keys{Hostname: "node-0", Role: "controlplane"}, Machine: "10.5.0.2"}) ||
		in.Members[1].Machine != "" {
		t.Fatalf("an intent of members alone: %+v %v", in, ok)
	}
	for name, i := range map[string]*linkv1alpha1.ClusterIntent{
		"members of the patches form": of("", cp),
		"members of the whole form":   of("whole", cp),
		"a member twice":              of("settings", cp, cp),
		"a member without a role":     of("settings", m("cp-0", &linkv1alpha1.IntentLayerMatch{Hostname: "node-0"})),
		"a member without a key":      of("settings", m("cp-0", &linkv1alpha1.IntentLayerMatch{Role: "worker"})),
		"an id not of a name":         of("settings", m("CP_0", &linkv1alpha1.IntentLayerMatch{Hostname: "node-0", Role: "worker"})),
		"a resolved non-address":      of("settings", m("cp-0", &linkv1alpha1.IntentLayerMatch{Hostname: "node-0", Role: "worker", Resolved: "node-0"})),
		"no member and nothing else":  of("settings"),
	} {
		if _, ok := readIntent(i); ok {
			t.Errorf("%s: taken", name)
		}
	}
	many := of("settings")
	for i := range maxMembers + 1 {
		many.Members = append(many.Members, m(fmt.Sprintf("m-%d", i), &linkv1alpha1.IntentLayerMatch{Hostname: fmt.Sprintf("n-%d", i), Role: "worker"}))
	}
	if _, ok := readIntent(many); ok {
		t.Errorf("%d members: taken", maxMembers+1)
	}
	// What the outcomes say of a member is held against it, as of a layer.
	if !in.Agrees([]MatchOutcome{{Layer: "cp-0", State: MatchMatched, Machines: []string{"10.5.0.2"}, Member: true}, {Layer: "wk-1", State: MatchNone, Member: true}}) {
		t.Error("outcomes that say what the members hold: not agreed")
	}
	if in.Agrees([]MatchOutcome{{Layer: "cp-0", State: MatchMatched, Machines: []string{"10.5.0.9"}, Member: true}}) {
		t.Error("an outcome that moves a member: agreed")
	}
}
