package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
	"golang.org/x/tools/go/packages"

	"github.com/minosfleet/minosd/internal/agent/form"
	"github.com/minosfleet/minosd/internal/agent/kube"
	"github.com/minosfleet/minosd/internal/agent/run"
)

const module = "github.com/minosfleet/minosd"

// agentPackages are the packages of this module that the agent's binary
// is made of, each with what it is there for. A package that is not here
// has not been read as part of the agent: nothing of the hub is.
var agentPackages = map[string]string{
	"cmd/minosd-agent":                               "the command",
	"internal/agent/run":                             "the loop",
	"internal/agent/kube":                            "the agent's Secret for the hub and its Lease",
	"internal/agent/form":                            "what the agent takes from where it runs, as interfaces: it calls nothing; held to reads by TestTheFormsMakeNoWriteCall",
	"internal/agent/form/pod":                        "the agent's form in a pod: it puts together what kube, observe and clusterca make, imports no way out of the process itself, and is held to reads by TestTheFormsMakeNoWriteCall",
	"internal/agent/form/talos":                      "the agent's form in a container that Talos runs: its directory, its derived digest key, the cluster's CA and the node name read through talosaccess, the proxy of its environment, the process kept from core files and /proc; held to reads by TestTheFormsMakeNoWriteCall and TestTheTalosFormMakesNoWrite",
	"internal/agent/talosaccess":                     "the agent's short-lived access in the form talos: the key minted over machined's socket, the Kubernetes certificate it signs itself, in memory; its roles and lives are its constants (its own static tests) and it is held to reads by TestTheTalosFormMakesNoWrite",
	"internal/agent/observe":                         "the reads of the cluster; held to reads by its own test, TestObserveMakesNoWriteCall",
	"internal/agentdocs":                             "the closed list of the agent's own documents in a machine configuration and the split of a configuration into the owner's part and ours: Talos's loader and encoder, in memory; it reaches nothing",
	"internal/agent/allowlist":                       "what may leave in clear",
	"internal/agent/livelist":                        "the fields the manage mode may change: data, no call",
	"internal/agent/handover":                        "the cause an apply run is left to the next session with: one error value, the standard library only",
	"internal/link/settingrule":                      "the rule of a setting's value in clear: the standard library only",
	"internal/agent/report":                          "a snapshot in the form of the link",
	"internal/agent/compare":                         "the comparison with the owner's intent; reaches machines only through observe's reader, held by its own test, TestTheComparisonWritesNothing",
	"internal/agent/apply":                           "the manage mode's engine and the agent update (the one patch of the agent's own Deployment): only in the build with the tag manage (TestTheEngineIsOnlyInTheManageBuild), built there only with --mode=manage (TestTheObserveModeBuildsNoEngine); the only writer of a machine's configuration, the upgrade engine's Kubernetes changes included (they go through its client), held by TestOnlyTheEngineWritesToAMachine",
	"internal/agentimage":                            "the form of the agent's image, for its Hello and the update: the standard library only",
	"internal/agent/signature":                       "the check of an update's, an installer's and the Kubernetes images' signatures, offline against the Sigstore root built in: only in the build with the tag manage, imported by the engines' packages only",
	"internal/agent/upgrade":                         "the upgrade engine: only in the build with the tag manage (TestTheEngineIsOnlyInTheManageBuild), built there only with --mode=manage (TestTheObserveModeBuildsNoUpgrader); its three Talos calls that write to a machine are held by its own test, TestTheEngineUsesTheListedTalosCalls, and its fourth, Configs.Apply, is the apply engine's client (kubeconfigs_on.go, TestTheKubernetesConfigsUseTheApplyModes)",
	"internal/agent/nodes":                           "the cordon and drain of the upgrade engine, and the read of a control plane's Node role for the gates of both engines, on the manage mode's ClusterRole: only in the build with the tag manage; its two writes are held by its own test, TestTheNodesUseTheListedKubernetesCalls",
	"internal/agent/readyz":                          "the engines' read of a control plane's API server: one GET of /readyz at the machine's own address, as the agent's account, the certificate checked against the cluster's CA; only in the build with the tag manage",
	"internal/agent/apigate":                         "what the apply and upgrade engines' gates share of that read: the port of a machine's configuration, one bounded read through the reader they are given, the log's memory; it dials nothing; only in the build with the tag manage",
	"internal/agent/msync":                           "the sync of the bootstrap manifests that ends a Kubernetes upgrade, and its checks before one: only in the build with the tag manage (TestTheEngineIsOnlyInTheManageBuild); it reads Talos's Manifest, StaticPod and KubeletSpec resources and applies the manifests through go-kubernetes's server-side apply, on the manage mode's ClusterRole",
	"internal/ocisig":                                "the bounded read of an image's digest and signatures from its registry, for the upgrade engine's installer and Kubernetes images: only in the build with the tag manage",
	"internal/intent":                                "the paths of an intent, the table of kinds and the fixed messages, shared with the hub; it reaches nothing",
	"internal/intent/wholeimport":                    "the rendering of an intent of the whole form and its comparison with a machine, shared with the hub; it reaches nothing",
	"internal/intent/settingsmerge":                  "the merge of an intent's settings parts, narrower over broader, shared with the hub; YAML in memory, it reaches nothing",
	"internal/link/linkclient":                       "the agent's end of the link",
	"internal/machinekeys":                           "the form of a machine's keys and how they match, in memory: the standard library only",
	"internal/talosbase":                             "Talos's generated base and a configuration's difference from it, for a config import's settings: Talos's generator, patcher and loader, in memory; it reaches nothing",
	"internal/link/clusterca":                        "the name of the agent's own cluster: the digest of the CA certificates in its pod's file, shared with minosctl; the standard library only",
	"internal/link/content":                          "the bounds and the form of what a chunk may carry, shared with the hub; it reaches nothing",
	"internal/link/intentanswer":                     "the bound of one answer to the agent's read of the intent and how its size is counted, shared with the hub; it reaches nothing",
	"internal/link/linkv1alpha1":                     "the generated protocol",
	"internal/link/linkv1alpha1/linkv1alpha1connect": "the generated client of the protocol",
	"internal/pki":                                   "the agent's key and certificate request",
	"internal/talosline":                             "the supported Talos lines and the form of a version tag: the standard library only",
}

