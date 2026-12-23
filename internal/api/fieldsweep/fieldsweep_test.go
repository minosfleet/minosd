// Package fieldsweep holds one test: every field of a type the API answers
// with is written somewhere in the hub's code. A field the contract
// promises and no code sets is shown empty for ever.
package fieldsweep

import (
	"go/ast"
	"go/token"
	"go/types"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const (
	module = "github.com/minosfleet/minosd"
	server = module + "/internal/api/server"
)

// unset are the fields no code writes, each with why. A field leaves this
// list when its code is written; the test fails on a field listed here that
// is now written, so the list stays true.
var unset = map[string]string{
	// Answered once, at creation, before any use: never used then.
	"AttachLinkIssued.UsedAt": "issued, not used yet",
	// Answered at creation, before any run could claim the link.
	"AttachLinkIssued.ClaimedAt": "issued, not claimed yet",
	"AttachLinkIssued.ClaimedBy": "issued, not claimed yet",
	"AttachLinkIssued.Progress":  "issued, no run has reported yet",
	"JoinTokenIssued.UsedAt":     "issued, not used yet",
	"TokenIssued.LastUsedAt":     "issued, not used yet",
	// The agent reads no Talos extensions.
	"MachineExtension.Name":    "the agent reads no Talos extensions yet",
	"MachineExtension.Version": "the agent reads no Talos extensions yet",
	// A resume's picks: sent by the console, read by the hub.
	"UpgradeResume.DeletePods": "a request body only the console sends",
	"HeldPodPicks.Pods":        "a request body only the console sends",
	"PodPick.Namespace":        "a request body only the console sends",
	"PodPick.Pod":              "a request body only the console sends",
	"PodPick.PodUid":           "a request body only the console sends",
	// The proposal from the last report: always refused now, and gone from
	// the contract with the patches form.
	"IntentImportLeftOut.Document":           "nothing is proposed from the report any more",
	"IntentImportLeftOut.Machines":           "nothing is proposed from the report any more",
	"IntentImportLeftOut.Path":               "nothing is proposed from the report any more",
	"IntentImportLeftOut.Reason":             "nothing is proposed from the report any more",
	"IntentImportPart.Machines":              "nothing is proposed from the report any more",
	"IntentImportPart.Patches":               "nothing is proposed from the report any more",
	"IntentImportPart.Paths":                 "nothing is proposed from the report any more",
	"IntentImportPart.Target":                "nothing is proposed from the report any more",
	"IntentImportProposal.ClusterId":         "nothing is proposed from the report any more",
	"IntentImportProposal.ControlPlanes":     "nothing is proposed from the report any more",
	"IntentImportProposal.DocumentsRead":     "nothing is proposed from the report any more",
	"IntentImportProposal.LayersNotProposed": "nothing is proposed from the report any more",
	"IntentImportProposal.LeftOut":           "nothing is proposed from the report any more",
	"IntentImportProposal.Machines":          "nothing is proposed from the report any more",
	"IntentImportProposal.ObservedAt":        "nothing is proposed from the report any more",
	"IntentImportProposal.Parts":             "nothing is proposed from the report any more",
	"IntentImportProposal.RefusedParts":      "nothing is proposed from the report any more",
	"IntentImportProposal.UnreadDocuments":   "nothing is proposed from the report any more",
	"IntentImportProposal.Workers":           "nothing is proposed from the report any more",
	"IntentImportUnreadDocument.Machines":    "nothing is proposed from the report any more",
	// A save's guard: sent by the console, read by the hub.
	"ConfigImportSave.IntentVersion":       "a request body only the console sends",
	"ConfigImportSave.Form":                "a request body an API caller sends; the console does not ask for the settings form yet",
	"ConfigImportResolution.IntentVersion": "a request body only the console sends",
	"ConfigImportResolution.Take":          "a request body only the console sends",
	"ConfigImportResolution.AddMachines":   "a request body only the console sends",
	"ApplyPreviewed.MachineId":             "a request body only the console sends",
	"ApplyPreviewed.PreviewDigest":         "a request body only the console sends",
	"ConfigImportTake.Document":            "a request body only the console sends",
	"ConfigImportTake.Path":                "a request body only the console sends",
	"ConfigImportTake.MachineIds":          "a request body only the console sends",
	// The forms of a value in a report: decoded from the agent's JSON to be
	// checked, and answered as that JSON, never built field by field.
	"ClearValue.Text":    "decoded and checked, answered as the agent's JSON",
	"Digest.Algorithm":   "decoded and checked, answered as the agent's JSON",
	"Digest.Hex":         "decoded and checked, answered as the agent's JSON",
	"DigestValue.Digest": "decoded and checked, answered as the agent's JSON",
}

// generatedOnly are names of the generated server's own types, not of the
// contract.
func generatedOnly(name string) bool {
	for _, s := range []string{"Params", "RequestObject", "Response", "Body", "Create", "Request", "Replace", "Edit", "Error", "ServerInterfaceWrapper", "StdHTTPServerOptions", "strictHandler", "LoginCodeExchange", "IntentRevertChoice"} {
		if strings.Contains(name, s) {
			return true
		}
	}
	return false
}

func TestEveryAnsweredFieldIsSetSomewhere(t *testing.T) {
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedTypes | packages.NeedTypesInfo | packages.NeedSyntax, Dir: "../../.."}
	pkgs, err := packages.Load(cfg, "./internal/...", "./cmd/...")
	if err != nil {
		t.Fatal(err)
	}
	written := map[*types.Var]bool{}
	all := map[*types.Var]string{}
	mark := func(p *packages.Package, e ast.Expr) {
		if s, ok := e.(*ast.SelectorExpr); ok {
			if v, ok := p.TypesInfo.Uses[s.Sel].(*types.Var); ok {
				written[v] = true
			}
		}
	}
	for _, p := range pkgs {
		if len(p.Errors) > 0 {
			t.Fatalf("%s: %v", p.PkgPath, p.Errors)
		}
		switch {
		case p.PkgPath == server:
			sc := p.Types.Scope()
			for _, n := range sc.Names() {
				tn, ok := sc.Lookup(n).(*types.TypeName)
				if !ok || generatedOnly(n) {
					continue
				}
				if st, ok := tn.Type().Underlying().(*types.Struct); ok {
					for i := range st.NumFields() {
						if f := st.Field(i); f.Exported() && f.Name() != "Kind" {
							all[f] = n + "." + f.Name()
						}
					}
				}
			}
			continue
		case p.PkgPath == module+"/internal/api/client", strings.HasSuffix(p.PkgPath, "_test"), strings.Contains(p.PkgPath, "/conformance"):
			continue
		}
		for _, f := range p.Syntax {
			if strings.HasSuffix(p.Fset.Position(f.Pos()).Filename, "_test.go") {
				continue
			}
			ast.Inspect(f, func(nd ast.Node) bool {
				switch x := nd.(type) {
				case *ast.KeyValueExpr:
					if id, ok := x.Key.(*ast.Ident); ok {
						if v, ok := p.TypesInfo.Uses[id].(*types.Var); ok {
							written[v] = true
						}
					}
				case *ast.AssignStmt:
					for _, l := range x.Lhs {
						mark(p, l)
					}
				case *ast.IncDecStmt:
					mark(p, x.X)
				case *ast.UnaryExpr:
					if x.Op == token.AND {
						mark(p, x.X) // written through a pointer
					}
				}
				return true
			})
		}
	}
	var missing, stale []string
	for v, n := range all {
		why, listed := unset[n]
		switch {
		case !written[v] && !listed:
			missing = append(missing, n)
		case written[v] && listed:
			stale = append(stale, n+" ("+why+")")
		}
	}
	sort.Strings(missing)
	sort.Strings(stale)
	for _, n := range missing {
		t.Errorf("%s is in the contract and no code sets it: set it, or list it in unset with why", n)
	}
	for _, n := range stale {
		t.Errorf("%s is set now: take it off the unset list", n)
	}
	if len(all) < 100 {
		t.Errorf("only %d fields found: the generated package moved or the filter is wrong", len(all))
	}
}
