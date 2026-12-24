package intent

import (
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// The old forms are read and written no more: the API's contract names
// neither, and no code of the programs names one but what tells a row an
// earlier release saved from the others.
func TestTheOldFormsAreInNoContractAndNoWrite(t *testing.T) {
	const root = "../.."
	b, err := os.ReadFile(filepath.Join(root, "api", "openapi.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if m := regexp.MustCompile(`(?m)^ *- "?(patches|whole)"?$`).FindAllString(string(b), -1); slices.ContainsFunc(m, func(l string) bool { return !strings.Contains(l, "patches") }) {
		t.Errorf("the contract names an old form: %q", m)
	}
	if regexp.MustCompile(`(?m)^ +form:$`).Match(b) {
		t.Error("the contract has a field named form")
	}
	// Where a kept row is told by its form, and nothing is written.
	reads := []string{"internal/intent/oldform.go", "internal/intent/intentview/oldform.go", "internal/intent/intentview/views.go", "internal/history/history.go", "internal/api/memory/intent.go"}
	names := regexp.MustCompile(`\bForm(Patches|Whole)\b|Form: *"(patches|whole)"`)
	seen := map[string]bool{}
	for _, dir := range []string{"internal", "cmd"} {
		err := filepath.WalkDir(filepath.Join(root, dir), func(path string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") || strings.Contains(path, "storetest") {
				return err
			}
			src, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			if names.Match(src) {
				rel, _ := filepath.Rel(root, path)
				if seen[filepath.ToSlash(rel)] = true; !slices.Contains(reads, filepath.ToSlash(rel)) {
					t.Errorf("%s names an old form", rel)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, r := range reads {
		if !seen[r] {
			t.Errorf("%s names no old form: take it off the list", r)
		}
	}
}

// A kept row without a form is of the releases that had patches alone.
func TestOldFormOf(t *testing.T) {
	for form, want := range map[string]string{"": FormPatches, "patches": FormPatches, "whole": FormWhole, "settings": ""} {
		if got := OldFormOf(form); got != want {
			t.Errorf("%q: %q, want %q", form, got, want)
		}
	}
}