// reaches says which packages of the agent may import a way out of the
// process, by the prefix of the import. Everything else of the agent may
// import none of them.
var reaches = []struct {
	prefix string
	what   string
	only   []string
	// exact: the package itself, not the packages below it.
	exact bool
}{
	// The Talos API: package observe, which a test of its own holds to
	// reads, and the manage mode's engine, whose one write a test of its
	// own holds to one place. The loop, the link and the command cannot
	// call a machine.
	// The form talos reads its own machine, and talosaccess mints the key
	// and opens machined's socket; both are held to reads by
	// TestTheTalosFormMakesNoWrite.
	{"github.com/siderolabs/talos/pkg/machinery/client", "the Talos client", []string{"internal/agent/observe", "internal/agent/apply", "internal/agent/upgrade", "internal/agent/msync", "internal/agent/talosaccess", "internal/agent/form/talos"}, false},
	{"github.com/siderolabs/talos/pkg/machinery/api", "the Talos API", []string{"internal/agent/observe", "internal/agent/apply", "internal/agent/upgrade", "internal/agent/talosaccess"}, false},
	{"github.com/cosi-project/runtime", "the Talos resource API", []string{"internal/agent/observe", "internal/agent/apply", "internal/agent/upgrade", "internal/agent/msync", "internal/agent/talosaccess", "internal/agent/form/talos"}, false},
	{"google.golang.org/grpc", "gRPC", []string{"internal/agent/observe", "internal/agent/apply", "internal/agent/upgrade", "internal/agent/talosaccess"}, false},
	// The Kubernetes API: the digest key Secret in observe, the Secret for
	// the hub and the Lease in kube, the Events of the engine, the nodes
	// of the upgrade engine.
	{"k8s.io/client-go", "the Kubernetes client", []string{"internal/agent/observe", "internal/agent/kube", "internal/agent/apply", "internal/agent/nodes", "internal/agent/msync", "internal/agent/readyz", "internal/agent/talosaccess"}, false},
	// The server-side apply of the manifests sync and what it is built on:
	// in package msync only, which the manage build alone holds.
	{"github.com/siderolabs/go-kubernetes", "the manifests sync's library", []string{"internal/agent/msync"}, false},
	{"github.com/fluxcd", "server-side apply", []string{"internal/agent/msync"}, false},
	{"sigs.k8s.io/controller-runtime", "controller-runtime", []string{"internal/agent/msync"}, false},
	// nodes passes a logger to Kubernetes's own toleration check (the
	// pods a drain cannot move); it logs nothing of its own through it.
	{"k8s.io/klog", "klog", []string{"internal/agent/msync", "internal/agent/nodes"}, false},
	// The network: the link's client, and the generated client it uses;
	// the upgrade engine's read of the image factory's registry; the read
	// of a control plane's API server.
	// talosaccess's transport to the API server, which dials only the
	// machine's own; the form talos names the proxy function of the
	// standard library.
	{"net/http", "HTTP", []string{"internal/link/linkclient", "internal/link/linkv1alpha1/linkv1alpha1connect", "internal/agent/upgrade", "internal/agent/readyz", "internal/agent/talosaccess", "internal/agent/form/talos"}, false},
	{"github.com/google/go-containerregistry", "a registry", []string{"internal/agent/upgrade", "internal/ocisig"}, false},
	{"connectrpc.com/connect", "the link's RPC", []string{"internal/link/linkclient", "internal/link/linkv1alpha1/linkv1alpha1connect"}, false},
	// Dialling and TLS: the link's client, which pins the hub; package
	// observe names the type of an address and of a network error, and is
	// held to that by its own test; pki makes and reads certificates.
	// The allow-list parses the form of a hardware address and dials nothing.
	// readyz dials a control plane's API server and checks its certificate
	// against the cluster's CA.
	// talosaccess dials the own apid and the API server with its key.
	{"net", "the network", []string{"internal/link/linkclient", "internal/agent/observe", "internal/pki", "internal/agent/allowlist", "internal/agent/readyz", "internal/agent/talosaccess"}, true},
	{"crypto/tls", "TLS", []string{"internal/link/linkclient", "internal/pki", "internal/agent/readyz", "internal/agent/talosaccess"}, true},
	// The system calls of the form talos: its process kept from core files
	// and /proc, and whether its directory can be written.
	{"golang.org/x/sys/unix", "system calls", []string{"internal/agent/form/talos"}, false},
	// Sigstore: the signature check of an agent update, in the manage
	// build only. sigstore-go links an HTTP client (its TUF client, the
	// Rekor and CT clients), which the verify path does not call
	// (TestTheCheckMakesNoNetworkCall); the packages it links that import
	// net/http are stated (TestTheManageBuildsHTTPIsStated).
	{"github.com/sigstore", "Sigstore", []string{"internal/agent/signature"}, false},
	{"github.com/theupdateframework", "TUF", nil, false},
	// Nothing of the agent starts a process or loads code.
	{"os/exec", "starting a process", nil, false},
	{"plugin", "loading code", nil, false},
	{"net/rpc", "RPC", nil, false},
}

