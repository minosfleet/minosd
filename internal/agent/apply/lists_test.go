package apply

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strconv"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// constsOf reads the values of the constants of a type declared in a file
// of this package.
func constsOf(t *testing.T, file, typ string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), file, nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok || g.Tok != token.CONST {
			continue
		}
		typed := false
		for _, spec := range g.Specs {
			if id, ok := spec.(*ast.ValueSpec).Type.(*ast.Ident); ok && id.Name == typ {
				typed = true
			}
		}
		for _, spec := range g.Specs {
			v := spec.(*ast.ValueSpec)
			if id, ok := v.Type.(*ast.Ident); !ok || id.Name != typ {
				// In a block of the type, a constant without it (an
				// implicit repetition, or an untyped one) is not read:
				// the test refuses it rather than miss it.
				if typed && len(v.Names) > 0 && v.Type == nil {
					t.Fatalf("%s: the constant %s of a block of %s has no type of its own", file, v.Names[0].Name, typ)
				}
				continue
			}
			for _, val := range v.Values {
				lit, ok := val.(*ast.BasicLit)
				if !ok {
					t.Fatalf("a %s that is not a literal", typ)
				}
				s, err := strconv.Unquote(lit.Value)
				if err != nil {
					t.Fatal(err)
				}
				out = append(out, s)
			}
		}
	}
	if len(out) == 0 {
		t.Fatalf("no constant of %s in %s", typ, file)
	}
	return out
}

// Every state and reason the engine can report is one the contract lists,
// and the contract lists none the engine does not have: the hub refuses a
// report with a word off its list, so the two must not drift apart. The
// engine's refusals of a whole rollout are the request's reasons.
func TestTheEnginesWordsAreTheContracts(t *testing.T) {
	states := constsOf(t, "engine.go", "State")
	for _, s := range states {
		if !server.MachineApplyState(s).Valid() {
			t.Errorf("the engine's state %q is not in the contract", s)
		}
	}
	reasons := constsOf(t, "engine.go", "Reason")
	for _, r := range reasons {
		if !server.MachineApplyReason(r).Valid() && !slices.Contains([]Reason{ReasonBusy, ReasonMembers, ReasonTooMany, ReasonChosenGone}, Reason(r)) {
			t.Errorf("the engine's reason %q is not in the contract", r)
		}
	}
	for _, r := range []Reason{ReasonBusy, ReasonMembers, ReasonTooMany, ReasonChosenGone, ReasonUnreachable, ReasonUnexpected} {
		if !server.ApplyRequestReason(r).Valid() {
			t.Errorf("the engine's refusal of a rollout %q is not a reason of a request", r)
		}
	}
	// The hub still shows what an agent of an earlier release said.
	reasons = append(reasons, "changedSinceShown")
	for _, pair := range [][2][]string{
		{constsOf(t, "../../api/server/server.gen.go", "MachineApplyState"), states},
		{constsOf(t, "../../api/server/server.gen.go", "MachineApplyReason"), reasons},
	} {
		for _, w := range pair[0] {
			if !slices.Contains(pair[1], w) {
				t.Errorf("the contract's word %q is not the engine's", w)
			}
		}
	}
}

// Every word of a machine's log is one the contract lists, and the
// contract lists none the engine does not have.
func TestTheLogsWordsAreTheContracts(t *testing.T) {
	for _, pair := range []struct {
		engine, contract string
		valid            func(string) bool
	}{
		{"StepKind", "ApplyStepKind", func(s string) bool { return server.ApplyStepKind(s).Valid() }},
		{"Outcome", "ApplyStepOutcome", func(s string) bool { return server.ApplyStepOutcome(s).Valid() }},
		{"Gate", "ApplyGate", func(s string) bool { return server.ApplyGate(s).Valid() }},
	} {
		ours := constsOf(t, "steplog.go", pair.engine)
		for _, w := range ours {
			if !pair.valid(w) {
				t.Errorf("the engine's %s %q is not in the contract", pair.engine, w)
			}
		}
		for _, w := range constsOf(t, "../../api/server/server.gen.go", pair.contract) {
			if !slices.Contains(ours, w) {
				t.Errorf("the contract's %s %q is not the engine's", pair.contract, w)
			}
		}
	}
}
