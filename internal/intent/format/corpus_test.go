package format

import (
	"os"
	"path/filepath"
	"testing"
)

// The texts of package intent's corpus, Talos's own generated
// configurations and patches from its documentation among them: Format
// lays each out without a refusal, the check against the text included,
// and a second format changes nothing.
func TestTheCorpusFormats(t *testing.T) {
	files, err := filepath.Glob("../testdata/corpus/*.yaml")
	if err != nil || len(files) < 10 {
		t.Fatalf("the corpus: %d files, %v", len(files), err)
	}
	for _, path := range files {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range []Action{Layout, SchemaOrder, Rewrite} {
			r := Do(string(raw), a)
			if len(r.Refusals) > 0 {
				if a == Rewrite && r.Refusals[0].Reason == ChangesMeaning {
					continue // a generated configuration that allows scheduling on control planes
				}
				t.Errorf("%s, %s: refused %+v", filepath.Base(path), a, r.Refusals)
				continue
			}
			again := Do(r.Text, a)
			if again.Text != r.Text || len(again.Changes) != 0 {
				t.Errorf("%s, %s: a second format changes it again: %+v", filepath.Base(path), a, again.Changes)
			}
		}
	}
}
