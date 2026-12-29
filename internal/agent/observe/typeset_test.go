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
// mint a credential (Kubeconfig, never; GenerateClientConfiguration, the
// agent's own short key in the form talos, listed by name).

import (
	"go/ast"
	"go/constant"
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
	"StateListAll[*cluster.Member]":             "the machines of the cluster",
	"StateGetByID[*runtime.MachineStatus]":      "the stage of a machine and what keeps it from ready",
	"StateGetByID[*config.MachineConfig]":       "the machine configuration, redacted and allow-listed before anything leaves",
	"StateListAll[*k8s.StaticPodStatus]":        "the status of the control plane's static pods: Ready, images; per container its restarts, a waiting reason of a closed list and whether its last exit failed, kept in the agent",
	"StateGetByID[*k8s.KubeletStatus]":          "the image of the kubelet (Talos 1.14 and later)",
	"StateGetByID[*k8s.NodeIP]":                 "the kubelet's node IP: addresses only; used as a name only when it is one of the member's addresses, and to tell one machine from another when two entries listed without discovery are answered by one",
	"StateGetByID[*k8s.Endpoint]":               "the addresses of the API servers (kube-apiserver in the namespace controlplane), only to reach Talos without the cluster's DNS; its host names are not read; nothing of it leaves the agent",
	"StateGetByID[*config.MachineType]":         "the machine's own type, asked of a machine listed from a Kubernetes Node when Talos discovery does not name every machine; nothing of it leaves the agent but the role",
	"StateListAll[*k8s.NodeStatus]":             "the labels of the machine's own node, read only when a layer of the intent selects by labels; annotations are not kept; nothing of it leaves the agent",
	"StateGetByID[*network.HostnameStatus]":     "the machine's host name, read only when a layer of the intent names its machine by keys; nothing of it leaves the agent",
	"StateListAll[*network.LinkStatus]":         "the MAC addresses of the machine's physical links, read only when a layer of the intent names its machine by keys; nothing else of a link is kept, and nothing of it leaves the agent",
	"StateGetByID[*k8s.Nodename]":               "the node name of the machine the agent runs on, in the form talos: the name of its process and of the Kubernetes certificate it signs itself (talosaccess); it leaves the agent only as that name",
	"StateGetByID[*hardware.SystemInformation]": "the machine's system serial number, read only when a layer of the intent names its machine by keys; never its UUID; nothing of it leaves the agent",
}

// talosCalls are the methods of the Talos client the agent uses. Each
// machine API call is one of them.
var talosCalls = map[string]string{
	"Close":          "closes the connection",
	"Version":        "MachineService/Version",
	"ServiceList":    "MachineService/ServiceList",
	"EtcdMemberList": "MachineService/EtcdMemberList",
	"EtcdStatus":     "MachineService/EtcdStatus: the version etcd reports",
	// The form talos only: the agent's own key, over machined's socket.
	"GenerateClientConfiguration": "MachineService/GenerateClientConfiguration: the agent's own key, of the one role and life of talosaccess's constants (held by its own static tests), kept in memory; it changes no machine",
	// A method of a gRPC client of the machinery's API, called through the
	// client's embedded field, is named with its interface.
	"MachineServiceClient.SystemStat": "MachineService/SystemStat: boot_time only, the counters are dropped",
	"MachineServiceClient.Read":       "MachineService/Read of the one file " + kernelReleaseFile + " (readPaths holds the path to it)",
}

// pinnedIDs are the resource types read by id whose id is held too: a
// type that holds more than one resource the agent must tell apart. Of
// k8s.Endpoint only the API servers' addresses are read, never the
// discovered endpoints, which come from the machines' own words.
var pinnedIDs = map[string]string{"*k8s.Endpoint": "kube-apiserver"}