func under(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

// check holds the packages of this module that a binary is made of, with
// their imports, against the two lists.
func check(pkgs map[string][]string) (bad []string) {
	for path, imports := range pkgs {
		rel := strings.TrimPrefix(path, module+"/")
		if _, ok := agentPackages[rel]; !ok {
			bad = append(bad, rel+" is part of the agent's binary and not on the list of its packages")
			continue
		}
		for _, imp := range imports {
			for _, r := range reaches {
				if imp != r.prefix && (r.exact || !under(imp, r.prefix)) {
					continue
				}
				allowed := false
				for _, o := range r.only {
					allowed = allowed || o == rel
				}
				if !allowed {
					bad = append(bad, rel+" imports "+imp+" ("+r.what+")")
				}
			}
		}
	}
	for rel := range agentPackages {
		// The engine is in the manage build only; whether it is there is
		// TestTheEngineIsOnlyInTheManageBuild's to say.
		switch rel {
		case "internal/agent/apply", "internal/agent/signature", "internal/agent/upgrade", "internal/agent/nodes", "internal/ocisig", "internal/agent/msync", "internal/agent/readyz", "internal/agent/apigate":
			continue
		}
		if _, ok := pkgs[module+"/"+rel]; !ok {
			bad = append(bad, rel+" is on the list and not part of the agent's binary")
		}
	}
	sort.Strings(bad)
	return bad
}

// modulePackages loads a command of this module as it is built for a
// cluster and returns its packages of this module with their imports.
func modulePackages(t *testing.T, dir, pattern string) map[string][]string {
	t.Helper()
	return modulePackagesTagged(t, dir, pattern, "")
}

// modulePackagesTagged is modulePackages for a build with the tags given.
// Its packages and imports are those of every architecture of the agent's
// images together: a file built for one only is not left unchecked.
func modulePackagesTagged(t *testing.T, dir, pattern, tags string) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	for _, arch := range agentPlatforms {
		for p, imps := range modulePackagesOn(t, arch, dir, pattern, tags) {
			if out[p] == nil {
				out[p] = []string{}
			}
			for _, imp := range imps {
				if !slices.Contains(out[p], imp) {
					out[p] = append(out[p], imp)
				}
			}
		}
	}
	return out
}

