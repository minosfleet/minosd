package talosaccess

// The static tests. What they hold, and only that:
//
//   - In the module's non-test code, under each build tag set the product
//     builds (tagSets below), the ways of guards are used only by this
//     package and at the places of the closed list allowed, each with its
//     reason; the test is red on a use that is not on the list and on an
//     entry of the list that is no longer found.
//   - Of the guards, some cover the whole module (machined's socket, the
//     mint, the administrator's kubeconfig) and some the agent only: the
//     packages under internal/agent and cmd/minosd-agent and the packages of
//     the module the agent's binaries import (a CA key of a machine
//     configuration, the secrets bundle, a signing, a TLS handshake of its
//     own). The hub holds keys on the first configuration's path by design;
//     that is not this test's.
//   - A TLS handshake of its own is held to the closed list in this package
//     too: its one use, the probe of apid, is listed by file and function.
//     A handshake that net/http or gRPC's credentials make for a client is
//     not one of its own and is not looked at.
//
// What no static test here can hold: a path, a target, a method name or a
// type reached by a value computed at run time (a string built from parts,
// read from a file or the environment); reflection; unsafe and linker
// directives; assembly; code outside the module, a dependency that does
// any of these on our behalf included; the test files of the module (they
// make keys and sign by design); build tags the product does not build.

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path"
	"slices"
	"sort"
	"strings"
	"testing"

	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"golang.org/x/tools/go/packages"
)

const (
	module   = "github.com/minosfleet/minosd"
	self     = module + "/internal/agent/talosaccess"
	machiner = "github.com/siderolabs/talos/pkg/machinery/"
	sideroX  = "github.com/siderolabs/crypto/x509"
	secrets  = machiner + "config/generate/secrets"
)

// tagSets are the build tag sets the product builds its non-test code
// with: the default, the agent's manage build, the development commands
// and the interface's development server. Left out: "webui", which only
// swaps web/embed_placeholder.go for web/embed_built.go, an embed of the
// built console that a source tree does not have; "talos113", which builds
// the 1.13 allow-list generator alone, under its own module file; "stand"
// and "race", which guard test files only.
var tagSets = []string{"", "manage", "devtool", "devserver"}

// scope says where a guard looks.
type scope int

const (
	wholeModule scope = iota
	agentOnly
)

type guard struct {
	what  string
	scope scope
	// none: no package may use it, this one included.
	none bool
	// inSelf: this package must use it (the check is looking).
	inSelf bool
	// listedInSelf: this package's own uses are held to the closed list
	// too, by file and function, not allowed as a whole.
	listedInSelf bool
}

var (
	gSocket     = guard{what: "machined's socket", scope: wholeModule, inSelf: true}
	gMint       = guard{what: "the mint", scope: wholeModule, inSelf: true}
	gKubeconfig = guard{what: "the administrator's kubeconfig", scope: wholeModule, none: true}
	gCAKey      = guard{what: "a CA key of a machine configuration", scope: agentOnly, inSelf: true}
	gBundle     = guard{what: "the secrets bundle", scope: agentOnly}
	gSign       = guard{what: "a signing of a certificate", scope: agentOnly, inSelf: true}
	gTLSDial    = guard{what: "a TLS handshake of its own", scope: agentOnly, inSelf: true, listedInSelf: true}
	allGuards   = []guard{gSocket, gMint, gKubeconfig, gCAKey, gBundle, gSign, gTLSDial}
)