// byIDOf returns the identifier and the type argument of fun when it is
// safe.StateGetByID instantiated with one type, written in place.
func byIDOf(info *types.Info, fun ast.Expr, qualifier types.Qualifier) (*ast.Ident, string) {
	switch f := fun.(type) {
	case *ast.IndexExpr:
		fun = f.X
	case *ast.IndexListExpr:
		fun = f.X
	}
	var id *ast.Ident
	switch f := fun.(type) {
	case *ast.Ident:
		id = f
	case *ast.SelectorExpr:
		id = f.Sel
	default:
		return nil, ""
	}
	inst, ok := info.Instances[id]
	fn, isFn := info.Uses[id].(*types.Func)
	if !ok || !isFn || fn.Pkg() == nil || fn.Pkg().Path() != safePkg || fn.Name() != "StateGetByID" || inst.TypeArgs.Len() != 1 {
		return nil, ""
	}
	return id, types.TypeString(inst.TypeArgs.At(0), qualifier)
}

// readPaths are the paths the agent may pass to the client's Read: a call
// with any other path, or a path that is not a constant, fails.
var readPaths = map[string]bool{kernelReleaseFile: true}

// neverRead are named apart: whatever a later change puts on the lists
// above, these stay out.
var neverRead = []string{"*k8s.StaticPod]", "*k8s.Manifest]", "*k8s.KubeletSpec]", "*k8s.KubeletConfig]", "*k8s.ExtraManifestsConfig]", "*secrets."}
var neverCalled = []string{"Kubeconfig", "MachineServiceClient.Kubeconfig"}

// talosUses returns what the packages of this module reached from dir use
// of the Talos resources and of the Talos client.
func talosUses(t *testing.T, dir string) (resources, calls map[string]bool) {
	resources, calls, _ = talosUsesAndReads(t, dir)
	return resources, calls
}

// talosUsesAndReads is talosUses with the paths given to the client's Read:
// each constant path, or "a path that is not a constant".
func talosUsesAndReads(t *testing.T, dir string) (resources, calls, reads map[string]bool) {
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
	resources, calls, reads = map[string]bool{}, map[string]bool{}, map[string]bool{}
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
			if !ok || fn.Pkg() == nil {
				continue
			}
			recv := fn.Signature().Recv()
			if recv == nil {
				continue
			}
			if strings.HasPrefix(fn.Pkg().Path(), machinery+"api/") && types.IsInterface(recv.Type()) {
				if named, ok := recv.Type().(*types.Named); ok {
					calls[named.Obj().Name()+"."+fn.Name()] = true
				}
				continue
			}
			if fn.Pkg().Path() != clientPkg {
				continue
			}
			if ptr, ok := recv.Type().(*types.Pointer); ok {
				if named, ok := ptr.Elem().(*types.Named); ok && named.Obj().Name() == "Client" {
					calls[fn.Name()] = true
				}
			}
		}
		// Every use of a Read of the client or of its gRPC field is judged
		// where it is called in place; any other use (a method value, a
		// call that passes a function's results) fails closed.
		isRead := func(fn *types.Func) bool {
			return fn.Pkg() != nil && fn.Name() == "Read" && fn.Signature().Recv() != nil &&
				(fn.Pkg().Path() == clientPkg || fn.Pkg().Path() == machinery+"api/machine")
		}
		judged := map[*ast.Ident]bool{}
		// The resources read by id whose id is pinned: a read of such a
		// type is judged where it is called, with its id a constant.
		pinned := map[*ast.Ident]bool{}
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, typ := byIDOf(p.TypesInfo, call.Fun, qualifier); id != nil && pinnedIDs[typ] != "" {
					pinned[id] = true
					var arg ast.Expr
					if len(call.Args) == 3 {
						arg = call.Args[2]
					}
					tv, ok := p.TypesInfo.Types[arg]
					switch {
					case arg == nil || !ok || tv.Value == nil || tv.Value.Kind() != constant.String:
						resources["StateGetByID["+typ+"] of an id that is not a constant"] = true
					case constant.StringVal(tv.Value) != pinnedIDs[typ]:
						resources["StateGetByID["+typ+"] of the id "+constant.StringVal(tv.Value)] = true
					}
					return true
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok {
					return true
				}
				fn, ok := p.TypesInfo.Uses[sel.Sel].(*types.Func)
				if !ok || !isRead(fn) {
					return true
				}
				judged[sel.Sel] = true
				if len(call.Args) != 2 {
					reads["a Read whose arguments are not written in place"] = true
					return true
				}
				var path ast.Expr
				switch fn.Pkg().Path() {
				case clientPkg:
					path = call.Args[1]
				default:
					// The request must be written in place, with its path.
					if u, ok := call.Args[1].(*ast.UnaryExpr); ok {
						if lit, ok := u.X.(*ast.CompositeLit); ok {
							for _, e := range lit.Elts {
								if kv, ok := e.(*ast.KeyValueExpr); ok {
									if k, ok := kv.Key.(*ast.Ident); ok && k.Name == "Path" {
										path = kv.Value
									}
								}
							}
						}
					}
				}
				if path == nil {
					reads["a request not written in place"] = true
					return true
				}
				if tv, ok := p.TypesInfo.Types[path]; ok && tv.Value != nil && tv.Value.Kind() == constant.String {
					reads[constant.StringVal(tv.Value)] = true
				} else {
					reads["a path that is not a constant"] = true
				}
				return true
			})
		}
		for id, obj := range p.TypesInfo.Uses {
			if fn, ok := obj.(*types.Func); ok && isRead(fn) && !judged[id] {
				reads["a Read used other than called in place"] = true
			}
		}
		for id, inst := range p.TypesInfo.Instances {
			fn, ok := p.TypesInfo.Uses[id].(*types.Func)
			if !ok || fn.Pkg() == nil || fn.Pkg().Path() != safePkg || fn.Name() != "StateGetByID" || inst.TypeArgs.Len() != 1 {
				continue
			}
			if typ := types.TypeString(inst.TypeArgs.At(0), qualifier); pinnedIDs[typ] != "" && !pinned[id] {
				resources["StateGetByID["+typ+"] used other than called in place"] = true
			}
		}
		for _, imp := range p.Imports {
			walk(imp)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	return resources, calls, reads
}

