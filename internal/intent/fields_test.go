package intent

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
)

// machineryDir is the source of the pinned machinery.
func machineryDir(t *testing.T) string {
	t.Helper()
	out, err := exec.Command("go", "list", "-m", "-f", "{{.Dir}}", "github.com/siderolabs/talos/pkg/machinery").Output()
	if err != nil {
		t.Fatalf("go list the machinery: %v", err)
	}
	return strings.TrimSpace(string(out))
}

// registeredKinds are the document kinds the pinned machinery registers:
// the first argument of every registry.Register call in its config types,
// a string or a constant of the same package.
func registeredKinds(t *testing.T) []string {
	t.Helper()
	root := filepath.Join(machineryDir(t), "config", "types")
	fset := token.NewFileSet()
	consts := map[string]map[string]string{} // package dir -> name -> value
	type call struct {
		dir string
		arg ast.Expr
	}
	var calls []call
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return err
		}
		f, err := parser.ParseFile(fset, path, nil, 0)
		if err != nil {
			return err
		}
		dir := filepath.Dir(path)
		if consts[dir] == nil {
			consts[dir] = map[string]string{}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			switch v := n.(type) {
			case *ast.ValueSpec:
				for i, name := range v.Names {
					if i < len(v.Values) {
						if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							consts[dir][name.Name], _ = strconv.Unquote(lit.Value)
						}
					}
				}
			case *ast.CallExpr:
				if sel, ok := v.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Register" {
					if x, ok := sel.X.(*ast.Ident); ok && x.Name == "registry" && len(v.Args) > 0 {
						calls = append(calls, call{dir, v.Args[0]})
					}
				}
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, c := range calls {
		switch a := c.arg.(type) {
		case *ast.BasicLit:
			s, _ := strconv.Unquote(a.Value)
			kinds = append(kinds, s)
		case *ast.Ident:
			s, ok := consts[c.dir][a.Name]
			if !ok {
				t.Fatalf("registry.Register(%s) in %s: the constant is not a string of its package", a.Name, c.dir)
			}
			kinds = append(kinds, s)
		default:
			t.Fatalf("registry.Register in %s with an argument this test cannot read", c.dir)
		}
	}
	sort.Strings(kinds)
	if len(kinds) < 50 {
		t.Fatalf("only %d registrations found in %s", len(kinds), root)
	}
	return kinds
}

// documentType is the Go type the machinery decodes a kind into, or nil.
func documentType(kind string) reflect.Type {
	if kind == "v1alpha1" {
		return reflect.TypeOf(v1alpha1.Config{})
	}
	for _, text := range []string{"apiVersion: v1alpha1\nkind: " + kind + "\nname: probe\n", "apiVersion: v1alpha1\nkind: " + kind + "\n"} {
		cfg, err := configloader.NewFromBytes([]byte(text), configloader.WithNoValidation())
		if err == nil && len(cfg.Documents()) == 1 {
			return reflect.TypeOf(cfg.Documents()[0])
		}
	}
	return nil
}