// allowed is the closed list: guard, package, file and function of each use
// outside this package, with its reason.
var allowed = map[string]string{
	key(gTLSDial, self, "talos.go", "probe"):                                               "one handshake to the machine's own apid after a call failed with Unavailable, to read whether apid's certificate was refused by its error's type; closed at once, nothing written on it",
	key(gCAKey, module+"/internal/talosbase", "talosbase.go", "BundleOf"):                  "reads the CA keys out of a control plane's configuration into a secrets bundle in memory, for the settings' renderer below; nothing built from it leaves unredacted",
	key(gBundle, module+"/internal/talosbase", "talosbase.go", "BundleOf"):                 "builds that bundle",
	key(gBundle, module+"/internal/talosbase", "talosbase.go", "Base"):                     "the generator's input from the bundle, for the same renderer",
	key(gBundle, module+"/internal/talosbase", "talosbase.go", "InferContract"):            "the contract inferred by rendering with the bundle, for the same renderer",
	key(gBundle, module+"/internal/agent/compare", "settings.go", "(package level)"):       "the Cluster type holds the bundle in memory for rendering the settings",
	key(gBundle, module+"/internal/agent/compare", "settings.go", "ClusterOf"):             "the bundle for rendering the settings (talosbase.BundleOf)",
	key(gBundle, module+"/internal/agent/compare", "importsettings.go", "settingsOf"):      "the bundle for rendering a control plane's settings on import (talosbase.BundleOf)",
	key(gBundle, module+"/internal/agent/compare", "importsettings.go", "machineSettings"): "takes that bundle to render one machine's settings",
	key(gSign, module+"/internal/pki", "ca.go", "NewCA"):                                   "the hub's own link CA, not a cluster's; built into the agent through internal/link/linkclient, which uses only the agent's key and request from it",
	key(gSign, module+"/internal/pki", "ca.go", "IssueServer"):                             "the hub's link server certificate, as above",
	key(gSign, module+"/internal/pki", "ca.go", "(package level)"):                         "the hub's signing of agent link certificates, through a variable a test replaces, as above",
}

func key(g guard, pkg, file, fn string) string {
	return g.what + " | " + pkg + " | " + file + " | " + fn
}

// a use found: the guard, where, and the enclosing function.
type found struct {
	g        guard
	pkg      string
	file     string
	fn       string
	position string
}

func isType(t types.Type, path, name string) bool {
	for {
		switch u := t.(type) {
		case *types.Pointer:
			t = u.Elem()
			continue
		case *types.Slice:
			t = u.Elem()
			continue
		case *types.Named:
			o := u.Obj()
			return o.Pkg() != nil && o.Pkg().Path() == path && o.Name() == name
		}
		return false
	}
}

func carriesKey(t types.Type) bool {
	return isType(t, sideroX, "PEMEncodedCertificateAndKey") || isType(t, sideroX, "PEMEncodedKey")
}

// guardsOf names the guards a used object falls under.
func guardsOf(obj types.Object) []guard {
	if obj.Pkg() == nil {
		return nil
	}
	p, n := obj.Pkg().Path(), obj.Name()
	var out []guard
	switch {
	case p == machiner+"client" && n == "WithUnixSocket":
		out = append(out, gSocket)
	case (p == machiner+"client" || p == machiner+"api/machine") &&
		(n == "GenerateClientConfiguration" ||
			n == "GenerateClientConfigurationRequest" || n == "GenerateClientConfigurationResponse"):
		out = append(out, gMint)
	case (p == machiner+"client" || p == machiner+"api/machine") &&
		(n == "Kubeconfig" || n == "KubeconfigRaw" || n == "MachineService_Kubeconfig_FullMethodName"):
		out = append(out, gKubeconfig)
	case p == secrets || (p == module+"/internal/talosbase" && n == "BundleOf"):
		out = append(out, gBundle)
	case p == "crypto/tls" && isFunc(obj) && (n == "Dial" || n == "DialWithDialer" || n == "DialContext" || n == "Client" || n == "HandshakeContext" || n == "Handshake"):
		out = append(out, gTLSDial)
	case p == "crypto/x509" && n == "CreateCertificate", p == sideroX && isFunc(obj):
		out = append(out, gSign)
	}
	if strings.HasPrefix(p, machiner+"config") {
		switch o := obj.(type) {
		case *types.Var:
			if o.IsField() && carriesKey(o.Type()) {
				out = append(out, gCAKey)
			}
		case *types.Func:
			if sig, ok := o.Type().(*types.Signature); ok {
				for i := range sig.Results().Len() {
					if carriesKey(sig.Results().At(i).Type()) {
						out = append(out, gCAKey)
						break
					}
				}
			}
		}
	}
	return out
}

