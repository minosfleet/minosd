package observe

// The no-write test of the agent's forms: what the agent takes from where
// it runs (internal/agent/form and its forms) calls nothing that could
// change a machine or the cluster.
//
// It is TestObserveMakesNoWriteCall's check, run from the forms' roots:
// the same five lists and the one write, with a few entries of their own
// (formImports, formReads, formOwnInterfaces), which hold only for
// packages this walk reaches. TestObserveMakesNoWriteCall itself is not
// changed: from its root nothing is skipped and its lists hold alone.
//
// Unlike that test, this walk does not go into two packages a form puts
// together: kube (the agent's Secret for the hub, its Lease, its
// Deployment) and linkclient (the link), whose writes are the agent's own
// objects and the hub, held by their own tests. Instead every use of a
// name of either, in a package this walk reaches, must be on formStopped,
// by the package that uses it: a function, a method, a type, a field or a
// constant. Anything else of them, a write or not, fails.

import (
	"go/ast"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// formStops are the packages the forms' walk does not go into.
var formStops = map[string]bool{
	modulePath + "/internal/agent/kube":      true,
	modulePath + "/internal/link/linkclient": true,
}

// useStopped: a name of a package of formStops is used.
const useStopped = "stopped"

const (
	formPkg  = modulePath + "/internal/agent/form"
	podPkg   = modulePath + "/internal/agent/form/pod"
	talosPkg = modulePath + "/internal/agent/form/talos"
	// formRoots are the form package and every package below it: a form
	// added later is checked without a change here. formFloor is how many
	// there are at least (form, pod and talos): fewer, and the pattern
	// found less than it should.
	formRoots = formPkg + "/..."
	formFloor = 3
)

// formImports, formReads and formOwnInterfaces are what the forms' walk
// adds to the lists of TestObserveMakesNoWriteCall.
var (
	formImports = map[string]string{
		"encoding/pem": "decodes the cluster's CA certificates from bytes (clusterca)",
		"io/fs":        "the class of a file's error, and the information of a file already read",
		// The form talos.
		"path/filepath":         "says whether the directory's path is absolute and clean; opens nothing",
		"crypto/hkdf":           "derives the digest key from the cluster's secret, in memory",
		"net/url":               "parses a proxy's address: text",
		"net/http":              "watched",
		"syscall":               "watched",
		"golang.org/x/sys/unix": "watched",
		"k8s.io/apimachinery/pkg/util/validation":                 "says whether a node name is one Kubernetes gives: text",
		"github.com/siderolabs/talos/pkg/machinery/config/config": "the interfaces of a decoded machine configuration, in memory",
	}
	formReads = map[string]string{
		"os.Hostname": "reads the host's name: the pod's, for the name of its process",
		"os.Lstat":    "reads a file's information, opening nothing: whether a service account token is mounted (form.Check), what the agent's directory is (the form talos)",
		// The form talos.
		"os.Geteuid":                        "the process's own user, to hold its directory to it",
		"os.Getuid":                         "the process's real user, held to be its effective one before access(2) is asked",
		"os.Getenv":                         "reads the container's own environment, for a proxy to the hub",
		"net/http.ProxyFromEnvironment":     "chooses the proxy of the process's environment for a request; dials nothing",
		"golang.org/x/sys/unix.Access":      "asks the system whether the agent may make a file in its directory; makes none",
		"golang.org/x/sys/unix.Setrlimit":   "sets this process's own limit of core files to 0; nothing outside the process",
		"golang.org/x/sys/unix.Getrlimit":   "reads that limit back",
		"golang.org/x/sys/unix.Prctl":       "sets this process's own flag: not dumpable; nothing outside the process",
		"golang.org/x/sys/unix.PrctlRetInt": "reads that flag back",
	}
	// formInert are the interfaces of other packages whose methods the
	// forms call.
	formInert = map[string]string{
		"io/fs.FileInfo": "the information of a file already read: its kind, mode and owner",
		"github.com/siderolabs/talos/pkg/machinery/config/config.Config":                  "a decoded machine configuration: its parts, in memory",
		"github.com/siderolabs/talos/pkg/machinery/config/config.DiscoveryIdentityConfig": "the cluster's id and secret of a decoded configuration, in memory",
		"github.com/siderolabs/talos/pkg/machinery/config/config.K8sAPIServerCAConfig":    "the API servers' accepted CA certificates of a decoded configuration, in memory",
	}
	// formOwnCalls are the calls of this module's interfaces the forms
	// make.
	formOwnCalls = map[string]string{
		"(" + talosPkg + ".Machine).Talos": "runs one read of the machine the agent runs on: its configuration or its node name, each one safe.StateGetByID",
	}
	formOwnInterfaces = map[string]string{
		formPkg + ".Form {ClusterCA Nodes Open Self Talos Workloads}": "what the agent takes from where it runs: a path, readers, digests, a name, and Own",
		formPkg + ".Own {DigestKey Going Identity}":                   "what the agent keeps of its own: the stores of its identity and digest key, and a read of whether it is going",
		formPkg + ".Identity {Load Save Writable}":                    "the store of the agent's identity for the hub; Save is called by the link client only, which this walk does not reach",
		talosPkg + ".Machine {Talos}":                                 "the agent's access to Talos (talosaccess.Access): runs a read with a client of the machine's own apid",
	}
	// formStopped are the names of kube and linkclient the forms use, by
	// the package that uses them.
	formStopped = map[string]string{
		formPkg + " uses " + modulePath + "/internal/link/linkclient.IdentityStore": "a type: the interface the link client saves through",
		podPkg + " uses " + modulePath + "/internal/agent/kube.InCluster":           "makes the clients of the agent's namespace from the pod's service account; no request",
		podPkg + " uses " + modulePath + "/internal/agent/kube.Going":               "one GET of the agent's own Deployment",
		podPkg + " uses " + modulePath + "/internal/agent/kube.Clients":             "a type: the three clients",
		podPkg + " uses " + modulePath + "/internal/agent/kube.Leases":              "a type: the Lease's client, handed to the command",
		podPkg + " uses " + modulePath + "/internal/agent/kube.IdentityStore":       "a type: the store of the identity, made and handed on; none of its methods is called here",
		podPkg + " uses " + modulePath + "/internal/agent/kube.LinkSecret":          "a constant: the name of the agent's Secret for the hub",
		podPkg + " uses " + modulePath + "/internal/agent/kube.DigestKeySecret":     "a constant: the name of the digest key Secret",
		podPkg + " uses field " + modulePath + "/internal/agent/kube.Secrets":       "the Secrets' client, handed to the two stores",
		podPkg + " uses field " + modulePath + "/internal/agent/kube.Leases":        "the Lease's client, handed to the command",
		podPkg + " uses field " + modulePath + "/internal/agent/kube.Deployments":   "the Deployments' client, handed to Going",
		podPkg + " uses field " + modulePath + "/internal/agent/kube.Client":        "the client field of the identity store, set in its literal",
		podPkg + " uses field " + modulePath + "/internal/agent/kube.Name":          "the name field of the identity store, set in its literal",
		talosPkg + " uses " + modulePath + "/internal/link/linkclient.NewFileStore": "the agent's own files in its own directory: the store the link client keeps its identity for the hub and a pinned key's renewal in, and its temporary files, which it removes at the start; the only writes to the directory; the directory is checked first, so the store makes none and sweeps none that is refused",
		talosPkg + " uses " + modulePath + "/internal/link/linkclient.PendingStore": "a type: the assertion that the form's store keeps a pinned key's renewal; nothing is called",
		talosPkg + " uses " + modulePath + "/internal/link/linkclient.FileStore":    "a type: that store, handed on; none of its methods is called here",
	}
)

// stoppedName names a name of a stopped package as formStopped does.
func stoppedName(obj types.Object) string {
	switch o := obj.(type) {
	case *types.Func:
		return o.Origin().FullName()
	case *types.Var:
		if o.IsField() {
			return "field " + o.Pkg().Path() + "." + o.Name()
		}
	}
	return obj.Pkg().Path() + "." + obj.Name()
}

// formObserved type-checks the packages of patterns in dir, at least
// floor of them, and every package of this module they reach, except those
// of stop, and returns everything the check judges in their non-test
// files, the uses of the names of the stopped packages among them.
func formObserved(t *testing.T, dir string, patterns []string, floor int, stop map[string]bool, mustSee ...string) []use {
	t.Helper()
	// Every architecture of the agent's images, and both builds of the
	// agent, the observe one and the manage one: a file built for one
	// only is checked too. A use found in more than one is kept once.
	var uses []use
	once := map[string]bool{}
	for _, arch := range agentPlatforms {
		for _, tags := range []string{"", "manage"} {
			for _, u := range formObservedOn(t, arch, tags, dir, patterns, floor, stop, mustSee...) {
				if k := u.kind + " " + u.name + " " + u.pos.String(); !once[k] {
					once[k] = true
					uses = append(uses, u)
				}
			}
		}
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].pos.String() < uses[j].pos.String() })
	return uses
}

