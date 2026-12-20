package linkclient

import (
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