// modulePackagesOn is modulePackagesTagged for one architecture of Linux.
func modulePackagesOn(t *testing.T, arch, dir, pattern, tags string) map[string][]string {
	t.Helper()
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Dir: dir,
		Env: append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0", "GOFLAGS=-mod=mod")}
	if tags != "" {
		cfg.BuildFlags = []string{"-tags=" + tags}
	}
	roots, err := packages.Load(cfg, pattern)
	if err != nil {
		t.Fatal(err)
	}
	if packages.PrintErrors(roots) > 0 || len(roots) == 0 {
		t.Fatalf("%s does not load", pattern)
	}
	out := map[string][]string{}
	packages.Visit(roots, nil, func(p *packages.Package) {
		if !under(p.PkgPath, module) {
			return
		}
		for imp := range p.Imports {
			out[p.PkgPath] = append(out[p.PkgPath], imp)
		}
		if out[p.PkgPath] == nil {
			out[p.PkgPath] = []string{}
		}
	})
	return out
}

// The agent's binary is made of the agent's packages and of nothing of the
// hub, and only package observe and the engine can call the Talos API:
// every other package of the binary imports no Talos client, no resource
// API and no gRPC. Package observe is held to reads by
// TestObserveMakesNoWriteCall, the engine's one write to its place by
// TestOnlyTheEngineWritesToAMachine, and the engine is built only in the
// manage mode (TestTheObserveModeBuildsNoEngine). Together: in the observe
// mode the agent has no call that changes a machine.
func TestTheAgentReachesTalosOnlyThroughObserve(t *testing.T) {
	if bad := check(modulePackages(t, ".", ".")); len(bad) != 0 {
		t.Errorf("the agent's binary:\n  %s", strings.Join(bad, "\n  "))
	}
}

// The check sees what it is there for: a package of the loop that imports
// the Talos client, a package of the hub in the binary, a command that
// starts a process.
func TestTheImportCheckSeesWhatItGuards(t *testing.T) {
	pkgs := modulePackages(t, ".", ".")
	with := func(change func(m map[string][]string)) []string {
		m := map[string][]string{}
		for k, v := range pkgs {
			m[k] = append([]string(nil), v...)
		}
		change(m)
		return check(m)
	}
	cases := map[string]struct {
		change func(m map[string][]string)
		want   string
	}{
		"the loop calls Talos": {func(m map[string][]string) {
			m[module+"/internal/agent/run"] = append(m[module+"/internal/agent/run"], "github.com/siderolabs/talos/pkg/machinery/client")
		}, "internal/agent/run imports github.com/siderolabs/talos/pkg/machinery/client (the Talos client)"},
		"the command calls the Talos API": {func(m map[string][]string) {
			m[module+"/cmd/minosd-agent"] = append(m[module+"/cmd/minosd-agent"], "github.com/siderolabs/talos/pkg/machinery/api/machine")
		}, "cmd/minosd-agent imports github.com/siderolabs/talos/pkg/machinery/api/machine (the Talos API)"},
		"the link calls Kubernetes": {func(m map[string][]string) {
			m[module+"/internal/link/linkclient"] = append(m[module+"/internal/link/linkclient"], "k8s.io/client-go/kubernetes")
		}, "internal/link/linkclient imports k8s.io/client-go/kubernetes (the Kubernetes client)"},
		"the hub's store is in the binary": {func(m map[string][]string) { m[module+"/internal/store"] = []string{} },
			"internal/store is part of the agent's binary and not on the list of its packages"},
		"a process is started": {func(m map[string][]string) {
			m[module+"/internal/agent/kube"] = append(m[module+"/internal/agent/kube"], "os/exec")
		}, "internal/agent/kube imports os/exec (starting a process)"},
		"the loop makes a TLS connection of its own": {func(m map[string][]string) {
			m[module+"/internal/agent/run"] = append(m[module+"/internal/agent/run"], "crypto/tls")
		}, "internal/agent/run imports crypto/tls (TLS)"},
		"the command dials": {func(m map[string][]string) {
			m[module+"/cmd/minosd-agent"] = append(m[module+"/cmd/minosd-agent"], "net")
		}, "cmd/minosd-agent imports net (the network)"},
		"the loop checks a signature": {func(m map[string][]string) {
			m[module+"/internal/agent/run"] = append(m[module+"/internal/agent/run"], "github.com/sigstore/sigstore-go/pkg/verify")
		}, "internal/agent/run imports github.com/sigstore/sigstore-go/pkg/verify (Sigstore)"},
		"the loop dials": {func(m map[string][]string) {
			m[module+"/internal/agent/run"] = append(m[module+"/internal/agent/run"], "net/http")
		}, "internal/agent/run imports net/http (HTTP)"},
	}
	for name, c := range cases {
		bad := with(c.change)
		if len(bad) != 1 || bad[0] != c.want {
			t.Errorf("%s: the check said %q, want %q", name, bad, c.want)
		}
	}
	// And on a real command: the hub's binary is not an agent.
	bad := check(modulePackages(t, "../minosd", "."))
	if len(bad) < 5 || !strings.Contains(strings.Join(bad, "\n"), "internal/store is part of the agent's binary") {
		t.Errorf("the hub's command passed as an agent: %q", bad)
	}
}

