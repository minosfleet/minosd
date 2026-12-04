package nodes

import (
	"go/types"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const module = "github.com/minosfleet/minosd"

// kubeCalls are this package's uses of client-go: the reads and the two
// writes the manage mode's ClusterRole allows, and nothing else. The verbs
// of the ClusterRole (internal/attach, TestTheManageSwitch) are the verbs
// of this list: nodes list and patch, pods list, pods/eviction create.
var kubeCalls = map[string]string{
	"(k8s.io/client-go/kubernetes.Interface).CoreV1":                          "selects the core group; no request",
	"(k8s.io/client-go/kubernetes.Interface).PolicyV1":                        "selects the policy group; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodesGetter).Nodes":           "selects Nodes; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PodsGetter).Pods":             "selects the Pods of a namespace (all); no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).List":          "nodes list: finds the machine's node by its address",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).Patch":         "WRITE nodes patch: spec.unschedulable only",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PodInterface).List":           "pods list: the pods of the node",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.EvictionsGetter).Evictions": "selects the evictions of a namespace; no request",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.EvictionExpansion).Evict":   "WRITE pods/eviction create: one pod, by its UID",
}

// writes are the calls of kubeCalls that change the cluster, each used
// once, in nodes.go.
var writes = []string{
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).Patch",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.EvictionExpansion).Evict",
}

// The package reaches Kubernetes through the calls on its list only, and
// its two writes once each, in nodes.go: no delete, no update, no create
// of anything but an eviction. A new call, a read or a write, is read
// before it is added, together with the ClusterRole that would allow it.
func TestTheNodesUseTheListedKubernetesCalls(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo, Dir: "."}, ".")
	if err != nil || len(pkgs) != 1 || len(pkgs[0].Errors) > 0 {
		t.Fatalf("load: %v %v", err, pkgs)
	}
	p := pkgs[0]
	used := map[string]int{}
	for id, obj := range p.TypesInfo.Uses {
		fn, ok := obj.(*types.Func)
		if !ok || fn.Pkg() == nil || !strings.HasPrefix(fn.Pkg().Path(), "k8s.io/client-go/") {
			continue
		}
		name, file := fn.Origin().FullName(), filepath.Base(p.Fset.Position(id.Pos()).Filename)
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		used[name]++
		if _, ok := kubeCalls[name]; !ok {
			t.Errorf("%s uses %s, which is not on the list", file, name)
		}
		if slices.Contains(writes, name) && file != "nodes.go" {
			t.Errorf("the write %s is in %s, not nodes.go", name, file)
		}
	}
	for _, w := range writes {
		if used[w] != 1 {
			t.Errorf("%s is used %d times, want once", w, used[w])
		}
	}
	var unused []string
	for name := range kubeCalls {
		if used[name] == 0 {
			unused = append(unused, name)
		}
	}
	sort.Strings(unused)
	if len(unused) > 0 {
		t.Errorf("on the list and not used: %v", unused)
	}
	// No other way to the network, a file or a process.
	for _, imp := range p.Types.Imports() {
		switch imp.Path() {
		case "net", "net/http", "os", "os/exec", "syscall", "unsafe", "reflect", "k8s.io/client-go/rest", "k8s.io/client-go/dynamic":
			t.Errorf("the package imports %s", imp.Path())
		}
	}
}

// The observe build of the agent never reaches this package, whatever the
// manage build does: its code changes nodes. Nothing imports it yet in any
// build; the manage build's command will, when the agent runs upgrade
// requests, and then only that build.
func TestTheObserveBuildNeverReachesTheNodes(t *testing.T) {
	const self = module + "/internal/agent/nodes"
	for _, tags := range []string{"", "manage"} {
		cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports, Dir: "../../.."}
		if tags != "" {
			cfg.BuildFlags = []string{"-tags=" + tags}
		}
		pkgs, err := packages.Load(cfg, module+"/...")
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if len(pkgs) < 20 {
			t.Fatalf("only %d packages loaded: the check is not looking", len(pkgs))
		}
		for _, p := range pkgs {
			if _, ok := p.Imports[self]; ok {
				t.Errorf("with tags %q, %s imports the nodes package", tags, p.PkgPath)
			}
		}
	}
	// The observe command, with everything it reaches.
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Dir: "../../../cmd/minosd-agent"}
	roots, err := packages.Load(cfg, ".")
	if err != nil || len(roots) != 1 {
		t.Fatalf("load the agent: %v", err)
	}
	seen := 0
	packages.Visit(roots, func(p *packages.Package) bool {
		seen++
		if p.PkgPath == self || p.PkgPath == module+"/internal/agent/upgrade" {
			t.Errorf("the observe build of the agent reaches %s", p.PkgPath)
		}
		return true
	}, nil)
	if seen < 50 {
		t.Fatalf("only %d packages reached from the agent: the check is not looking", seen)
	}
}