// socketText says whether a constant string names machined's socket: a
// unix target, the socket's path or its directory, or its file's name.
func socketText(v string) bool {
	return strings.HasPrefix(v, "unix:") || strings.Contains(v, constants.MachineSocketPath) ||
		strings.Contains(v, path.Dir(constants.MachineSocketPath)) || strings.Contains(v, path.Base(constants.MachineSocketPath))
}

// mintText says whether a constant string names the mint's method: its
// full name, or the method's own name.
func mintText(v string) bool {
	full := machineapi.MachineService_GenerateClientConfiguration_FullMethodName
	return strings.Contains(v, full) || strings.Contains(v, path.Base(full))
}

func isFunc(obj types.Object) bool {
	_, ok := obj.(*types.Func)
	return ok
}

// enclosing is the function a position lies in.
func enclosing(f *ast.File, pos token.Pos) string {
	for _, d := range f.Decls {
		fd, ok := d.(*ast.FuncDecl)
		if !ok || pos < fd.Pos() || pos >= fd.End() {
			continue
		}
		return fd.Name.Name
	}
	return "(package level)"
}

// scan finds every use of a guarded way in non-test code of the packages
// given; agent says which packages are the agent's.
func scan(pkgs []*packages.Package, agent map[string]bool) []found {
	var out []found
	for _, p := range pkgs {
		if p.TypesInfo == nil {
			continue
		}
		fileOf := func(pos token.Pos) *ast.File {
			for _, f := range p.Syntax {
				if f.Pos() <= pos && pos < f.End() {
					return f
				}
			}
			return nil
		}
		add := func(g guard, pos token.Pos) {
			if g.scope == agentOnly && !agent[p.PkgPath] {
				return
			}
			f := fileOf(pos)
			if f == nil {
				return
			}
			position := p.Fset.Position(pos)
			name := position.Filename[strings.LastIndex(position.Filename, "/")+1:]
			out = append(out, found{g: g, pkg: p.PkgPath, file: name, fn: enclosing(f, pos), position: position.String()})
		}
		for id, obj := range p.TypesInfo.Uses {
			for _, g := range guardsOf(obj) {
				add(g, id.Pos())
			}
		}
		// A constant string, written or built of constants: a unix
		// target, machined's socket, the mint's method name. The constants
		// of the machinery are the measure, not words copied from them; the
		// outermost constant expression is the use, so a path built of
		// constants is one use. A constant of the machinery named in code
		// (constants.MachineSocketPath) is such an expression too.
		for _, f := range p.Syntax {
			ast.Inspect(f, func(n ast.Node) bool {
				e, ok := n.(ast.Expr)
				if !ok {
					return true
				}
				tv, ok := p.TypesInfo.Types[e]
				if !ok || tv.Value == nil || tv.Value.Kind() != constant.String {
					return true
				}
				v := constant.StringVal(tv.Value)
				switch {
				case socketText(v):
					add(gSocket, e.Pos())
				case mintText(v):
					add(gMint, e.Pos())
				default:
					return true
				}
				return false
			})
		}
	}
	return out
}

func loadTyped(t *testing.T, arch, tags string, patterns ...string) []*packages.Package {
	t.Helper()
	if !slices.Contains(agentPlatforms, arch) {
		t.Fatalf("load for the architecture %q, which the images are not built for", arch)
	}
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  "../../..",
		// As the agent's images are built, for each of their architectures.
		Env: append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0"),
	}
	if tags != "" {
		cfg.BuildFlags = []string{"-tags=" + tags}
	}
	pkgs, err := packages.Load(cfg, patterns...)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	for _, p := range pkgs {
		for _, e := range p.Errors {
			t.Fatalf("tags %q: load %s: %v", tags, p.PkgPath, e)
		}
	}
	return pkgs
}

// agentPlatforms are the architectures of Linux the agent's images are
// built for (build/image/.ko.yaml); the static tests load each.
var agentPlatforms = []string{"amd64", "arm64"}

// tagsAndArchs are the tag sets the product builds, each for every
// architecture of the images.
func tagsAndArchs() []struct{ tags, arch string } {
	var out []struct{ tags, arch string }
	for _, tags := range tagSets {
		for _, arch := range agentPlatforms {
			out = append(out, struct{ tags, arch string }{tags, arch})
		}
	}
	return out
}

