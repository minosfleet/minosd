// Package gen builds the allow-list of one Talos line from the Talos
// machinery this program is linked with: every registered document kind,
// every leaf path of its Go type, classified by the rules of the allowlist
// package.
//
// The machinery keeps its registry of kinds in an internal package, so the
// kinds are read from the machinery's source in the module cache: every call
// of registry.Register. Each kind found is then built through the public
// loader, which fails for a kind that is not registered, so a wrong reading
// of the source cannot pass unnoticed in that direction; a Register call
// this code cannot read stops the generation.
package gen

import (
	"errors"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config/config"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
)

// MachineryModule is the module the configuration types come from.
const MachineryModule = "github.com/siderolabs/talos/pkg/machinery"

// Machinery returns the version of the Talos machinery linked into this
// program and the directory of its source in the module cache.
func Machinery() (version, dir string, err error) {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "", "", errors.New("gen: this program has no build information")
	}
	for _, dep := range info.Deps {
		if dep.Path != MachineryModule {
			continue
		}
		if dep.Replace != nil {
			return "", "", fmt.Errorf("gen: %s is replaced in this build; the list must come from a released version", MachineryModule)
		}
		out, err := exec.Command("go", "env", "GOMODCACHE").Output()
		if err != nil {
			return "", "", fmt.Errorf("gen: go env GOMODCACHE: %w", err)
		}
		dir := filepath.Join(strings.TrimSpace(string(out)), filepath.FromSlash(MachineryModule)+"@"+dep.Version)
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			return "", "", fmt.Errorf("gen: the source of %s %s is not in the module cache at %s", MachineryModule, dep.Version, dir)
		}
		return dep.Version, dir, nil
	}
	return "", "", fmt.Errorf("gen: %s is not linked into this program", MachineryModule)
}

// Line returns the Talos line of a machinery version: "1.14" for "v1.14.5".
func Line(version string) (string, error) {
	parts := strings.Split(strings.TrimPrefix(version, "v"), ".")
	if len(parts) != 3 || strings.ContainsAny(parts[2], "-+") {
		return "", fmt.Errorf("gen: %q is not a released version", version)
	}
	for _, p := range parts {
		if _, err := strconv.Atoi(p); err != nil {
			return "", fmt.Errorf("gen: %q is not a released version", version)
		}
	}
	return parts[0] + "." + parts[1], nil
}

// Kinds returns the document kinds the machinery at dir registers, sorted.
// The legacy document is returned as allowlist.LegacyKind.
func Kinds(dir string) ([]string, error) {
	root := filepath.Join(dir, "config", "types")
	fset := token.NewFileSet()
	// Per directory: its files, and its string constants.
	files := map[string][]*ast.File{}
	consts := map[string]map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		pkgDir := filepath.Dir(path)
		files[pkgDir] = append(files[pkgDir], f)
		if consts[pkgDir] == nil {
			consts[pkgDir] = map[string]string{}
		}
		for _, decl := range f.Decls {
			gd, ok := decl.(*ast.GenDecl)
			if !ok || gd.Tok != token.CONST {
				continue
			}
			for _, spec := range gd.Specs {
				vs := spec.(*ast.ValueSpec)
				for i, name := range vs.Names {
					if i >= len(vs.Values) {
						continue
					}
					if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
						if s, err := strconv.Unquote(lit.Value); err == nil {
							consts[pkgDir][name.Name] = s
						}
					}
				}
			}
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("gen: reading the machinery source: %w", err)
	}

	seen := map[string]bool{}
	calls := 0
	for pkgDir, fs := range files {
		for _, f := range fs {
			var ferr error
			ast.Inspect(f, func(n ast.Node) bool {
				call, ok := n.(*ast.CallExpr)
				if !ok || ferr != nil {
					return ferr == nil
				}
				sel, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || sel.Sel.Name != "Register" {
					return true
				}
				if x, ok := sel.X.(*ast.Ident); !ok || x.Name != "registry" {
					return true
				}
				calls++
				pos := fset.Position(call.Pos())
				if len(call.Args) != 2 {
					ferr = fmt.Errorf("gen: %s: registry.Register with %d arguments", pos, len(call.Args))
					return false
				}
				kind, err := constString(call.Args[0], f, pkgDir, dir, consts)
				if err != nil {
					ferr = fmt.Errorf("gen: %s: the kind of this registry.Register call cannot be read: %w", pos, err)
					return false
				}
				if seen[kind] {
					ferr = fmt.Errorf("gen: %s: kind %q is registered twice", pos, kind)
					return false
				}
				seen[kind] = true
				return true
			})
			if ferr != nil {
				return nil, ferr
			}
		}
	}
	if calls == 0 {
		return nil, fmt.Errorf("gen: no registry.Register call under %s", root)
	}
	kinds := make([]string, 0, len(seen))
	for k := range seen {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	return kinds, nil
}