// judgeReads returns what is wrong with the paths given to Read.
func judgeReads(reads map[string]bool) []string {
	var bad []string
	for _, r := range sortedKeys(reads) {
		if !readPaths[r] {
			bad = append(bad, "Read of "+r)
		}
	}
	return bad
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
	resources, calls, reads := talosUsesAndReads(t, "../../../cmd/minosd-agent")
	for _, b := range append(judgeTalos(resources, calls), judgeReads(reads)...) {
		t.Error(b)
	}
	if !reads[kernelReleaseFile] {
		t.Errorf("the agent does not read %s", kernelReleaseFile)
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
	resources, calls, reads := talosUsesAndReads(t, "testdata/forbidden")
	bad := append(judgeTalos(resources, calls), judgeReads(reads)...)
	requireBad(t, bad,
		"StateListAll[*k8s.StaticPod] is a resource the agent never reads",
		"StateListAll[*k8s.Manifest] is a resource the agent never reads",
		"StateGetByID[*k8s.KubeletSpec] is a resource the agent never reads",
		"StateGetByID[*k8s.KubeletSpec] is not on the list of Talos resources the agent reads",
		"Kubeconfig is a call the agent never makes",
		"MachineServiceClient.Kubeconfig is a call the agent never makes",
		"Read of /etc/shadow",
		"Read of /etc/kubernetes/kubelet.conf",
		"Read of a path that is not a constant",
		"Read of a Read used other than called in place",
		"Read of a Read whose arguments are not written in place",
		"Read of a request not written in place",
		"StateGetByID[*k8s.Endpoint] of the id discovery is not on the list of Talos resources the agent reads",
		"StateGetByID[*k8s.Endpoint] of an id that is not a constant is not on the list of Talos resources the agent reads",
		"StateGetByID[*k8s.Endpoint] used other than called in place is not on the list of Talos resources the agent reads",
	)
}