// In the observe mode the command builds no engine, whatever the build;
// in the manage mode it asks the build for one.
func TestTheObserveModeBuildsNoEngine(t *testing.T) {
	for _, mode := range []string{modeObserve, "", "Manage"} {
		built, err := engineFor(mode, func() (run.Applier, error) {
			t.Errorf("the mode %q asked for the engine", mode)
			return nil, nil
		})
		if built != nil || err != nil {
			t.Errorf("the mode %q: %v, %v", mode, built, err)
		}
	}
	asked := false
	if _, err := engineFor(modeManage, func() (run.Applier, error) { asked = true; return nil, nil }); err != nil || !asked {
		t.Errorf("the manage mode did not ask for the engine: %v", err)
	}
}

// In the observe mode the command builds no agent update either: the agent
// reads nothing of its Deployment for it and changes nothing of it.
func TestTheObserveModeBuildsNoUpdater(t *testing.T) {
	for _, mode := range []string{modeObserve, "", "Manage"} {
		built, err := updaterFor(mode, func() (run.Updater, error) {
			t.Errorf("the mode %q asked for the agent update", mode)
			return nil, nil
		})
		if built != nil || err != nil {
			t.Errorf("the mode %q: %v, %v", mode, built, err)
		}
	}
	asked := false
	if _, err := updaterFor(modeManage, func() (run.Updater, error) { asked = true; return nil, nil }); err != nil || !asked {
		t.Errorf("the manage mode did not ask for the agent update: %v", err)
	}
}

// In the observe mode the command builds nothing that runs upgrade
// requests: the agent never says that it runs them.
func TestTheObserveModeBuildsNoUpgrader(t *testing.T) {
	for _, mode := range []string{modeObserve, "", "Manage"} {
		built, err := upgraderFor(mode, func() (run.Upgrader, error) {
			t.Errorf("the mode %q asked for the upgrader", mode)
			return nil, nil
		})
		if built != nil || err != nil {
			t.Errorf("the mode %q: %v, %v", mode, built, err)
		}
	}
	asked := false
	if _, err := upgraderFor(modeManage, func() (run.Upgrader, error) { asked = true; return nil, nil }); err != nil || !asked {
		t.Errorf("the manage mode did not ask for the upgrader: %v", err)
	}
}

// Both builds are made of the agent's packages, with what each may import;
// only the manage build holds the engines: the apply engine, the upgrade
// engine, its nodes and its registry reads.
func TestTheEngineIsOnlyInTheManageBuild(t *testing.T) {
	observe := modulePackages(t, ".", ".")
	manage := modulePackagesTagged(t, ".", ".", "manage")
	for _, engine := range []string{"/internal/agent/apply", "/internal/agent/upgrade", "/internal/agent/nodes", "/internal/ocisig", "/internal/agent/msync", "/internal/agent/readyz", "/internal/agent/apigate"} {
		if _, ok := observe[module+engine]; ok {
			t.Errorf("the observe build holds %s", engine)
		}
		if _, ok := manage[module+engine]; !ok {
			t.Errorf("the manage build does not hold %s: the check is not looking", engine)
		}
	}
	if bad := check(manage); len(bad) != 0 {
		t.Errorf("the manage build:\n  %s", strings.Join(bad, "\n  "))
	}
}