// agentPackages are the agent's: the packages under its paths and the
// module's packages its binaries import, in both builds.
func agentPackages(t *testing.T, pkgs []*packages.Package) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, p := range pkgs {
		if strings.HasPrefix(p.PkgPath, module+"/internal/agent/") || p.PkgPath == module+"/cmd/minosd-agent" {
			out[p.PkgPath] = true
		}
	}
	for _, tags := range []string{"", "manage"} {
		cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Dir: "../../.."}
		if tags != "" {
			cfg.BuildFlags = []string{"-tags=" + tags}
		}
		roots, err := packages.Load(cfg, module+"/cmd/minosd-agent")
		if err != nil || len(roots) != 1 {
			t.Fatalf("load the agent: %v", err)
		}
		packages.Visit(roots, nil, func(p *packages.Package) {
			if strings.HasPrefix(p.PkgPath, module+"/") {
				out[p.PkgPath] = true
			}
		})
	}
	if len(out) < 15 {
		t.Fatalf("only %d packages of the agent: the check is not looking", len(out))
	}
	return out
}

// Over the module, in every tag set the product builds: the guarded ways
// are this package's and the closed list's, and the list holds nothing
// that is no longer there.
func TestOnlyThisPackageOpensTheSocketMintsAndSigns(t *testing.T) {
	seenAllowed := map[string]bool{}
	for _, run := range tagsAndArchs() {
		tags := run.tags
		pkgs := loadTyped(t, run.arch, tags, module+"/...")
		if len(pkgs) < 20 {
			t.Fatalf("tags %q: only %d packages: the check is not looking", tags, len(pkgs))
		}
		agent := agentPackages(t, pkgs)
		inSelf := map[string]bool{}
		var extra []string
		for _, u := range scan(pkgs, agent) {
			if u.g.none {
				extra = append(extra, fmt.Sprintf("%s at %s (never)", u.g.what, u.position))
				continue
			}
			if u.pkg == self {
				inSelf[u.g.what] = true
				if !u.g.listedInSelf {
					continue
				}
			}
			k := key(u.g, u.pkg, u.file, u.fn)
			if _, ok := allowed[k]; ok {
				seenAllowed[k] = true
				continue
			}
			extra = append(extra, fmt.Sprintf("%s at %s, in %s", u.g.what, u.position, u.fn))
		}
		sort.Strings(extra)
		for _, e := range slices.Compact(extra) {
			t.Errorf("tags %q: %s", tags, e)
		}
		for _, g := range allGuards {
			if g.inSelf && !inSelf[g.what] {
				t.Errorf("tags %q: %s is not found in this package: the check is not looking", tags, g.what)
			}
		}
	}
	for k := range allowed {
		if !seenAllowed[k] {
			t.Errorf("a stale entry of the closed list, found in no tag set: %s", k)
		}
	}
}

// The check sees each way where it is used: the observe test's package of
// forbidden reads asks for the kubeconfig twice, and the fixture below uses
// every other way.
func TestTheCallSiteCheckSeesEveryWay(t *testing.T) {
	count := func(pattern string) map[string]int {
		pkgs := loadTyped(t, "amd64", "", pattern)
		agent := map[string]bool{}
		for _, p := range pkgs {
			agent[p.PkgPath] = true
		}
		n := map[string]int{}
		for _, u := range scan(pkgs, agent) {
			n[u.g.what]++
		}
		return n
	}
	if n := count("./internal/agent/observe/testdata/forbidden")[gKubeconfig.what]; n != 2 {
		t.Errorf("%d uses of the kubeconfig found in the forbidden package; it has 2", n)
	}
	got := count("./internal/agent/talosaccess/testdata/otherways")
	want := map[string]int{gSocket.what: 4, gMint.what: 4, gKubeconfig.what: 1, gCAKey.what: 2, gBundle.what: 2, gSign.what: 2, gTLSDial.what: 2}
	for w, n := range want {
		if got[w] != n {
			t.Errorf("%s: %d uses found in the fixture of other ways; it has %d", w, got[w], n)
		}
	}
}

