package upgrade

import (
	"go/ast"
	"go/types"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const module = "github.com/minosfleet/minosd"

// talosAPI says whether a package is one through which a machine is
// reached: the Talos client, its API and the state API of its resources.
func talosAPI(path string) bool {
	for _, p := range []string{
		"github.com/siderolabs/talos/pkg/machinery/client",
		"github.com/siderolabs/talos/pkg/machinery/api/",
		"github.com/cosi-project/runtime/pkg/state",
		"github.com/cosi-project/runtime/pkg/safe",
		"github.com/cosi-project/runtime/api/",
	} {
		if path == strings.TrimSuffix(p, "/") || strings.HasPrefix(path, p) {
			return true
		}
	}
	return false
}

// engineCalls are this package's uses of the Talos API: the client made
// from the mounted credential, its reads, and the three writes. A
// Kubernetes upgrade's fourth write, Configs.Apply, is not a call of the
// Talos API in this package: the command implements it with the apply
// engine's client.
var engineCalls = map[string]string{
	"github.com/siderolabs/talos/pkg/machinery/client/config.FromBytes":                                    "parses the credential",
	"github.com/siderolabs/talos/pkg/machinery/client.WithConfig":                                          "an option",
	"github.com/siderolabs/talos/pkg/machinery/client.WithContextName":                                     "an option",
	"github.com/siderolabs/talos/pkg/machinery/client.New":                                                 "makes the client",
	"github.com/siderolabs/talos/pkg/machinery/client.WithNode":                                            "names the machine",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Close":                                     "closes it",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).EtcdStatus":                                "MachineService/EtcdStatus: a member's own status",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).EtcdAlarmList":                             "MachineService/EtcdAlarmList: the alarms",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdStatusResponse).GetMessages":              "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdStatus).GetMemberStatus":                  "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetErrors":                  "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetLeader":                  "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetIsLearner":               "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdAlarmListResponse).GetMessages":           "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdAlarm).GetMemberAlarms":                   "getter",
	"github.com/cosi-project/runtime/pkg/safe.StateGetByID":                                                "state Get: the schematic, the platform, the security state",
	"github.com/cosi-project/runtime/pkg/state.IsNotFoundError":                                            "the class of an error",
	"github.com/cosi-project/runtime/pkg/safe.StateListAll":                                                "state List: the extensions (the schematic on 1.13)",
	"(*github.com/cosi-project/runtime/pkg/safe.List[T]).All":                                              "iterates a list already read",
	"(*github.com/cosi-project/runtime/pkg/safe.List[T]).Len":                                              "counts a list already read",
	"(github.com/siderolabs/talos/pkg/machinery/api/machine.MachineServiceClient).Read":                    "MachineService/Read of bootIDFile only",
	"(*github.com/siderolabs/talos/pkg/machinery/api/common.Data).GetMetadata":                             "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/common.Metadata).GetError":                            "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/common.Data).GetBytes":                                "getter",
	"(github.com/siderolabs/talos/pkg/machinery/api/machine.ImageServiceClient).Pull":                      "WRITE: pulls the verified installer, or a Kubernetes image by its tag",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ImageServicePullResponse).GetName":            "getter",
	"(github.com/siderolabs/talos/pkg/machinery/api/machine.LifecycleServiceClient).Upgrade":               "WRITE: installs it without a reboot",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.LifecycleServiceUpgradeResponse).GetProgress": "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.LifecycleServiceInstallProgress).GetResponse": "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Reboot":                                    "WRITE: reboots the machine",
}

// writes are the calls of engineCalls that change a machine, each used
// once, in talos.go.
var writes = []string{
	"(github.com/siderolabs/talos/pkg/machinery/api/machine.ImageServiceClient).Pull",
	"(github.com/siderolabs/talos/pkg/machinery/api/machine.LifecycleServiceClient).Upgrade",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Reboot",
}