// httpImporters are the packages outside this module that a build of the
// agent links and that import net/http.
func httpImporters(t *testing.T, tags string) map[string]bool {
	t.Helper()
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Dir: ".",
		Env: append(os.Environ(), "GOOS=linux", "GOARCH=amd64", "CGO_ENABLED=0", "GOFLAGS=-mod=mod")}
	if tags != "" {
		cfg.BuildFlags = []string{"-tags=" + tags}
	}
	roots, err := packages.Load(cfg, ".")
	if err != nil || packages.PrintErrors(roots) > 0 {
		t.Fatalf("the agent does not load: %v", err)
	}
	out := map[string]bool{}
	packages.Visit(roots, nil, func(p *packages.Package) {
		if _, ok := p.Imports["net/http"]; ok && !under(p.PkgPath, module) && !under(p.PkgPath, "net/http") {
			out[p.PkgPath] = true
		}
	})
	return out
}

// The manage build links more HTTP than the observe build only through
// sigstore-go, and the packages are the ones stated in
// testdata/manage-http-packages.txt: a dependency that brings another one
// in turns this red, and is read before the list is changed.
func TestTheManageBuildsHTTPIsStated(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("testdata", "manage-http-packages.txt"))
	if err != nil {
		t.Fatal(err)
	}
	var stated []string
	for _, l := range strings.Split(string(b), "\n") {
		if l = strings.TrimSpace(l); l != "" && !strings.HasPrefix(l, "#") {
			stated = append(stated, l)
		}
	}
	observe, manage := httpImporters(t, ""), httpImporters(t, "manage")
	var more []string
	for p := range manage {
		if !observe[p] {
			more = append(more, p)
		}
	}
	sort.Strings(more)
	if strings.Join(more, "\n") != strings.Join(stated, "\n") {
		t.Errorf("the manage build's packages that import net/http, beyond the observe build's:\n%s\nstated:\n%s", strings.Join(more, "\n"), strings.Join(stated, "\n"))
	}
	if len(more) == 0 {
		t.Error("no package: the check is not looking")
	}
}

// The reader of the cluster the command runs reads no more machines than
// the hub takes of one view.
func TestTheCommandsCollectorHoldsTheHubsBound(t *testing.T) {
	c := newCollector(nil, nil, nil)
	if c.MaxMachines != run.MaxMachines || c.Open == nil {
		t.Errorf("the collector reads up to %d machines, want %d", c.MaxMachines, run.MaxMachines)
	}
}

// What the command says of its Lease: another pod holding it is the usual
// thing; an API server that cannot be asked, a missing Lease and a Lease
// that was lost are each said as what they are.
func TestTheCommandSaysWhatBecameOfItsLease(t *testing.T) {
	var out bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&out, nil))
	said := func(fn func(kube.Waiting), w kube.Waiting) string {
		out.Reset()
		fn(w)
		return out.String()
	}
	waiting, lost := waitingLog(log), lostLog(log)
	for name, c := range map[string]struct {
		got  string
		want []string
	}{
		"another pod":       {said(waiting, kube.Waiting{Holder: "pod-b"}), []string{`"level":"INFO"`, "another pod holds", `"holder":"pod-b"`}},
		"the API refuses":   {said(waiting, kube.Waiting{Failed: "the Lease cannot be written: Forbidden"}), []string{`"level":"WARN"`, "cannot be taken", "Forbidden"}},
		"missing":           {said(waiting, kube.Waiting{Missing: true}), []string{`"level":"ERROR"`, "not in the cluster", "agent.yaml"}},
		"lost, not renewed": {said(lost, kube.Waiting{Failed: "the Lease cannot be read: Forbidden"}), []string{`"level":"WARN"`, "lost the agent's Lease", "could not renew", "Forbidden"}},
		"lost to another":   {said(lost, kube.Waiting{Holder: "pod-b"}), []string{`"level":"WARN"`, "to another holder", "pod-b"}},
		"lost, gone":        {said(lost, kube.Waiting{Missing: true}), []string{`"level":"ERROR"`, "no longer in the cluster"}},
	} {
		for _, w := range c.want {
			if !strings.Contains(c.got, w) {
				t.Errorf("%s: the log line %q does not hold %q", name, strings.TrimSpace(c.got), w)
			}
		}
	}
	if strings.Contains(said(waiting, kube.Waiting{Failed: "the Lease cannot be written: Forbidden"}), "another pod") {
		t.Error("a failure is said as another pod holding the Lease")
	}
	// The same thing is not said again at once.
	if again := said(waiting, kube.Waiting{Failed: "the Lease cannot be written: Forbidden"}); again != "" {
		t.Errorf("said again: %q", again)
	}
}

