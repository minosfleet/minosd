package observe

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"
)

// A hold leaves as names and counts, the counts only of a pod one budget
// selects; a hub that does not take holds is sent none of them.
func TestAHoldLeavesAsNamesAndCounts(t *testing.T) {
	one := holdObject("10.0.0.2", DrainHold{Namespace: "istio-system", Pod: "istiod-1", UID: holdUID, Budgets: []string{"istiod"},
		Allowed: 0, CurrentHealthy: 1, DesiredHealthy: 1, Expected: 1, Always: true, ControllerKind: "Deployment", ControllerName: "istiod"})
	want := []string{"always", "budgets[0]", "controllerKind", "controllerName", "currentHealthy", "desiredHealthy", "disruptionsAllowed", "expectedPods", "namespace", "pod"}
	if len(one.Fields) != len(want) {
		t.Fatalf("fields %+v", one.Fields)
	}
	for i, f := range one.Fields {
		if f.Path != want[i] || f.Value.Kind != KindClear {
			t.Errorf("field %d: %+v, want %s in clear", i, f, want[i])
		}
	}
	two := holdObject("10.0.0.2", DrainHold{Namespace: "db", Pod: "pg-0", UID: holdUID, Budgets: []string{"pg-a", "pg-b"}, Always: true})
	for _, f := range two.Fields {
		if f.Path == "disruptionsAllowed" || f.Path == "currentHealthy" {
			t.Errorf("a pod two budgets select carries %s", f.Path)
		}
	}
	s := WithoutDrainHolds(Snapshot{Objects: []Object{one, {Machine: "10.0.0.2", Kind: KindVersion}}, Problems: []Problem{{What: KindDrainHold, Code: ProblemRead}}})
	if len(s.Objects) != 1 || s.Objects[0].Kind != KindVersion || len(s.Problems) != 0 {
		t.Fatalf("without holds: %+v", s)
	}
}

// A reading the account may not make is said as such; any other failure
// as a failed read; neither sends a hold.
func TestAHoldsReadingThatFailedIsAProblem(t *testing.T) {
	for err, code := range map[error]string{ErrHoldsDenied: ProblemDenied, errors.New("boom"): ProblemRead} {
		b := &builder{}
		b.drainHolds(context.Background(), func(context.Context) ([]HeldNode, error) { return nil, err }, time.Second, map[string]bool{"10.0.0.2": true})
		// No mark that the budgets were read.
		if len(b.snap.Objects) != 0 || len(b.snap.Problems) != 1 || b.snap.Problems[0].Code != code || b.snap.Problems[0].What != KindDrainHold {
			t.Errorf("%v: %+v", err, b.snap)
		}
	}
}

// A held node the pass names by any of its addresses is sent under that
// one; one it names by none, two nodes named by one address, and machines
// past the bound are said as a problem of the reading, so that what is sent
// is never taken for all that holds.
func TestHoldsThatCannotBeSentAreSaid(t *testing.T) {
	hold := func(uid string) []DrainHold {
		return []DrainHold{{Namespace: "ns", Pod: "p", UID: uid, Budgets: []string{"b"}}}
	}
	const u1, u2, u3 = "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b11", "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b12", "0b4f3c1e-8a2d-4e55-9c1a-2f6d7e8a9b13"
	run := func(nodes []HeldNode, named ...string) Snapshot {
		b := &builder{}
		m := map[string]bool{}
		for _, a := range named {
			m[a] = true
		}
		b.drainHolds(context.Background(), func(context.Context) ([]HeldNode, error) { return nodes, nil }, time.Second, m)
		return b.snap
	}
	said := func(s Snapshot, code string) bool {
		for _, p := range s.Problems {
			if p.What == KindDrainHold && p.Machine == "" && p.Code == code {
				return true
			}
		}
		return false
	}
	holds := func(s Snapshot) []Object {
		var out []Object
		for _, o := range s.Objects {
			if o.Kind == KindDrainHold {
				out = append(out, o)
			}
		}
		return out
	}
	// Nothing held: only the mark that the budgets were read.
	if s := run(nil, "10.0.0.2"); len(s.Objects) != 1 || s.Objects[0].Kind != KindDrainHoldsRead || s.Objects[0].Machine != "" || len(s.Problems) != 0 {
		t.Errorf("nothing held: %+v", s)
	}
	// By its second address.
	s := run([]HeldNode{{Addresses: []string{"fd00::1", "10.0.0.2"}, Holds: hold(u1)}}, "10.0.0.2")
	if h := holds(s); len(h) != 1 || h[0].Machine != "10.0.0.2" || len(s.Problems) != 0 {
		t.Errorf("by its second address: %+v", s)
	}
	// Named by none.
	s = run([]HeldNode{{Addresses: []string{"10.0.0.2"}, Holds: hold(u1)}, {Addresses: []string{"10.0.0.9"}, Holds: hold(u2)}}, "10.0.0.2")
	if len(holds(s)) != 1 || !said(s, ProblemRead) {
		t.Errorf("a node the pass does not name: %+v", s)
	}
	// A hold out of form alone, and more than a machine's bound.
	bad := []DrainHold{{Namespace: "Not A Name", Pod: "p", UID: u2, Budgets: []string{"b"}}}
	if s := run([]HeldNode{{Addresses: []string{"10.0.0.2"}, Holds: bad}}, "10.0.0.2"); len(holds(s)) != 0 || !said(s, ProblemRead) {
		t.Errorf("a hold out of form: %+v", s)
	}
	var lots []DrainHold
	for i := 0; i <= maxHoldsPerMachine; i++ {
		lots = append(lots, DrainHold{Namespace: "ns", Pod: "p" + strconv.Itoa(i), UID: fmt.Sprintf("0b4f3c1e-8a2d-4e55-9c1a-%012d", i), Budgets: []string{"b"}})
	}
	if s := run([]HeldNode{{Addresses: []string{"10.0.0.2"}, Holds: lots}}, "10.0.0.2"); len(holds(s)) != maxHoldsPerMachine || len(s.Problems) != 1 || s.Problems[0].Machine != "10.0.0.2" || s.Problems[0].Code != ProblemTooMany {
		t.Errorf("past a machine's bound: %d holds, %+v", len(holds(s)), s.Problems)
	}
	// Two nodes by one address: neither is sent.
	s = run([]HeldNode{{Addresses: []string{"10.0.0.2"}, Holds: hold(u1)}, {Addresses: []string{"10.0.0.2"}, Holds: hold(u3)}}, "10.0.0.2")
	if len(holds(s)) != 0 || !said(s, ProblemRead) {
		t.Errorf("two nodes by one address: %+v", s)
	}
	// Past the bound of machines.
	var many []HeldNode
	var names []string
	for i := 0; i <= maxHeldMachines; i++ {
		a := "10.1." + strconv.Itoa(i/256) + "." + strconv.Itoa(i%256)
		many = append(many, HeldNode{Addresses: []string{a}, Holds: hold(u1)})
		names = append(names, a)
	}
	s = run(many, names...)
	if len(holds(s)) != maxHeldMachines || !said(s, ProblemTooMany) {
		t.Errorf("past the bound: %d holds, %+v", len(holds(s)), s.Problems)
	}
}

// A pass whose holds would not be sent does not read them.
func TestAPassThatSendsNoHoldsReadsNone(t *testing.T) {
	if !DrainHoldsSkipped(SkipDrainHolds(context.Background())) || DrainHoldsSkipped(context.Background()) {
		t.Fatal("the mark")
	}
}