// The mint request is written from the constants: the role and the life
// are constant expressions in the one literal of the request.
func TestTheMintRequestIsWrittenFromConstants(t *testing.T) {
	for _, arch := range agentPlatforms {
		mintRequestOn(t, arch)
	}
}

// mintRequestOn is TestTheMintRequestIsWrittenFromConstants for one
// architecture.
func mintRequestOn(t *testing.T, arch string) {
	pkgs := loadTyped(t, arch, "", self)
	if len(pkgs) != 1 {
		t.Fatalf("%d packages", len(pkgs))
	}
	p := pkgs[0]
	isConst := func(e ast.Expr) bool {
		tv, ok := p.TypesInfo.Types[e]
		return ok && tv.Value != nil
	}
	literals := 0
	for _, f := range p.Syntax {
		ast.Inspect(f, func(n ast.Node) bool {
			cl, ok := n.(*ast.CompositeLit)
			if !ok {
				return true
			}
			tv := p.TypesInfo.Types[cl]
			if tv.Type == nil || types.TypeString(tv.Type, nil) != machiner+"api/machine.GenerateClientConfigurationRequest" {
				return true
			}
			literals++
			fields := map[string]ast.Expr{}
			for _, el := range cl.Elts {
				if kv, ok := el.(*ast.KeyValueExpr); ok {
					if k, ok := kv.Key.(*ast.Ident); ok {
						fields[k.Name] = kv.Value
					}
				}
			}
			if len(fields) != 2 {
				t.Errorf("the request sets %d fields; want Roles and CrtTtl", len(fields))
			}
			roles, ok := fields["Roles"].(*ast.CompositeLit)
			if !ok || len(roles.Elts) != 1 || !isConst(roles.Elts[0]) {
				t.Error("Roles is not one constant")
			}
			ttl, ok := fields["CrtTtl"].(*ast.CallExpr)
			if !ok || len(ttl.Args) != 1 || !isConst(ttl.Args[0]) {
				t.Error("CrtTtl is not made from a constant")
			}
			return true
		})
	}
	if literals != 1 {
		t.Errorf("%d literals of the mint request; want 1", literals)
	}
}

// The package writes no file, logs and prints nothing and exports no
// trace: none of the packages that would do it is imported; of slog only
// the value a holder prints is used, of fmt only the State a holder
// formats to; print and println are not called.
func TestThePackageWritesNoFileAndLogsNothing(t *testing.T) {
	for _, run := range tagsAndArchs() {
		tags := run.tags + " " + run.arch
		pkgs := loadTyped(t, run.arch, run.tags, self)
		p := pkgs[0]
		for _, f := range p.Syntax {
			for _, imp := range f.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				if path == "os" || path == "io/ioutil" || path == "log" || path == "unsafe" || path == "reflect" ||
					strings.HasPrefix(path, "go.opentelemetry.io/") || strings.HasPrefix(path, "k8s.io/klog") {
					t.Errorf("tags %q: %s imports %s", tags, p.Fset.Position(imp.Pos()).Filename, path)
				}
			}
		}
		for id, obj := range p.TypesInfo.Uses {
			if obj.Pkg() == nil {
				if b, ok := obj.(*types.Builtin); ok && (b.Name() == "print" || b.Name() == "println") {
					t.Errorf("tags %q: %s called at %s", tags, b.Name(), p.Fset.Position(id.Pos()))
				}
				continue
			}
			switch path, name := obj.Pkg().Path(), obj.Name(); {
			case path == "log/slog" && name != "StringValue" && name != "Value":
				t.Errorf("tags %q: slog.%s used at %s", tags, name, p.Fset.Position(id.Pos()))
			case path == "fmt" && name != "State" && name != "Write":
				t.Errorf("tags %q: fmt.%s used at %s", tags, name, p.Fset.Position(id.Pos()))
			}
		}
	}
}