// formObservedOn is formObserved for one architecture of Linux and one
// set of build tags.
func formObservedOn(t *testing.T, arch, tags, dir string, patterns []string, floor int, stop map[string]bool, mustSee ...string) []use {
	t.Helper()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes |
			packages.NeedTypesInfo | packages.NeedImports | packages.NeedDeps | packages.NeedModule,
		Dir:   dir,
		Tests: false,
		// As the agent is built: its system calls are Linux's.
		Env: append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0"),
	}
	if tags != "" {
		cfg.BuildFlags = []string{"-tags=" + tags}
	}
	roots, err := packages.Load(cfg, patterns...)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	if len(roots) < floor {
		t.Fatalf("%d packages were loaded of %v, want at least %d", len(roots), patterns, floor)
	}
	var (
		uses []use
		seen = map[string]bool{}
		walk func(p *packages.Package)
	)
	walk = func(p *packages.Package) {
		if seen[p.PkgPath] || !inModule(p.PkgPath) || stop[p.PkgPath] {
			return
		}
		seen[p.PkgPath] = true
		for _, e := range p.Errors {
			t.Fatalf("package %s does not type-check: %v", p.PkgPath, e)
		}
		if p.TypesInfo == nil || len(p.Syntax) == 0 {
			t.Fatalf("package %s was loaded without its syntax and types", p.PkgPath)
		}
		add := func(kind, name string, pos token.Pos) {
			uses = append(uses, use{kind, name, p.Fset.Position(pos)})
		}
		uses = append(uses, funcValueUses(p)...)
		for _, f := range p.OtherFiles {
			uses = append(uses, use{useCall, "a file that is not Go, " + filepath.Base(f), token.Position{Filename: f}})
		}
		for id, obj := range p.TypesInfo.Uses {
			if obj.Pkg() != nil && stop[obj.Pkg().Path()] {
				// Every name of a stopped package, whatever it is: its
				// code is not walked, so nothing of it is trusted unread.
				add(useStopped, p.PkgPath+" uses "+stoppedName(obj), id.Pos())
				continue
			}
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil {
				continue
			}
			fn = fn.Origin()
			name := fn.FullName()
			recv := fn.Signature().Recv()
			onInterface := recv != nil && types.IsInterface(recv.Type())
			switch {
			case forbidden[name]:
				add(useForbidden, name, id.Pos())
			case isWatched(fn.Pkg().Path()):
				add(useCall, name, id.Pos())
			case onInterface && inModule(fn.Pkg().Path()):
				add(useOwn, name, id.Pos())
			case onInterface:
				add(useIface, types.TypeString(recv.Type(), nil), id.Pos())
			}
		}
		for _, file := range p.Syntax {
			for _, imp := range file.Imports {
				path, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					t.Fatalf("an import of %s cannot be read", p.PkgPath)
				}
				if !inModule(path) {
					add(useImport, path, imp.Pos())
				}
			}
			named := map[*ast.InterfaceType]string{}
			assert := func(e ast.Expr) {
				if e == nil {
					return
				}
				if typ := p.TypesInfo.TypeOf(e); methodNames(typ) != nil {
					add(useAssert, types.TypeString(typ, nil), e.Pos())
				}
			}
			ast.Inspect(file, func(n ast.Node) bool {
				switch n := n.(type) {
				case *ast.TypeSpec:
					if it, ok := n.Type.(*ast.InterfaceType); ok {
						named[it] = n.Name.Name
					}
				case *ast.InterfaceType:
					names := methodNames(p.TypesInfo.TypeOf(n))
					if names == nil {
						break
					}
					who := "an interface without a name"
					if name, ok := named[n]; ok {
						who = p.PkgPath + "." + name
					}
					add(useDecl, who+" {"+strings.Join(names, " ")+"}", n.Pos())
				case *ast.TypeAssertExpr:
					assert(n.Type)
				case *ast.TypeSwitchStmt:
					for _, c := range n.Body.List {
						for _, e := range c.(*ast.CaseClause).List {
							assert(e)
						}
					}
				}
				return true
			})
		}
		for _, imp := range p.Imports {
			walk(imp)
		}
	}
	for _, r := range roots {
		walk(r)
	}
	for _, m := range mustSee {
		if !seen[m] {
			t.Fatalf("the package %s was not checked", m)
		}
	}
	sort.Slice(uses, func(i, j int) bool { return uses[i].pos.String() < uses[j].pos.String() })
	return uses
}

