package apply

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

// syncCalls are the manifests sync's uses of the Talos client: the client
// made from the mounted credential, aimed at one node, and closed. Its
// reads (the Manifest resources, and the pre-checks' static pods and
// kubelet specs) are the go-kubernetes and Talos library code it hands the
// client's COSI state to, which only gets and lists; it calls nothing of
// the Talos API itself.
var syncCalls = map[string]bool{
	"github.com/siderolabs/talos/pkg/machinery/client/config.FromBytes": true,
	"github.com/siderolabs/talos/pkg/machinery/client.New":              true,
	"github.com/siderolabs/talos/pkg/machinery/client.WithNode":         true,
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Close":  true,
}

// engineCalls are this package's uses of the Talos client: the client made
// from the mounted credential (its options are observe.ClientOptions,
// reviewed with the observe reads), closed, and the one write.
var engineCalls = map[string]string{
	"github.com/siderolabs/talos/pkg/machinery/client/config.FromBytes":                               "parses the credential",
	"github.com/siderolabs/talos/pkg/machinery/client.New":                                            "makes the client",
	"github.com/siderolabs/talos/pkg/machinery/client.WithNode":                                       "names the machine",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Close":                                "closes it",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).ApplyConfiguration":                   "THE WRITE",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ApplyConfigurationResponse).GetMessages": "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.ApplyConfiguration).GetMode":             "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).EtcdStatus":                           "MachineService/EtcdStatus: a member's own status",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).EtcdAlarmList":                        "MachineService/EtcdAlarmList: reads the alarms",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdStatusResponse).GetMessages":         "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdStatus).GetMemberStatus":             "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetErrors":             "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetLeader":             "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdMemberStatus).GetIsLearner":          "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdAlarmListResponse).GetMessages":      "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.EtcdAlarm).GetMemberAlarms":              "getter",
	"github.com/cosi-project/runtime/pkg/safe.StateGetByID":                                           "state Get: the stored configuration",
	"github.com/cosi-project/runtime/pkg/state.IsNotFoundError":                                       "the class of an error",
	"github.com/cosi-project/runtime/pkg/safe.StateListAll":                                           "state List: the static pods' statuses",
	"(*github.com/cosi-project/runtime/pkg/safe.List[T]).All":                                         "iterates a list already read",
}

// formTalosCalls are the uses of the Talos API by the form talos and
// talosaccess: the client of machined's socket and of the own apid, the
// mint of the agent's own key with the getters of its answer, and the
// reads of the own machine's configuration and node name. None writes.
var formTalosCalls = map[string]string{
	"github.com/siderolabs/talos/pkg/machinery/client.New":                                                     "makes a client",
	"github.com/siderolabs/talos/pkg/machinery/client.WithUnixSocket":                                          "an option: machined's socket",
	"github.com/siderolabs/talos/pkg/machinery/client.WithGRPCDialOptions":                                     "an option: how the client dials",
	"github.com/siderolabs/talos/pkg/machinery/client.WithEndpoints":                                           "an option: the own apid",
	"github.com/siderolabs/talos/pkg/machinery/client.WithTLSConfig":                                           "an option: the agent's TLS client, its key in memory",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).Close":                                         "closes it",
	"(*github.com/siderolabs/talos/pkg/machinery/client.Client).GenerateClientConfiguration":                   "MachineService/GenerateClientConfiguration: mints the agent's own key; it changes no machine",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfigurationResponse).GetMessages": "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfiguration).GetCa":               "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfiguration).GetCrt":              "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfiguration).GetKey":              "getter",
	"(*github.com/siderolabs/talos/pkg/machinery/api/machine.GenerateClientConfiguration).GetTalosconfig":      "getter",
	"github.com/cosi-project/runtime/pkg/safe.StateGetByID":                                                    "state Get: the machine's configuration and its node name",
}

const theWrite = "(*github.com/siderolabs/talos/pkg/machinery/client.Client).ApplyConfiguration"

type found struct {
	pkg, name, file string
}

