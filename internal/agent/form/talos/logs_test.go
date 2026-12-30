package talos

import (
	"go/ast"
	"go/types"
	"os"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/tools/go/packages"
)

// agentPlatforms are the architectures the agent's images are built for
// (build/image/.ko.yaml); every file of each is checked.
var agentPlatforms = []string{"amd64", "arm64"}

// osNames are the names of package os the form may use: reads of the
// process and of a file's information. No file is opened, nothing is
// printed to the process's output, nothing is written.
var osNames = map[string]bool{"Getenv": true, "Geteuid": true, "Getuid": true, "Lstat": true}

// The form prints, logs and traces nothing, and its errors are fixed
// words: it imports no package that prints or logs (fmt among them, so no
// error carries a value), calls neither print nor println, uses of package
// os only reads, and makes each error of a constant. So the derived digest
// key, the cluster's secret, the machine's configuration and the minted
// key reach no line of the container's log through this package. Checked
// as the agent is built, for every architecture of its images.
func TestTheFormLogsNothing(t *testing.T) {
	for _, arch := range agentPlatforms {
		cfg := &packages.Config{
			Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo,
			Env:  append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0"),
		}
		pkgs, err := packages.Load(cfg, ".")
		if err != nil || len(pkgs) != 1 || packages.PrintErrors(pkgs) > 0 {
			t.Fatalf("%s: load: %v", arch, err)
		}
		p := pkgs[0]
		if len(p.Syntax) < 7 {
			t.Fatalf("%s: %d files loaded: the check is not looking", arch, len(p.Syntax))
		}
		at := func(n ast.Node) string { return arch + ": " + p.Fset.Position(n.Pos()).String() }
		news := 0
		for _, f := range p.Syntax {
			for _, imp := range f.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				switch {
				case path == "fmt" || path == "log" || path == "log/slog" || path == "io/ioutil" || path == "unsafe" ||
					path == "reflect" || path == "runtime/debug" || strings.HasPrefix(path, "go.opentelemetry.io/") ||
					strings.HasPrefix(path, "k8s.io/klog"):
					t.Errorf("%s imports %s", at(imp), path)
				}
			}
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
					if b, ok := p.TypesInfo.Uses[id].(*types.Builtin); ok && (b.Name() == "print" || b.Name() == "println") {
						t.Errorf("%s calls %s", at(call), b.Name())
					}
				}
				if sel, ok := call.Fun.(*ast.SelectorExpr); ok {
					if fn, ok := p.TypesInfo.Uses[sel.Sel].(*types.Func); ok && fn.Pkg() != nil && fn.Pkg().Path() == "errors" && fn.Name() == "New" {
						news++
						if len(call.Args) != 1 || p.TypesInfo.Types[call.Args[0]].Value == nil {
							t.Errorf("%s makes an error of a value, not of fixed words", at(call))
						}
					}
				}
				return true
			})
		}
		for id, obj := range p.TypesInfo.Uses {
			if obj.Pkg() != nil && obj.Pkg().Path() == "os" && !osNames[obj.Name()] {
				t.Errorf("%s uses os.%s", at(id), obj.Name())
			}
		}
		if news < 10 {
			t.Errorf("%s: %d errors made: the check is not looking", arch, news)
		}
	}
}
