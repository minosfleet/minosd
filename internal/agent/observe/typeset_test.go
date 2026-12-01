package observe

// The Talos type set: which Talos resources, and which calls of the Talos
// machine API, the agent binary uses at all. The pin is three tests
// together: TestObserveMakesNoWriteCall holds the calls of this package to
// reads, TestTheAgentReachesTalosOnlyThroughObserve (cmd/minosd-agent)
// holds every other package of the agent away from the Talos client, and
// this one holds which resources and calls those are. A new resource type or a new
// call fails it, and must be reviewed for what it carries before it is
// added: a resource of Talos can hold the owner's arguments, environment or
// secrets (StaticPods, Manifests, KubeletSpec), and a call can
// mint a credential (Kubeconfig).

import (
	"go/types"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const (
	safePkg   = "github.com/cosi-project/runtime/pkg/safe"
	clientPkg = "github.com/siderolabs/talos/pkg/machinery/client"
	machinery = "github.com/siderolabs/talos/pkg/machinery/"
)

// talosResources are the resource types the agent reads, as the generic
// functions of the COSI state are instantiated with them.
var talosResources = map[string]string{
	"StateListAll[*cluster.Member]":        "the machines of the cluster",
	"StateGetByID[*runtime.MachineStatus]": "the stage of a machine and what keeps it from ready",
	"StateGetByID[*config.MachineConfig]":  "the machine configuration, redacted and allow-listed before anything leaves",
	"StateListAll[*k8s.StaticPodStatus]":   "the status of the control plane's static pods: Ready, images, restarts",
	"StateGetByID[*k8s.KubeletStatus]":     "the image of the kubelet (Talos 1.14 and later)",
	"StateGetByID[*k8s.NodeIP]":            "the kubelet's node IP: addresses only; used as a name only when it is one of the member's addresses",
	"StateListAll[*k8s.NodeStatus]":        "the labels of the machine's own node, read only when a layer of the intent selects by labels; annotations are not kept; nothing of it leaves the agent",
}

// talosCalls are the methods of the Talos client the agent uses. Each
// machine API call is one of them.
var talosCalls = map[string]string{
	"Close":          "closes the connection",
	"Version":        "MachineService/Version",
	"ServiceList":    "MachineService/ServiceList",
	"EtcdMemberList": "MachineService/EtcdMemberList",
	"EtcdStatus":     "MachineService/EtcdStatus: the version etcd reports",
}

// neverRead are named apart: whatever a later change puts on the lists
// above, these stay out.
var neverRead = []string{"*k8s.StaticPod]", "*k8s.Manifest]", "*k8s.KubeletSpec]", "*k8s.KubeletConfig]", "*k8s.ExtraManifestsConfig]", "*secrets."}
var neverCalled = []string{"Kubeconfig"}

// talosUses returns what the packages of this module reached from dir use
// of the Talos resources and of the Talos client.
func talosUses(t *testing.T, dir string) (resources, calls map[string]bool) {
	t.Helper()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
			packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps | packages.NeedModule,
		Dir: dir,
	}
	roots, err := packages.Load(cfg, ".")
	if err != nil || len(roots) == 0 {
		t.Fatalf("load: %v", err)
	}
	resources, calls = map[string]bool{}, map[string]bool{}
	qualifier := func(p *types.Package) string { return p.Name() }
	seen := map[string]bool{}
	var walk func(p *packages.Package)
	walk = func(p *packages.Package) {
		if seen[p.PkgPath] || !inModule(p.PkgPath) {
			return
		}
		seen[p.PkgPath] = true
		if p.TypesInfo == nil {
			t.Fatalf("package %s was loaded without its types", p.PkgPath)
		}
		for id, inst := range p.TypesInfo.Instances {
			fn, ok := p.TypesInfo.Uses[id].(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != safePkg {
				continue
			}
			var args []string
			for i := range inst.TypeArgs.Len() {
				args = append(args, types.TypeString(inst.TypeArgs.At(i), qualifier))
			}
			resources[fn.Name()+"["+strings.Join(args, ",")+"]"] = true
		}
		for _, obj := range p.TypesInfo.Uses {
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != clientPkg {
				continue
			}
			recv := fn.Signature().Recv()
			if recv == nil {
				continue
			}
			if ptr, ok := recv.Type().(*types.Pointer); ok {
				if named, ok := ptr.Elem().(*types.Named); ok && named.Obj().Name() == "Client" {
					calls[fn.Name()] = true
				}
			}
		}
		for _, imp := range p.Imports {
			walk(imp)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	return resources, calls
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// judgeTalos returns what is wrong with the uses found.
func judgeTalos(resources, calls map[string]bool) []string {
	var bad []string
	for _, r := range sortedKeys(resources) {
		for _, never := range neverRead {
			if strings.Contains(r, never) {
				bad = append(bad, r+" is a resource the agent never reads")
			}
		}
		if talosResources[r] == "" {
			bad = append(bad, r+" is not on the list of Talos resources the agent reads")
		}
	}
	for _, c := range sortedKeys(calls) {
		for _, never := range neverCalled {
			if c == never {
				bad = append(bad, c+" is a call the agent never makes")
			}
		}
		if talosCalls[c] == "" {
			bad = append(bad, c+" is not on the list of calls of the Talos client the agent makes")
		}
	}
	return bad
}

// The agent binary reads exactly the reviewed Talos resources and makes
// exactly the reviewed calls: not one more, and every one of them is used.
// This is the observe build: ApplyConfiguration, which only the manage
// build makes, would be a call more.
func TestTheAgentReadsTheReviewedTalosTypes(t *testing.T) {
	resources, calls := talosUses(t, "../../../cmd/minosd-agent")
	for _, b := range judgeTalos(resources, calls) {
		t.Error(b)
	}
	for _, r := range sortedKeys(talosResources) {
		if !resources[r] {
			t.Errorf("%s is on the list of Talos resources and the agent does not read it", r)
		}
	}
	for _, c := range sortedKeys(talosCalls) {
		if !calls[c] {
			t.Errorf("%s is on the list of Talos calls and the agent does not make it", c)
		}
	}
}

// The check sees a read of a resource it must refuse, and a call that mints
// a credential: a package that does both.
func TestTheTalosTypeCheckSeesForbiddenReads(t *testing.T) {
	resources, calls := talosUses(t, "testdata/forbidden")
	bad := judgeTalos(resources, calls)
	requireBad(t, bad,
		"StateListAll[*k8s.StaticPod] is a resource the agent never reads",
		"StateListAll[*k8s.Manifest] is a resource the agent never reads",
		"StateGetByID[*k8s.KubeletSpec] is a resource the agent never reads",
		"StateGetByID[*k8s.KubeletSpec] is not on the list of Talos resources the agent reads",
		"Kubeconfig is a call the agent never makes",
	)
}
