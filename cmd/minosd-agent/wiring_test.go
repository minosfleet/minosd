package main

import (
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/run"
)

const machineryClient = "github.com/siderolabs/talos/pkg/machinery/client"

// wiredFile is a file of the agent read as text, in every build: the build
// tags of the manage build are not applied, so its files are held too.
type wiredFile struct {
	name string
	f    *ast.File
	fset *token.FileSet
}

func wiredFiles(t *testing.T, dirs ...string) []wiredFile {
	t.Helper()
	var out []wiredFile
	for _, dir := range dirs {
		names, err := filepath.Glob(filepath.Join(dir, "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range names {
			if strings.HasSuffix(name, "_test.go") {
				continue
			}
			src, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			fset := token.NewFileSet()
			f, err := parser.ParseFile(fset, name, src, 0)
			if err != nil {
				t.Fatal(err)
			}
			out = append(out, wiredFile{name: name, f: f, fset: fset})
		}
	}
	return out
}

// text is the source text of an expression, as the parser read it.
func text(e ast.Expr) string {
	switch e := e.(type) {
	case *ast.Ident:
		return e.Name
	case *ast.SelectorExpr:
		return text(e.X) + "." + e.Sel.Name
	case *ast.CallExpr:
		return text(e.Fun) + "(...)"
	case *ast.UnaryExpr:
		return e.Op.String() + text(e.X)
	case *ast.CompositeLit:
		return text(e.Type) + "{...}"
	case *ast.FuncLit:
		return "func literal"
	}
	return "an expression"
}

// calledName is the name a call is made by: the function's own name, its
// package's or receiver's left out.
func calledName(call *ast.CallExpr) string {
	switch f := call.Fun.(type) {
	case *ast.Ident:
		return f.Name
	case *ast.SelectorExpr:
		return f.Sel.Name
	}
	return ""
}

// Every Talos client the agent opens is given the set of addresses this
// process learned, in both builds: the observe reader, the learner's own
// reader, the apply engine, the upgrade engine and the manifests sync. A
// client opened without it, or with nil, reaches Talos only through
// talos.default, and so not at all while the cluster's DNS is down.
func TestEveryTalosClientDialsTheLearnedAddresses(t *testing.T) {
	files := wiredFiles(t, ".",
		"../../internal/agent/observe", "../../internal/agent/apply",
		"../../internal/agent/upgrade", "../../internal/agent/msync")

	// The argument that carries the learned set, by the opener called and
	// the package the call is made in: anything else is a fault.
	carries := map[string]map[string]string{
		"minosd-agent": {"OpenTalos": "talosEndpoints"},
		"observe":      {"ClientOptions": "learned"},
		"apply":        {"OpenTalos": "learned", "ClientOptions": "learned"},
		"upgrade":      {"OpenTalos": "learned", "ClientOptions": "learned"},
		"msync":        {"openTalos": "cfg.TalosEndpoints", "ClientOptions": "learned"},
	}
	// How many of each the agent has: an opener that goes away, or one more
	// that nobody looked at, fails here first.
	want := map[string]int{
		"minosd-agent OpenTalos": 4, "observe ClientOptions": 1,
		"apply OpenTalos": 1, "apply ClientOptions": 1,
		"upgrade OpenTalos": 1, "upgrade ClientOptions": 1,
		"msync openTalos": 2, "msync ClientOptions": 1,
		"client.New": 4,
	}
	got := map[string]int{}
	var learnerSet, syncSet, learnerRuns, learnerFollows bool
	for _, wf := range files {
		pkg := filepath.Base(filepath.Dir(wf.name))
		if filepath.Dir(wf.name) == "." {
			pkg = "minosd-agent"
		}
		clientName := ""
		for _, imp := range wf.f.Imports {
			if p, _ := strconv.Unquote(imp.Path.Value); p == machineryClient {
				clientName = "client"
				if imp.Name != nil {
					clientName = imp.Name.Name
				}
			}
		}
		at := func(n ast.Node) string { return wf.fset.Position(n.Pos()).String() }
		ast.Inspect(wf.f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				name := calledName(n)
				if sel, ok := n.Fun.(*ast.SelectorExpr); ok && clientName != "" && text(sel.X) == clientName && sel.Sel.Name == "New" {
					got["client.New"]++
					opts, ok := n.Args[len(n.Args)-1].(*ast.CallExpr)
					if len(n.Args) != 2 || !ok || calledName(opts) != "ClientOptions" || !n.Ellipsis.IsValid() {
						t.Errorf("%s: a Talos client made with other options than ClientOptions(...)...", at(n))
					}
				}
				if arg, ok := carries[pkg][name]; ok {
					got[pkg+" "+name]++
					// OpenTalos takes the learned set fourth and the lister
					// of Nodes last (observe/sight.go); the rest take the
					// learned set last.
					idx := len(n.Args) - 1
					if name == "OpenTalos" {
						idx = 3
						nodes := map[string]string{"minosd-agent": "mountedNodes(...)", "apply": "nodes", "upgrade": "nodes"}[pkg]
						if len(n.Args) != 5 || text(n.Args[4]) != nodes {
							t.Errorf("%s: OpenTalos is not given the lister of Nodes %s last", at(n), nodes)
						}
					}
					if idx >= 0 && idx < len(n.Args) {
						if got := text(n.Args[idx]); got != arg {
							t.Errorf("%s: %s is given %s, not the learned set %s", at(n), name, got, arg)
						}
					}
				}
				if name == "runPod" && pkg == "minosd-agent" {
					learnerRuns = len(n.Args) > 1 && text(n.Args[1]) == "learner.Run"
				}
				if name == "newLearner" && pkg == "minosd-agent" {
					learnerFollows = len(n.Args) > 0 && text(n.Args[0]) == "agent.Status"
				}
			case *ast.CompositeLit:
				for _, e := range n.Elts {
					kv, ok := e.(*ast.KeyValueExpr)
					if !ok {
						continue
					}
					switch k := text(kv.Key); {
					case text(n.Type) == "observe.Learner" && k == "Endpoints":
						learnerSet = text(kv.Value) == "talosEndpoints"
					case text(n.Type) == "observe.Learner" && k == "Open":
						if text(kv.Value) != "openMounted" {
							t.Errorf("%s: the learner opens Talos through %s, not openMounted", at(kv), text(kv.Value))
						}
					case text(n.Type) == "msync.Config" && k == "TalosEndpoints":
						syncSet = text(kv.Value) == "talosEndpoints"
					}
				}
			}
			return true
		})
	}
	for _, k := range slices.Sorted(maps.Keys(want)) {
		if got[k] != want[k] {
			t.Errorf("%s: %d calls, want %d", k, got[k], want[k])
		}
	}
	if !learnerSet {
		t.Error("the learner does not keep talosEndpoints")
	}
	if !syncSet {
		t.Error("the manifests sync is not given talosEndpoints")
	}
	if !learnerRuns {
		t.Error("the pod does not run the learner (runPod is not given learner.Run)")
	}
	if !learnerFollows {
		t.Error("the learner does not follow this process's agent (newLearner is not given agent.Status)")
	}
}