// judgeForm is judge with the forms' own entries: a use on one of them is
// taken; a use of a stopped package's name that is not on formStopped is
// refused; the rest goes to judge.
func judgeForm(uses []use) (bad []string, writes int) {
	var rest []use
	for _, u := range uses {
		switch {
		case u.kind == useStopped:
			if formStopped[u.name] == "" {
				bad = append(bad, u.pos.String()+": "+u.name+", of a package this check does not walk, and it is not on the list")
			}
		case u.kind == useImport && formImports[u.name] != "",
			u.kind == useCall && formReads[u.name] != "",
			u.kind == useDecl && formOwnInterfaces[u.name] != "",
			u.kind == useOwn && formOwnCalls[u.name] != "",
			u.kind == useIface && formInert[u.name] != "":
		default:
			rest = append(rest, u)
		}
	}
	more, writes := judge(rest)
	return append(bad, more...), writes
}

func TestTheFormsMakeNoWriteCall(t *testing.T) {
	// Every form, the ones to come included: the form package and all
	// below it.
	uses := formObserved(t, ".", []string{formRoots}, formFloor, formStops,
		formPkg, podPkg, talosPkg, modulePath+"/internal/link/clusterca", modulePath+"/internal/agent/observe")
	bad, writes := judgeForm(uses)
	for _, b := range bad {
		t.Error(b)
	}
	// The walk goes into observe: its one write is the digest key's.
	if writes != theWriteUses {
		t.Errorf("the digest key Secret is written at %d places, want exactly %d (in %s)", writes, theWriteUses, theWriteFile)
	}
	used := map[string]bool{}
	for _, u := range uses {
		used[u.kind+" "+u.name] = true
	}
	for _, l := range []struct {
		kind string
		list map[string]string
	}{{useImport, formImports}, {useCall, formReads}, {useDecl, formOwnInterfaces}, {useStopped, formStopped}, {useOwn, formOwnCalls}, {useIface, formInert}} {
		for name := range l.list {
			if !used[l.kind+" "+name] {
				t.Errorf("%s is on a list of the forms and is not used", name)
			}
		}
	}
}

