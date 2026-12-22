package linkclient

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Each reason an agent gives for a machine without settings is said in the
// console's words, with what the owner can do; a word for no reason is
// left over.
func TestEachReasonForNoSettingsHasItsWords(t *testing.T) {
	f, err := parser.ParseFile(token.NewFileSet(), "configimport.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	reasons := map[string]bool{}
	ast.Inspect(f, func(n ast.Node) bool {
		if v, ok := n.(*ast.ValueSpec); ok && strings.HasPrefix(v.Names[0].Name, "Settings") {
			s, err := strconv.Unquote(v.Values[0].(*ast.BasicLit).Value)
			if err != nil {
				t.Fatal(err)
			}
			reasons[s] = true
		}
		return true
	})
	if len(reasons) < 8 {
		t.Fatalf("%d reasons read: %v", len(reasons), reasons)
	}
	src, err := os.ReadFile("../../../web/src/screens/ClusterConfigImport.tsx")
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(src), "const settingsWords: Record<string, string> = {")
	if !ok {
		t.Fatal("the console's table of words is not where this test reads it")
	}
	table, _, _ = strings.Cut(table, "\n};")
	words := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^  (\w+): "[^"]{20,}",$`).FindAllStringSubmatch(table, -1) {
		words[m[1]] = true
	}
	for r := range reasons {
		if !words[r] {
			t.Errorf("the console has no words for %q", r)
		}
	}
	for w := range words {
		if !reasons[w] {
			t.Errorf("the console has words for %q, which no agent says", w)
		}
	}
}