// The learner of this process keeps the set every client dials, and reads
// nothing while the agent of this process says it has stopped.
func TestTheLearnerFollowsTheAgent(t *testing.T) {
	state := run.StateReporting
	l := newLearner(func() run.Status { return run.Status{State: state} }, nil)
	if l.Endpoints != talosEndpoints {
		t.Fatal("the learner keeps another set than the one every client dials")
	}
	if l.Stopped == nil || l.Stopped() {
		t.Fatal("the learner stops while the agent runs")
	}
	state = run.StateStopped
	if !l.Stopped() {
		t.Fatal("the learner reads on while the agent has stopped")
	}
}

// The agent is given both reads of its own Deployment, of this process's
// updater. Without Template a pod whose mode was switched off would act on;
// without OwnTemplate a pod whose update came to nothing would never serve
// again.
func TestTheAgentReadsItsOwnDeployment(t *testing.T) {
	want := map[string]string{"Update": "updater", "Template": "templateOf(updater)", "OwnTemplate": "ownTemplateOf(updater)"}
	found := 0
	for _, w := range wiredFiles(t, ".") {
		ast.Inspect(w.f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || text(lit.Type) != "run.Config" {
				return true
			}
			found++
			got := map[string]string{}
			for _, e := range lit.Elts {
				kv, ok := e.(*ast.KeyValueExpr)
				if !ok {
					continue
				}
				v := text(kv.Value)
				if call, ok := kv.Value.(*ast.CallExpr); ok && len(call.Args) == 1 {
					v = text(call.Fun) + "(" + text(call.Args[0]) + ")"
				}
				got[text(kv.Key)] = v
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s: the agent has %s %q, want %s", w.name, k, got[k], v)
				}
			}
			return true
		})
	}
	if found != 1 {
		t.Fatalf("%d agents built, want 1", found)
	}
}

// The Lease's holder is told what the agent says of itself: whether it
// retired, whether it may serve again, whether it yielded, whether it works
// on a request. Without Rejoin a
// pod retired by a mode switched off and back on would never serve again.
func TestTheLeaseHolderAsksTheAgent(t *testing.T) {
	want := map[string]string{"Retired": "agent.Retired", "Rejoin": "agent.Rejoin", "Yielded": "agent.Yielded", "Changing": "agent.Changing"}
	found := 0
	for _, w := range wiredFiles(t, ".") {
		ast.Inspect(w.f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || text(lit.Type) != "kube.Holder" {
				return true
			}
			found++
			got := map[string]string{}
			for _, e := range lit.Elts {
				if kv, ok := e.(*ast.KeyValueExpr); ok {
					got[text(kv.Key)] = text(kv.Value)
				}
			}
			for k, v := range want {
				if got[k] != v {
					t.Errorf("%s: the Lease's holder has %s %q, want %s", w.name, k, got[k], v)
				}
			}
			return true
		})
	}
	if found != 1 {
		t.Fatalf("%d Lease holders built in the agent, want 1", found)
	}
}

// The comparisons and the loop are given the one memory the engine has: with
// another, or none, a change made by hand around a save is overwritten
// unasked and nothing says so.
func TestTheComparisonsShareOneMemory(t *testing.T) {
	got := map[string]string{}
	for _, w := range wiredFiles(t, ".") {
		if w.name != "main.go" {
			continue
		}
		ast.Inspect(w.f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.CompositeLit:
				for _, e := range n.Elts {
					if kv, ok := e.(*ast.KeyValueExpr); ok && text(kv.Key) == "Memory" {
						got[text(n.Type)] = text(kv.Value)
					}
				}
			case *ast.CallExpr:
				if calledName(n) == "newEngine" {
					got["newEngine"] = text(n.Args[len(n.Args)-1])
				}
			}
			return true
		})
	}
	want := map[string]string{"compare.Pass": "memory", "run.Config": "memory", "newEngine": "memory"}
	if !maps.Equal(got, want) {
		t.Errorf("the memory is given to %v, want %v", got, want)
	}
}
