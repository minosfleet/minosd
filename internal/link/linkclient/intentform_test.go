package linkclient

import (
	"strings"
	"testing"

	linkv1 "github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// An intent is taken in the settings form with its contract; one without a
// contract, with a removal, or of another form, those of earlier releases
// included, is not.
func TestReadIntentForms(t *testing.T) {
	digest := "sha256:" + strings.Repeat("a", 64)
	of := func(form, contract string, removal bool) *linkv1.ClusterIntent {
		i := &linkv1.ClusterIntent{Patches: "machine: {}\n", Version: 2, Digest: digest, Form: form, Contract: contract}
		if removal {
			i.Removals = []*linkv1.IntentRemoval{{Names: []string{"machine", "x"}}}
		}
		return i
	}
	in, ok := readIntent(of("settings", "1.14", false))
	if !ok || in.Contract != "1.14" || in.Patches != "machine: {}\n" || in.Version != 2 {
		t.Fatalf("a settings intent: %+v %v", in, ok)
	}
	for name, i := range map[string]*linkv1.ClusterIntent{
		"settings without a contract": of("settings", "", false),
		"the patches form":            of("", "", false),
		"patches with a contract":     of("", "1.14", false),
		"the whole form":              of("whole", "", false),
		"the whole form, a contract":  of("whole", "1.14", false),
		"a removal beside settings":   of("settings", "1.14", true),
		"a contract too long":         of("settings", strings.Repeat("1", maxContractBytes+1), false),
		"an unknown form":             of("other", "", false),
	} {
		if in, ok := readIntent(i); ok {
			t.Errorf("%s: taken as %+v", name, in)
		}
	}
}
