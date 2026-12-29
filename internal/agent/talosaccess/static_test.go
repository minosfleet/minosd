package talosaccess

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"sort"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

const (
	module   = "github.com/minosfleet/minosd"
	self     = module + "/internal/agent/talosaccess"
	machiner = "github.com/siderolabs/talos/pkg/machinery/"
)

// guarded names what only this package may use, or nothing may.
type guarded struct {
	what  string
	match func(pkgPath, name string) bool
	// in limits the rule to packages whose path starts so; empty: all.
	in []string
	// none: no package may use it, this one included.
	none bool
}

var guards = []guarded{
	{what: "machined's socket (client.WithUnixSocket)", match: func(p, n string) bool {
		return p == machiner+"client" && n == "WithUnixSocket"
	}},
	{what: "the mint (GenerateClientConfiguration)", match: func(p, n string) bool {
		return (p == machiner+"client" || p == machiner+"api/machine") && n == "GenerateClientConfiguration"
	}},
	{what: "a CA key of a machine configuration (IssuingCA)", match: func(p, n string) bool {
		return strings.HasPrefix(p, machiner+"config") && n == "IssuingCA"
	}},
	{what: "a signing of a certificate (x509.CreateCertificate)", match: func(p, n string) bool {
		return p == "crypto/x509" && n == "CreateCertificate"
	}, in: []string{module + "/internal/agent/", module + "/cmd/minosd-agent"}},
	{what: "the administrator's kubeconfig (Kubeconfig)", match: func(p, n string) bool {
		return (p == machiner+"client" || p == machiner+"api/machine") && (n == "Kubeconfig" || n == "KubeconfigRaw")
	}, none: true},
}

// uses lists, for each guard, the places of non-test code that use what it
// guards, as "package: file:line".
func uses(pkgs []*packages.Package) map[string][]string {
	out := map[string][]string{}
	for _, p := range pkgs {
		if p.TypesInfo == nil {
			continue
		}
		for id, obj := range p.TypesInfo.Uses {
			fn, ok := obj.(*types.Func)
			if !ok || fn.Pkg() == nil {
				continue
			}
			for _, g := range guards {
				if !g.match(fn.Pkg().Path(), fn.Name()) {
					continue
				}
				if len(g.in) > 0 && !slices.ContainsFunc(g.in, func(pre string) bool { return strings.HasPrefix(p.PkgPath, pre) }) {
					continue
				}
				pos := p.Fset.Position(id.Pos())
				out[g.what] = append(out[g.what], fmt.Sprintf("%s: %s:%d", p.PkgPath, pos.Filename, pos.Line))
			}
		}
	}
	for k := range out {
		sort.Strings(out[k])
	}
	return out
}

func loadTyped(t *testing.T, tags string, patterns ...string) []*packages.Package {
	t.Helper()
	cfg := &packages.Config{
		Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
		Dir:  "../../..",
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
			t.Fatalf("load %s: %v", p.PkgPath, e)
		}
	}
	return pkgs
}

// Over the whole module, in both builds: this package is the one place that
// opens machined's socket, mints a key, reads a CA key of a machine
// configuration and signs a certificate in the agent; nothing asks for the
// administrator's kubeconfig.
func TestOnlyThisPackageOpensTheSocketMintsAndSigns(t *testing.T) {
	for _, tags := range []string{"", "manage"} {
		pkgs := loadTyped(t, tags, module+"/...")
		if len(pkgs) < 20 {
			t.Fatalf("tags %q: only %d packages: the check is not looking", tags, len(pkgs))
		}
		got := uses(pkgs)
		for _, g := range guards {
			var here, elsewhere []string
			for _, u := range got[g.what] {
				if strings.HasPrefix(u, self+": ") {
					here = append(here, u)
				} else {
					elsewhere = append(elsewhere, u)
				}
			}
			switch {
			case g.none && len(got[g.what]) != 0:
				t.Errorf("tags %q: %s is used at %v; never", tags, g.what, got[g.what])
			case !g.none && len(elsewhere) != 0:
				t.Errorf("tags %q: %s is used outside this package at %v", tags, g.what, elsewhere)
			case !g.none && len(here) == 0:
				t.Errorf("tags %q: %s is not found in this package: the check is not looking", tags, g.what)
			}
		}
	}
}

// The check finds the administrator's kubeconfig where it is asked for: in
// the observe test's package of forbidden reads.
func TestTheCallSiteCheckSeesAKubeconfigCall(t *testing.T) {
	got := uses(loadTyped(t, "", "./internal/agent/observe/testdata/forbidden"))
	if n := len(got["the administrator's kubeconfig (Kubeconfig)"]); n != 2 {
		t.Errorf("%d uses of Kubeconfig found in the forbidden package; it has 2", n)
	}
}

// The mint request is written from the constants: the role and the life
// are constant expressions in the one literal of the request.
func TestTheMintRequestIsWrittenFromConstants(t *testing.T) {
	pkgs := loadTyped(t, "", self)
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

// The package writes no file, logs nothing and exports no trace: none of
// the packages that would do it is imported, and of slog only the value a
// holder prints is used.
func TestThePackageWritesNoFileAndLogsNothing(t *testing.T) {
	for _, tags := range []string{"", "manage"} {
		pkgs := loadTyped(t, tags, self)
		p := pkgs[0]
		for _, f := range p.Syntax {
			for _, imp := range f.Imports {
				path := strings.Trim(imp.Path.Value, `"`)
				if path == "os" || path == "io/ioutil" || path == "log" || path == "unsafe" ||
					strings.HasPrefix(path, "go.opentelemetry.io/") || strings.HasPrefix(path, "k8s.io/klog") {
					t.Errorf("tags %q: %s imports %s", tags, p.Fset.Position(imp.Pos()).Filename, path)
				}
			}
		}
		for id, obj := range p.TypesInfo.Uses {
			if obj.Pkg() != nil && obj.Pkg().Path() == "log/slog" && obj.Name() != "StringValue" && obj.Name() != "Value" {
				t.Errorf("tags %q: slog.%s used at %s", tags, obj.Name(), p.Fset.Position(id.Pos()))
			}
		}
	}
}