func constString(e ast.Expr, f *ast.File, pkgDir, moduleDir string, consts map[string]map[string]string) (string, error) {
	switch x := e.(type) {
	case *ast.BasicLit:
		if x.Kind == token.STRING {
			return strconv.Unquote(x.Value)
		}
	case *ast.Ident:
		if s, ok := consts[pkgDir][x.Name]; ok {
			return s, nil
		}
		return "", fmt.Errorf("constant %s has no string value in its package", x.Name)
	case *ast.SelectorExpr:
		pkg, ok := x.X.(*ast.Ident)
		if !ok {
			break
		}
		for _, imp := range f.Imports {
			path, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				continue
			}
			name := path[strings.LastIndex(path, "/")+1:]
			if imp.Name != nil {
				name = imp.Name.Name
			}
			if name != pkg.Name || !strings.HasPrefix(path, MachineryModule+"/") {
				continue
			}
			dir := filepath.Join(moduleDir, filepath.FromSlash(strings.TrimPrefix(path, MachineryModule+"/")))
			if s, ok := consts[dir][x.Sel.Name]; ok {
				return s, nil
			}
		}
		return "", fmt.Errorf("constant %s.%s was not found", pkg.Name, x.Sel.Name)
	}
	return "", errors.New("not a string constant")
}

// Document returns an empty document of a kind, built by the machinery's
// loader.
func Document(kind string) (config.Document, error) {
	src := "apiVersion: v1alpha1\nkind: " + kind + "\n"
	if kind == allowlist.LegacyKind {
		src = "version: v1alpha1\nmachine: {}\n"
	}
	docs, err := load([]byte(src))
	if err != nil {
		return nil, fmt.Errorf("gen: kind %s: %w", kind, err)
	}
	if len(docs) != 1 {
		return nil, fmt.Errorf("gen: kind %s: the loader returned %d documents", kind, len(docs))
	}
	got := docs[0].Kind()
	if got == "" {
		got = allowlist.LegacyKind
	}
	if got != kind {
		return nil, fmt.Errorf("gen: kind %s: the loader returned a document of kind %s", kind, got)
	}
	return docs[0], nil
}

// Generate returns the version of the linked machinery and the classified
// list of every leaf path of every kind it registers. It fails when a leaf
// cannot be classified.
func Generate(reviewed allowlist.Reviewed) (version string, entries []allowlist.Entry, err error) {
	version, dir, err := Machinery()
	if err != nil {
		return "", nil, err
	}
	kinds, err := Kinds(dir)
	if err != nil {
		return "", nil, err
	}
	for _, kind := range kinds {
		doc, err := Document(kind)
		if err != nil {
			return "", nil, err
		}
		leaves, err := allowlist.TypeLeaves(reflect.TypeOf(doc))
		if err != nil {
			return "", nil, fmt.Errorf("gen: kind %s: %w", kind, err)
		}
		for _, leaf := range leaves {
			e, err := allowlist.Classify(kind, leaf, reviewed)
			if err != nil {
				return "", nil, err
			}
			entries = append(entries, e)
		}
	}
	allowlist.SortEntries(entries)
	return version, entries, nil
}
