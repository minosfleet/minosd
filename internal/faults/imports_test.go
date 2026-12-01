// Package faults holds the test kits that make the hub's storage and network
// fail (faultstore, faultnet). Its test holds that only tests use them.
package faults

import (
	"go/parser"
	"go/token"
	"io/fs"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const (
	module = "github.com/minosfleet/minosd"
	kits   = module + "/internal/faults"
	root   = "../.."
)

// imports returns every import of every Go file of the module that is not
// a test, by the file's path; the kits themselves are left out.
func imports(t *testing.T) map[string][]string {
	t.Helper()
	out := map[string][]string{}
	fset := token.NewFileSet()
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case "node_modules", ".git", "testdata", "vendor":
				return filepath.SkipDir
			}
			if rel, _ := filepath.Rel(root, path); filepath.ToSlash(rel) == "internal/faults" {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(fset, path, nil, parser.ImportsOnly)
		if err != nil {
			return err
		}
		for _, imp := range f.Imports {
			p, err := strconv.Unquote(imp.Path.Value)
			if err != nil {
				return err
			}
			out[path] = append(out[path], p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// No package of the product imports a fault kit: the kits are for tests,
// and a build of minosd or its agent carries none of them.
func TestOnlyTestsImportTheKits(t *testing.T) {
	files := imports(t)
	if len(files) < 50 {
		t.Fatalf("only %d files of the module were read: the walk does not see the module", len(files))
	}
	for path, imps := range files {
		for _, p := range imps {
			if p == kits || strings.HasPrefix(p, kits+"/") {
				t.Errorf("%s imports %s: a fault kit is for tests only", path, p)
			}
		}
	}
}
