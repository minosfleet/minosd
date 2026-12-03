package intentview

import (
	"fmt"
	core "github.com/minosfleet/minosd/internal/intent"
	"strings"
	"testing"
)

// TestTheKeptVerdictsAreBounded: the verdicts kept never pass their bounds
// by number or by bytes, a kept verdict is given again without a check, and
// what a caller does with a verdict it was given does not change the kept
// one.
func TestTheKeptVerdictsAreBounded(t *testing.T) {
	savedN, savedB := maxChecked, maxCheckedBytes
	t.Cleanup(func() { maxChecked, maxCheckedBytes = savedN, savedB })
	text := func(i, labels int) string {
		var b strings.Builder
		b.WriteString("machine:\n  nodeLabels:\n")
		for j := range labels {
			fmt.Fprintf(&b, "    example.com/l%d-%d: v\n", i, j)
		}
		return b.String()
	}

	maxChecked, maxCheckedBytes = 1000, 4000
	for i := range 40 {
		checkDetailed(text(i, 10))
		checked.Lock()
		n, bytes := len(checked.m), checked.bytes
		checked.Unlock()
		if bytes > maxCheckedBytes || n > maxChecked {
			t.Fatalf("after %d texts: %d verdicts of %d bytes kept", i+1, n, bytes)
		}
	}

	maxChecked, maxCheckedBytes = 5, 1<<20
	for i := range 12 {
		checkDetailed(text(100+i, 1))
		checked.Lock()
		n := len(checked.m)
		checked.Unlock()
		if n > maxChecked {
			t.Fatalf("after %d texts: %d verdicts kept", i+1, n)
		}
	}

	again := text(200, 2)
	paths, _ := checkDetailed(again)
	before := Checks()
	paths[0].Path = "changed by the caller"
	if got, _ := checkDetailed(again); Checks() != before || got[0].Path == "changed by the caller" {
		t.Errorf("a kept verdict: checked again %v, path %q", Checks() != before, got[0].Path)
	}
}

// TestAVerdictCountsTheBytesOfItsRefusals: the size of a refused verdict
// is at least the bytes of its refused parts' paths and documents, so the
// byte bound holds for refused texts as for accepted ones.
func TestAVerdictCountsTheBytesOfItsRefusals(t *testing.T) {
	long := strings.Repeat("a", 900)
	var b strings.Builder
	b.WriteString("apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n")
	for i := range 20 {
		fmt.Fprintf(&b, "  %s-%d: !!binary aGk=\n", long, i)
	}
	var v verdict
	v.paths, v.refused = core.CheckDetailed(b.String())
	if len(v.refused) != 20 {
		t.Fatalf("%d refused parts, want 20", len(v.refused))
	}
	real := 0
	for _, r := range v.refused {
		real += len(r.Document)
		if r.Part.Path != nil {
			real += len(*r.Part.Path)
		}
	}
	if real < 20*900 || v.size() < real {
		t.Errorf("a verdict of %d bytes of refused parts has size %d", real, v.size())
	}
}
