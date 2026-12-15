package intentview

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

func wholeEntry(state server.IntentPathState, path, layer string) server.IntentPathResult {
	e := server.IntentPathResult{Document: "v1alpha1", Path: path, State: state}
	if layer != "" {
		e.LayerId = ptrTo(layer)
	}
	return e
}

func shown(es []server.IntentPathResult) []string {
	out := []string{}
	for _, e := range es {
		out = append(out, fmt.Sprintf("%s %s %s", e.State, e.Path, deref(e.LayerId)))
	}
	return out
}

// A report of the whole form is held to the hub's rendering and stored
// whole: matches where the agent named nothing, then the extra paths.
func TestCheckWholeReport(t *testing.T) {
	parts := []WholePart{
		{Text: "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    a: \"1\"\n    b: \"2\"\n"},
		{ID: "workers", Text: "version: v1alpha1\nmachine:\n  sysctls:\n    b: \"3\"\n"},
		{ID: "gpu", Text: "version: v1alpha1\nmachine:\n  sysctls:\n    c: \"4\"\n"},
		{ID: "m1", Text: "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"9\"\n", Machine: "mc-1", ForMachine: true},
	}
	got, err := CheckWholeReport(parts, "mc-1", []string{"workers"}, []server.IntentPathResult{
		wholeEntry(server.IntentDiffers, "machine.sysctls.b", "workers"),
		wholeEntry(server.IntentExtra, "machine.nodeLabels.x", ""),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"matches machine.token ", "matches machine.sysctls.a m1", "differs machine.sysctls.b workers", "extra machine.nodeLabels.x "}
	if !slices.Equal(shown(got), want) {
		t.Fatalf("got %q, want %q", shown(got), want)
	}
	// Another machine is not given the layer for mc-1.
	got, err = CheckWholeReport(parts, "mc-2", nil, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"matches machine.token ", "matches machine.sysctls.a ", "matches machine.sysctls.b "}; !slices.Equal(shown(got), want) {
		t.Fatalf("mc-2: got %q, want %q", shown(got), want)
	}

	refused := []struct {
		name    string
		reached []string
		entries []server.IntentPathResult
		extra   bool
	}{
		{name: "a layer the intent does not hold", reached: []string{"nope"}},
		{name: "a layer said twice", reached: []string{"workers", "workers"}},
		{name: "a layer for one machine said to reach", reached: []string{"m1"}},
		{name: "a difference under a part whose value does not take effect", reached: []string{"workers"},
			entries: []server.IntentPathResult{wholeEntry(server.IntentDiffers, "machine.sysctls.b", "")}},
		{name: "a difference at a path the rendering does not set",
			entries: []server.IntentPathResult{wholeEntry(server.IntentAbsent, "machine.sysctls.c", "gpu")}},
		{name: "a difference at a kept path",
			entries: []server.IntentPathResult{wholeEntry(server.IntentDiffers, "machine.token", "")}},
		{name: "an extra path where imports are not allowed",
			entries: []server.IntentPathResult{wholeEntry(server.IntentExtra, "machine.nodeLabels.x", "")}},
		{name: "an extra path the rendering sets", extra: true,
			entries: []server.IntentPathResult{wholeEntry(server.IntentExtra, "machine.sysctls.a", "")}},
		{name: "an extra path under a layer", extra: true,
			entries: []server.IntentPathResult{wholeEntry(server.IntentExtra, "machine.x", "workers")}},
		{name: "a state of the patches form",
			entries: []server.IntentPathResult{wholeEntry(server.IntentMatches, "machine.sysctls.a", "m1")}},
		{name: "a path twice",
			entries: []server.IntentPathResult{wholeEntry(server.IntentDiffers, "machine.sysctls.a", "m1"), wholeEntry(server.IntentAbsent, "machine.sysctls.a", "m1")}},
		{name: "a message", entries: []server.IntentPathResult{func() server.IntentPathResult {
			e := wholeEntry(server.IntentDiffers, "machine.sysctls.a", "m1")
			e.Message = ptrTo("x")
			return e
		}()}},
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) {
			if _, err := CheckWholeReport(parts, "mc-1", c.reached, c.entries, c.extra); !errors.Is(err, ErrReport) {
				t.Fatalf("taken: %v", err)
			}
		})
	}

	// A document on one side only, first, under no layer.
	withDoc := append(slices.Clone(parts), WholePart{ID: "ts", Text: "apiVersion: v1alpha1\nkind: TimeSyncConfig\n", Machine: "mc-1", ForMachine: true})
	docEntry := func(state server.IntentPathState, doc, layer string) server.IntentPathResult {
		e := server.IntentPathResult{Document: doc, State: state}
		if layer != "" {
			e.LayerId = ptrTo(layer)
		}
		return e
	}
	got, err = CheckWholeReport(withDoc, "mc-1", nil, []server.IntentPathResult{
		docEntry(server.IntentAbsent, "TimeSyncConfig", ""),
		docEntry(server.IntentExtra, "ExtensionServiceConfig/e", ""),
	}, true)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) < 2 || got[0].Document != "TimeSyncConfig" || got[0].Path != "" || got[1].Document != "ExtensionServiceConfig/e" {
		t.Fatalf("documents: %+v", got)
	}
	for _, c := range []struct {
		name  string
		entry server.IntentPathResult
		extra bool
	}{
		{"a document absent that the rendering does not hold", docEntry(server.IntentAbsent, "ExtensionServiceConfig/e", ""), true},
		{"a document extra that the rendering holds", docEntry(server.IntentExtra, "TimeSyncConfig", ""), true},
		{"a document extra where imports are not allowed", docEntry(server.IntentExtra, "ExtensionServiceConfig/e", ""), false},
		{"a document under a layer", docEntry(server.IntentAbsent, "TimeSyncConfig", "ts"), true},
		{"a document that differs", docEntry(server.IntentDiffers, "TimeSyncConfig", ""), true},
	} {
		if _, err := CheckWholeReport(withDoc, "mc-1", nil, []server.IntentPathResult{c.entry}, c.extra); !errors.Is(err, ErrReport) {
			t.Errorf("%s: taken: %v", c.name, err)
		}
	}

	// More extra paths than a report holds.
	var many []server.IntentPathResult
	for i := range MaxPaths {
		many = append(many, wholeEntry(server.IntentExtra, fmt.Sprintf("machine.x%d", i), ""))
	}
	if _, err := CheckWholeReport(parts, "mc-1", nil, many, true); !errors.Is(err, ErrReport) {
		t.Fatalf("a report beyond its bound: %v", err)
	}
	// Parts that cannot be rendered: a value over one the machine keeps.
	over := append(slices.Clone(parts), WholePart{ID: "m2", Text: "version: v1alpha1\nmachine: x\n", Machine: "mc-2", ForMachine: true})
	if _, err := CheckWholeReport(over, "mc-2", nil, nil, false); !errors.Is(err, ErrReport) {
		t.Fatalf("an unrenderable set: %v", err)
	}
}

