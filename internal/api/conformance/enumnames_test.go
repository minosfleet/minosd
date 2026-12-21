package conformance_test

import (
	"fmt"
	"os"
	"sort"
	"testing"

	"go.yaml.in/yaml/v3"
)

// Every enum of the contract that names its Go constants (x-enum-varnames)
// names each value once: the generator pairs names with values by
// position, so a value added in the middle without its name renames every
// constant after it (ApplyWarningMayBlockImages once read
// "returnsToDefault"), and the build catches that only where a shifted
// constant is used; one added at the end gets a Go name without its type's
// prefix.
func TestEveryEnumNamesItsValuesInOrder(t *testing.T) {
	b, err := os.ReadFile(contractPath)
	if err != nil {
		t.Fatal(err)
	}
	var doc any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	problems := enumNameProblems(doc, "")
	sort.Strings(problems)
	for _, p := range problems {
		t.Error(p)
	}
}

// The check sees a shifted list: a value without its name.
func TestEnumNamesSeeAShiftedList(t *testing.T) {
	doc := map[string]any{"S": map[string]any{
		"enum":            []any{"a", "returnsToDefault", "mayBlockImages"},
		"x-enum-varnames": []any{"SA", "SMayBlockImages"},
	}}
	if len(enumNameProblems(doc, "")) == 0 {
		t.Error("a list one name short passes")
	}
	doc["S"].(map[string]any)["x-enum-varnames"] = []any{"SA", "SA", "SMayBlockImages"}
	if len(enumNameProblems(doc, "")) == 0 {
		t.Error("a name given twice passes")
	}
	doc["S"].(map[string]any)["x-enum-varnames"] = []any{"SA", "SReturnsToDefault", "SMayBlockImages"}
	if p := enumNameProblems(doc, ""); len(p) != 0 {
		t.Errorf("a right list is refused: %v", p)
	}
}

// enumNameProblems walks the document and says, for each schema with both
// enum and x-enum-varnames, where they do not pair up.
func enumNameProblems(node any, at string) []string {
	var out []string
	switch n := node.(type) {
	case map[string]any:
		values, hasEnum := n["enum"].([]any)
		names, hasNames := n["x-enum-varnames"].([]any)
		if hasEnum && hasNames {
			if len(values) != len(names) {
				out = append(out, fmt.Sprintf("%s: %d values, %d names", at, len(values), len(names)))
			}
			seen := map[string]bool{}
			for _, n := range names {
				if name := fmt.Sprint(n); seen[name] {
					out = append(out, fmt.Sprintf("%s: the name %q is given twice", at, name))
				} else {
					seen[name] = true
				}
			}
		}
		for k, v := range n {
			out = append(out, enumNameProblems(v, at+"/"+k)...)
		}
	case []any:
		for i, v := range n {
			out = append(out, enumNameProblems(v, fmt.Sprintf("%s[%d]", at, i))...)
		}
	}
	return out
}