// The package uses the Talos API through the calls on its list only, and
// its three writes once each, in talos.go: a new call, a read or a write,
// is read before it is added.
func TestTheEngineUsesTheListedTalosCalls(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo, Dir: "."}, ".")
	if err != nil || len(pkgs) != 1 || len(pkgs[0].Errors) > 0 {
		t.Fatalf("load: %v %v", err, pkgs)
	}
	p := pkgs[0]
	used := map[string]int{}
	for id, obj := range p.TypesInfo.Uses {
		fn, ok := obj.(*types.Func)
		if !ok || fn.Pkg() == nil || !talosAPI(fn.Pkg().Path()) {
			continue
		}
		name, file := fn.Origin().FullName(), filepath.Base(p.Fset.Position(id.Pos()).Filename)
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		used[name]++
		if _, ok := engineCalls[name]; !ok {
			t.Errorf("%s uses %s, which is not on the list", file, name)
		}
		if slices.Contains(writes, name) && file != "talos.go" {
			t.Errorf("the write %s is in %s, not talos.go", name, file)
		}
	}
	for _, w := range writes {
		if used[w] != 1 {
			t.Errorf("%s is used %d times, want once", w, used[w])
		}
	}
	var unused []string
	for name := range engineCalls {
		if used[name] == 0 {
			unused = append(unused, name)
		}
	}
	sort.Strings(unused)
	if len(unused) > 0 {
		t.Errorf("on the list and not used: %v", unused)
	}
}

// Nothing of the module imports the engine but the package of its
// Kubernetes side (internal/agent/nodes, which implements Nodes), the
// manifests sync (internal/agent/msync, which implements Manifests; the
// command imports it only in the build with the tag manage, which
// cmd/minosd-agent's TestTheEngineIsOnlyInTheManageBuild holds) and, in
// the build with the tag manage only, the agent's command, which runs
// upgrade requests in the manage mode (cmd/minosd-agent, upgrade_on.go):
// the observe build never holds it.
func TestNothingImportsTheEngine(t *testing.T) {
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
		command := false
		for _, p := range pkgs {
			if _, ok := p.Imports[module+"/internal/agent/upgrade"]; !ok {
				continue
			}
			switch {
			case p.PkgPath == module+"/internal/agent/nodes", p.PkgPath == module+"/internal/agent/msync":
			case p.PkgPath == module+"/cmd/minosd-agent" && tags == "manage":
				command = true
			default:
				t.Errorf("with tags %q, %s imports the engine", tags, p.PkgPath)
			}
		}
		if tags == "manage" && !command {
			t.Error("the manage build's command does not import the engine: the check is not looking")
		}
	}
}

// MachineService/Read takes any path: the engine's one request of it names
// the constant bootIDFile and nothing else.
func TestTheOneReadIsTheBootID(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo, Dir: "."}, ".")
	if err != nil || len(pkgs) != 1 {
		t.Fatalf("load: %v", err)
	}
	p := pkgs[0]
	found := 0
	for _, f := range p.Syntax {
		if strings.HasSuffix(p.Fset.Position(f.Pos()).Filename, "_test.go") {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.CompositeLit)
			if !ok || p.TypesInfo.TypeOf(lit) == nil || !strings.HasSuffix(p.TypesInfo.TypeOf(lit).String(), "api/machine.ReadRequest") {
				return true
			}
			found++
			if len(lit.Elts) != 1 {
				t.Errorf("a ReadRequest with %d fields", len(lit.Elts))
				return true
			}
			kv, ok := lit.Elts[0].(*ast.KeyValueExpr)
			if !ok || kv.Key.(*ast.Ident).Name != "Path" {
				t.Error("a ReadRequest that does not name its path")
				return true
			}
			if id, ok := kv.Value.(*ast.Ident); !ok || p.TypesInfo.Uses[id] != p.Types.Scope().Lookup("bootIDFile") {
				t.Errorf("a ReadRequest of another path than bootIDFile")
			}
			return true
		})
	}
	if found != 1 {
		t.Errorf("%d ReadRequests, want one", found)
	}
	if bootIDFile != "/proc/sys/kernel/random/boot_id" {
		t.Errorf("bootIDFile is %q", bootIDFile)
	}
}