// reached loads the agent's command with every package of this module it
// reaches, and returns every use of the Talos API in their non-test code,
// and the module's packages.
func reached(t *testing.T, dir string) ([]found, map[string]*packages.Package) {
	t.Helper()
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
		packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps, Dir: dir, BuildFlags: []string{"-tags=manage"}}
	roots, err := packages.Load(cfg, ".")
	if err != nil || len(roots) != 1 {
		t.Fatalf("load: %v", err)
	}
	var out []found
	seen := map[string]*packages.Package{}
	var walk func(p *packages.Package)
	walk = func(p *packages.Package) {
		if seen[p.PkgPath] != nil || !(p.PkgPath == module || strings.HasPrefix(p.PkgPath, module+"/")) {
			return
		}
		seen[p.PkgPath] = p
		if len(p.Errors) > 0 || p.TypesInfo == nil {
			t.Fatalf("%s does not type-check: %v", p.PkgPath, p.Errors)
		}
		for id, obj := range p.TypesInfo.Uses {
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil || !talosAPI(fn.Pkg().Path()) {
				continue
			}
			out = append(out, found{pkg: p.PkgPath, name: fn.Origin().FullName(), file: filepath.Base(p.Fset.Position(id.Pos()).Filename)})
		}
		for _, imp := range p.Imports {
			walk(imp)
		}
	}
	walk(roots[0])
	return out, seen
}

// Six packages of the agent reach a machine: observe, whose no-write
// test holds it to reads; the form talos and talosaccess, which observe's
// TestTheTalosFormMakesNoWrite holds to reads; the upgrade engine, held to its own list; the
// manifests sync, held to syncCalls, none of which writes; and this one,
// which writes through one call in talos.go. All but observe are made only
// in the manage mode.
func TestOnlyTheEngineWritesToAMachine(t *testing.T) {
	uses, pkgs := reached(t, "../../../cmd/minosd-agent")
	if pkgs[module+"/internal/agent/apply"] == nil || pkgs[module+"/internal/agent/observe"] == nil {
		t.Fatal("the agent's command does not reach the engine and observe: the check is not looking")
	}
	writes := 0
	inEngine := 0
	formTalosUsed := map[string]bool{}
	for _, u := range uses {
		switch u.pkg {
		case module + "/internal/agent/observe":
			// Held to its list of reads by its own no-write test.
		case module + "/internal/agent/upgrade":
			// The upgrade engine: held to its own list of calls, its three
			// writes in its talos.go, by TestTheEngineUsesTheListedTalosCalls.
		case module + "/internal/agent/talosaccess", module + "/internal/agent/form/talos":
			// The form talos and its access: the agent's own key minted over
			// machined's socket, and the reads of its own machine. Here, in
			// the manage build, each use is held to its list of reads, and
			// the write is refused whatever file holds it; observe's
			// TestTheTalosFormMakesNoWrite holds them to reads besides, in
			// both builds.
			if u.name == theWrite {
				t.Errorf("%s (%s) applies a machine configuration: only the engine writes", u.pkg, u.file)
			} else if formTalosCalls[u.name] == "" {
				t.Errorf("%s (%s) uses %s, which is not on the list of the form talos's reads", u.pkg, u.file, u.name)
			}
			formTalosUsed[u.name] = true
		case module + "/internal/agent/msync":
			// The manifests sync, made in the manage mode only: held to
			// syncCalls, none of which writes.
			if !syncCalls[u.name] {
				t.Errorf("the manifests sync's %s uses %s, which is not on its list", u.file, u.name)
			}
		case module + "/internal/agent/apply":
			inEngine++
			if _, ok := engineCalls[u.name]; !ok {
				t.Errorf("%s uses %s, which is not on its list", u.file, u.name)
			}
			if u.name == theWrite {
				writes++
				if u.file != "talos.go" {
					t.Errorf("the write is in %s, not talos.go", u.file)
				}
			}
		default:
			t.Errorf("%s (%s) reaches the Talos API through %s: only observe reads and only the engine writes", u.pkg, u.file, u.name)
		}
	}
	for name := range formTalosCalls {
		if !formTalosUsed[name] {
			t.Errorf("%s is on the list of the form talos's reads and is not used", name)
		}
	}
	for name := range engineCalls {
		used := false
		for _, u := range uses {
			used = used || (u.pkg == module+"/internal/agent/apply" && u.name == name)
		}
		if !used {
			t.Errorf("%s is on the engine's list and not used: the list is out of date", name)
		}
	}
	for name := range syncCalls {
		used := false
		for _, u := range uses {
			used = used || (u.pkg == module+"/internal/agent/msync" && u.name == name)
		}
		if !used {
			t.Errorf("%s is on the sync's list and not used: the list is out of date", name)
		}
	}
	if writes != 1 {
		t.Errorf("ApplyConfiguration is used %d times, want once", writes)
	}
	if inEngine < 6 {
		t.Errorf("only %d uses of the Talos API found in the engine: the check is not looking", inEngine)
	}
}