// The path list of a set of the whole form names each part's own paths,
// `!kept` and lists whole; a refused part is listed refused.
func TestWholeSetSummaries(t *testing.T) {
	sums := WholeSetSummaries("version: v1alpha1\nmachine:\n  token: !kept\n  certSANs: [a, b]\n",
		[]SetLayer{{ID: "l1", Patches: "version: v1alpha1\nmachine:\n  sysctls:\n    a: \"1\"\n"}, {ID: "bad", Patches: "version: v1alpha1\nmachine:\n  token: abc\n"}},
		func(int) int { return 2 })
	var got []string
	for _, s := range sums {
		r := ""
		if s.Refused != nil {
			r = " refused"
		}
		got = append(got, fmt.Sprintf("%d %s %s%s", s.Position, deref(s.LayerId), s.Path, r))
	}
	if len(got) != 4 || got[0] != "1  machine.token" || got[1] != "2  machine.certSANs" || got[2] != "3 l1 machine.sysctls.a" || !strings.HasSuffix(got[3], "refused") {
		t.Fatalf("got %q", got)
	}
}

// A whole intent is judged by the checks of its form: its reports are shown
// as the hub stored them, never all "not compared" for a `!kept` that the
// patches form would refuse.
func TestAWholeIntentIsJudgedByItsForm(t *testing.T) {
	text := "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    a: \"1\"\n"
	cur := &Current{Version: 2, Digest: Digest(text), Patches: text, Whole: true}
	cur.Judge()
	if cur.Refused {
		t.Fatal("a whole text refused by the checks of its form")
	}
	m := server.Machine{Id: "mc-1", ClusterId: "cl-1"}
	kept := &server.IntentReport{IntentVersion: ptrTo(int64(2)), IntentDigest: ptrTo(Digest(text)), UnnamedExtra: ptrTo(int32(3)),
		Paths: []server.IntentPathResult{{Document: "v1alpha1", Path: "machine.sysctls.a", State: server.IntentDiffers}}}
	r := ReportOf(m, cur, kept)
	if r.Comparison != server.Current || len(r.Paths) != 1 || r.UnnamedExtra == nil || *r.UnnamedExtra != 3 {
		t.Fatalf("the report shown: %+v", r)
	}
	// An outdated report shows neither states nor the count.
	cur.Version = 3
	if r := ReportOf(m, cur, kept); r.Comparison != server.Outdated || r.UnnamedExtra != nil {
		t.Fatalf("an outdated report: %+v", r)
	}
	// The patches form refuses the same text.
	p := &Current{Version: 2, Digest: Digest(text), Patches: text}
	p.Judge()
	if !p.Refused {
		t.Fatal("the patches form took a `!kept`")
	}
	// A whole text with a written secret is refused by its form too.
	bad := &Current{Version: 2, Patches: "version: v1alpha1\nmachine:\n  token: abc\n", Whole: true}
	bad.Judge()
	if !bad.Refused {
		t.Fatal("a whole text with a written token was taken")
	}
}