// The command takes what the attach manifest passes, and refuses what it
// cannot work with before it does anything.
func TestTheCommandsArguments(t *testing.T) {
	manifest := []string{"--hub-url=https://hub.example.test:8443", "--hub-ca-file=/etc/minosd-agent/hub/ca.crt", "--cluster-id=cl-1", "--join-token-file=/var/run/secrets/minosd.io/join/token"}
	o, err := parse(manifest, &bytes.Buffer{})
	if err != nil || o.hubURL != "https://hub.example.test:8443" || o.clusterID != "cl-1" || o.period != 60*time.Second || o.configImport != "allowed" {
		t.Fatalf("the manifest's arguments: %+v, %v", o, err)
	}
	// The arguments of the manifest are the ones the template writes.
	raw, err := os.ReadFile(filepath.Join("..", "..", "internal", "attach", "templates", "deployment.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	// The manage mode's one argument, written only into manage.yaml.
	const manage = "\n{{- if .ManageMode}}\n            - \"--mode=manage\"\n{{- end}}"
	if strings.Count(string(raw), manage) != 1 {
		t.Errorf("the Deployment's template does not add --mode=manage for manage.yaml alone")
	}
	tmpl := strings.Replace(string(raw), manage, "", 1)
	var passed []string
	for _, line := range strings.Split(tmpl, "\n") {
		if arg, ok := strings.CutPrefix(strings.TrimSpace(line), `- "--`); ok {
			passed = append(passed, strings.SplitN(arg, "=", 2)[0])
		}
	}
	if got := strings.Join(passed, " "); got != "hub-url hub-ca-file cluster-id join-token-file config-import" {
		t.Errorf("the manifest passes %q", got)
	}
	bad := map[string][]string{
		"no hub":                manifest[1:],
		"no cluster":            {manifest[0], manifest[1], manifest[3]},
		"an unknown flag":       append([]string{"--no-such-flag=1"}, manifest...),
		"a directory for a pod": append([]string{"--state-dir=/var/lib/minosd-agent/link"}, manifest...),
		"another form":          append([]string{"--form=vm"}, manifest...),
		"a word":                append([]string{"run"}, manifest...),
		"a period too short":    append([]string{"--snapshot-period=1s"}, manifest...),
		"a period too long":     append([]string{"--snapshot-period=2h"}, manifest...),
		"an import setting":     append([]string{"--config-import=sometimes"}, manifest...),
		"a level":               append([]string{"--log-level=loud"}, manifest...),
		"a mode":                append([]string{"--mode=apply"}, manifest...),
		"an empty mode":         append([]string{"--mode="}, manifest...),
	}
	if o.mode != modeObserve {
		t.Errorf("without --mode the agent runs in the mode %q, want %q", o.mode, modeObserve)
	}
	if m, err := parse(append([]string{"--mode=manage"}, manifest...), &bytes.Buffer{}); err != nil || m.mode != modeManage {
		t.Errorf("--mode=manage: %+v, %v", m, err)
	}
	for name, args := range bad {
		if _, err := parse(args, &bytes.Buffer{}); err == nil || errors.Is(err, errHelp) {
			t.Errorf("%s: accepted", name)
		}
	}
	var out, errOut bytes.Buffer
	if code := start([]string{"--version"}, &out, &errOut); code != 0 || strings.TrimSpace(out.String()) == "" {
		t.Errorf("--version: %d, %q", code, out.String())
	}
	// Outside a pod the command ends with an error that says so, and has
	// read no join token: the file here does not exist. Where no service
	// account token is mounted it says so before anything else.
	out.Reset()
	ca := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(ca, []byte("not a certificate"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	code := start([]string{"--hub-url=https://hub.example.test:8443", "--hub-ca-file=" + ca, "--cluster-id=cl-1", "--join-token-file=/nonexistent/token"}, &out, &errOut)
	if _, err := os.Lstat(form.ServiceAccountToken); err == nil {
		if code != 1 || !strings.Contains(out.String(), "does not run in a pod") {
			t.Errorf("outside a pod: %d, %q", code, out.String())
		}
	} else if code != 2 || !strings.Contains(errOut.String(), "no service account token is mounted") || out.Len() != 0 {
		t.Errorf("outside a pod, no token mounted: %d, %q, %q", code, out.String(), errOut.String())
	}
}

// reporterSpy counts the calls of a term, in order. taken is what its
// goodbye answers: whether the hub took a goodbye.
type reporterSpy struct {
	runs, goodbyes, handOvers int
	taken                     bool
	calls                     []string
}

func (r *reporterSpy) Run(ctx context.Context) {
	r.runs++
	r.calls = append(r.calls, "run")
	<-ctx.Done()
}
func (r *reporterSpy) Goodbye(context.Context) bool {
	r.goodbyes++
	r.calls = append(r.calls, "goodbye")
	return r.taken
}
func (r *reporterSpy) HandOver(context.Context) bool {
	r.handOvers++
	r.calls = append(r.calls, "handover")
	return true
}

// A goodbye is asked for only when the process ends, never when the pod
// only lost the Lease and goes on.
func TestAGoodbyeOnlyWhenTheProcessEnds(t *testing.T) {
	process, end := context.WithCancel(context.Background())
	defer end()
	leading, lose := context.WithCancel(process)
	r := &reporterSpy{taken: true}
	lose() // the Lease is lost; the process goes on
	term(process, leading, r)
	if r.runs != 1 || r.goodbyes != 0 {
		t.Errorf("a lost Lease: %d runs, %d goodbyes; want one run and no goodbye", r.runs, r.goodbyes)
	}
	leading, lose = context.WithCancel(process)
	defer lose()
	end() // SIGTERM: the process ends, and with it the term
	term(process, leading, r)
	if r.runs != 2 || r.goodbyes != 1 {
		t.Errorf("the process ended: %d runs, %d goodbyes; want two runs and one goodbye", r.runs, r.goodbyes)
	}
}

// Every end of a term that is not a goodbye the hub took hands the session
// over, after the run and once: a lost Lease, and a process that ends
// while its Deployment stays (a restart, a rollout, a drain). A goodbye
// the hub took ends the session already, and nothing follows it.
func TestATermEndsWithAHandOverUnlessTheGoodbyeWasTaken(t *testing.T) {
	for _, c := range []struct {
		name      string
		ends      bool // the process ends, not only the Lease
		taken     bool // the hub takes the goodbye
		wantCalls string
	}{
		{"the Lease is lost; the process goes on", false, true, "run handover"},
		{"the process ends and its Deployment stays", true, false, "run goodbye handover"},
		{"the process ends and the hub took the goodbye", true, true, "run goodbye"},
	} {
		t.Run(c.name, func(t *testing.T) {
			process, end := context.WithCancel(context.Background())
			defer end()
			leading, lose := context.WithCancel(process)
			defer lose()
			if c.ends {
				end()
			} else {
				lose()
			}
			r := &reporterSpy{taken: c.taken}
			term(process, leading, r)
			if got := strings.Join(r.calls, " "); got != c.wantCalls {
				t.Errorf("the term made %q, want %q", got, c.wantCalls)
			}
		})
	}
}

// What ships as the agent is the observe build: the image's ko build and
// the release's archive of minosd-agent carry no tag manage, and those of
// minosd-agent-manage carry it.
func TestTheShippedObserveAgentHasNoManageTag(t *testing.T) {
	type build struct {
		ID    string   `yaml:"id"`
		Main  string   `yaml:"main"`
		Flags []string `yaml:"flags"`
		Tags  []string `yaml:"tags"`
	}
	read := func(path string) []build {
		t.Helper()
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Builds []build `yaml:"builds"`
		}
		if err := yaml.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", path, err)
		}
		return doc.Builds
	}
	tagged := func(b build) bool {
		for _, x := range append(append([]string(nil), b.Flags...), b.Tags...) {
			if strings.Contains(x, "manage") {
				return true
			}
		}
		return false
	}
	seen := map[string]bool{}
	for _, f := range []string{"../../build/image/.ko.yaml", "../../build/image/manage/.ko.yaml", "../../build/release/goreleaser.yaml"} {
		for _, b := range read(f) {
			switch b.ID {
			case "minosd-agent":
				seen[f+" observe"] = true
				if tagged(b) {
					t.Errorf("%s builds minosd-agent with the tag manage", f)
				}
			case "minosd-agent-manage":
				seen[f+" manage"] = true
				if !tagged(b) || b.Main != "./cmd/minosd-agent" {
					t.Errorf("%s builds minosd-agent-manage without the tag manage", f)
				}
			}
		}
	}
	for _, want := range []string{"../../build/image/.ko.yaml observe", "../../build/image/manage/.ko.yaml manage", "../../build/release/goreleaser.yaml observe", "../../build/release/goreleaser.yaml manage"} {
		if !seen[want] {
			t.Errorf("no build found: %s", want)
		}
	}
}