// The package's own code names none of crypto/tls's ways to switch off or
// replace the verification of a peer, towards apid and the API server
// alike, in either build.
func TestThePackageNeverSwitchesVerificationOff(t *testing.T) {
	for _, run := range tagsAndArchs() {
		tags := run.tags + " " + run.arch
		seen := 0
		for _, p := range loadTyped(t, run.arch, run.tags, self) {
			for id, obj := range p.TypesInfo.Uses {
				v, ok := obj.(*types.Var)
				if !ok || !v.IsField() || v.Pkg() == nil || v.Pkg().Path() != "crypto/tls" {
					continue
				}
				seen++
				switch v.Name() {
				case "InsecureSkipVerify", "VerifyPeerCertificate", "VerifyConnection":
					t.Errorf("tags %q: %s named at %s", tags, v.Name(), p.Fset.Position(id.Pos()))
				}
			}
		}
		if seen == 0 {
			t.Fatalf("tags %q: no field of crypto/tls seen: the check is not looking", tags)
		}
	}
}

// The probe's connection is used only to close it: every expression whose
// value is a connection (a net.Conn, or a type that is one through its
// pointer, such as crypto/tls.Conn) is either asserted to *tls.Conn or
// the receiver of a call of NetConn or Close, and the result of NetConn
// is itself only closed. Passed as an argument (to a writer of another
// package, or a conversion to io.Writer), assigned, stored in a field,
// returned, sent, put in a literal, its address taken, a method value made
// of it, asserted to another type or switched on by type, it is refused, whoever writes on it afterwards. In the
// package and in the form, in every build and architecture; the package
// holds exactly the probe's four uses.
func TestTheProbesConnectionIsOnlyClosed(t *testing.T) {
	const form = module + "/internal/agent/form/talos"
	for _, run := range tagsAndArchs() {
		tags := run.tags + " " + run.arch
		pkgs := loadTyped(t, run.arch, run.tags, self, form)
		var conn *types.Interface
		for _, p := range pkgs {
			if p.PkgPath != self {
				continue
			}
			for _, imp := range p.Types.Imports() {
				if imp.Path() == "net" {
					if tn, ok := imp.Scope().Lookup("Conn").(*types.TypeName); ok {
						conn, _ = tn.Type().Underlying().(*types.Interface)
					}
				}
			}
		}
		if conn == nil {
			t.Fatalf("tags %q: net.Conn not found through the package's imports: the check is not looking", tags)
		}
		isConn := func(typ types.Type) bool {
			if _, ok := typ.(*types.Tuple); ok {
				return false
			}
			if types.Implements(typ, conn) {
				return true
			}
			_, isPtr := typ.(*types.Pointer)
			_, isIface := typ.Underlying().(*types.Interface)
			return !isPtr && !isIface && types.Implements(types.NewPointer(typ), conn)
		}
		closedAt := map[string]int{}
		for _, p := range pkgs {
			parents := map[ast.Node]ast.Node{}
			for _, f := range p.Syntax {
				var stack []ast.Node
				ast.Inspect(f, func(n ast.Node) bool {
					if n == nil {
						stack = stack[:len(stack)-1]
						return true
					}
					if len(stack) > 0 {
						parents[n] = stack[len(stack)-1]
					}
					stack = append(stack, n)
					return true
				})
			}
			for e, tv := range p.TypesInfo.Types {
				if tv.IsType() || tv.IsNil() || tv.Type == nil || !isConn(tv.Type) {
					continue
				}
				where := p.Fset.Position(e.Pos())
				ok := false
				switch par := parents[e].(type) {
				case *ast.TypeAssertExpr:
					// Not to another type, which would hide the connection, and
					// not in a type switch, whose assertion names no type.
					ok = par.X == e && par.Type != nil && types.TypeString(p.TypesInfo.TypeOf(par.Type), nil) == "*crypto/tls.Conn"
				case *ast.SelectorExpr:
					call, isCall := parents[par].(*ast.CallExpr)
					ok = par.X == e && (par.Sel.Name == "Close" || par.Sel.Name == "NetConn") && isCall && call.Fun == par
				}
				if !ok {
					t.Errorf("tags %q: a connection is used at %s other than by an assertion to *tls.Conn, NetConn or Close", tags, where)
					continue
				}
				closedAt[p.PkgPath]++
			}
		}
		if closedAt[self] != 4 || closedAt[form] != 0 {
			t.Errorf("tags %q: %d uses of a connection in the package and %d in the form; want the probe's 4 and none", tags, closedAt[self], closedAt[form])
		}
	}
}