// The check sees writes through the stopped packages: the identity saved,
// the Lease's terms run, a link made. From a form's root each is a name
// not on the list; from the observe mode's own root, which skips nothing,
// they are the writes inside kube themselves.
func TestTheFormsCheckSeesWritesThroughWhatItSkips(t *testing.T) {
	const pkg = modulePath + "/internal/agent/observe/testdata/formwrites"
	bad, _ := judgeForm(formObserved(t, "testdata/formwrites", []string{"."}, 1, formStops, pkg))
	const off = ", of a package this check does not walk, and it is not on the list"
	requireBad(t, bad,
		pkg+" uses (*"+modulePath+"/internal/agent/kube.IdentityStore).Save"+off,
		pkg+" uses (*"+modulePath+"/internal/agent/kube.Holder).Run"+off,
		pkg+" uses "+modulePath+"/internal/link/linkclient.New"+off,
	)
	// The same package as a root of TestObserveMakesNoWriteCall's walk.
	bad, _ = judge(observed(t, "testdata/formwrites", pkg))
	requireBad(t, bad,
		"("+modulePath+"/internal/agent/kube.Secrets).Update is not on the list of calls through this module's interfaces",
		"("+modulePath+"/internal/agent/kube.Leases).Update is not on the list of calls through this module's interfaces",
	)
}

// The forms do not reach the manage mode's engine.
func TestTheFormsDoNotReachTheEngine(t *testing.T) {
	const engine = modulePath + "/internal/agent/apply"
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Dir: "."}
	roots, err := packages.Load(cfg, formRoots)
	if err != nil || len(roots) < formFloor {
		t.Fatalf("load: %v (%d packages)", err, len(roots))
	}
	seen := map[string]bool{}
	var walk func(p *packages.Package, from string)
	walk = func(p *packages.Package, from string) {
		if seen[p.PkgPath] {
			return
		}
		seen[p.PkgPath] = true
		if p.PkgPath == engine {
			t.Errorf("a form reaches the engine through %s", from)
		}
		for _, imp := range p.Imports {
			walk(imp, p.PkgPath)
		}
	}
	for _, r := range roots {
		walk(r, r.PkgPath)
	}
	if !seen[modulePath+"/internal/agent/kube"] {
		t.Error("the walk did not reach kube: the check is not looking")
	}
}