// Talos, the engine's way to a machine, is observe's reads, five reads of
// its own and Apply.
func TestTheEnginesTalosIsTheReadsAndApply(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedTypes | packages.NeedName, Dir: "."}, ".")
	if err != nil || len(pkgs) != 1 {
		t.Fatalf("load: %v", err)
	}
	iface := pkgs[0].Types.Scope().Lookup("Talos").Type().Underlying().(*types.Interface)
	var got []string
	for i := range iface.NumMethods() {
		got = append(got, iface.Method(i).Name())
	}
	sort.Strings(got)
	want := []string{"APIServerPort", "ActiveVersion", "Apply", "BootTime", "Close", "EtcdMemberHealthy", "EtcdMembers", "EtcdStatus", "KernelRelease", "KubeletImage", "MachineConfig", "MachineStatus", "Members", "NodeIP", "Services", "StaticPodStatuses", "StaticPods", "StoredConfig", "Version"}
	if !slices.Equal(got, want) {
		t.Errorf("Talos has %v, want %v", got, want)
	}
}

// The engine is imported by the agent's command, in its manage build only,
// and by nothing else of the module, so that no other way leads to its
// write; without the tag nothing imports it.
func TestOnlyTheCommandImportsTheEngine(t *testing.T) {
	importers := func(tags string) []string {
		t.Helper()
		cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports, Dir: "../../.."}
		if tags != "" {
			cfg.BuildFlags = []string{"-tags=" + tags}
		}
		pkgs, err := packages.Load(cfg, module+"/...")
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if len(pkgs) < 20 {
			t.Errorf("only %d packages loaded: the check is not looking", len(pkgs))
		}
		var out []string
		for _, p := range pkgs {
			if _, ok := p.Imports[module+"/internal/agent/apply"]; ok {
				out = append(out, p.PkgPath)
			}
		}
		return out
	}
	if got := importers("manage"); !slices.Equal(got, []string{module + "/cmd/minosd-agent"}) {
		t.Errorf("with the tag manage the engine is imported by %v; only the agent's command may import it", got)
	}
	if got := importers(""); len(got) != 0 {
		t.Errorf("without the tag the engine is imported by %v; nothing may import it", got)
	}
}

// The engine reaches gRPC for the names of its status codes only.
func TestTheEnginesGRPCIsCodesAndStatus(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedImports, Dir: "."}, ".")
	if err != nil || len(pkgs) != 1 {
		t.Fatalf("load: %v", err)
	}
	var grpc []string
	for imp := range pkgs[0].Imports {
		if imp == "google.golang.org/grpc" || strings.HasPrefix(imp, "google.golang.org/grpc/") {
			grpc = append(grpc, imp)
		}
	}
	sort.Strings(grpc)
	if !slices.Equal(grpc, []string{"google.golang.org/grpc/codes", "google.golang.org/grpc/status"}) {
		t.Errorf("the engine imports %v of gRPC; only codes and status", grpc)
	}
}
