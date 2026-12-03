package intent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheCorpusIsAccepted: real configuration without the cluster's secrets
// is accepted whole: the output of talosctl gen config for each supported
// Talos line with the fields Talos redacts taken out, and the patches owners
// write for the kubelet, the control plane, sysctls, the network, the CNI,
// disk encryption and the documents of Talos 1.14.
func TestTheCorpusIsAccepted(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "corpus", "*.yaml"))
	if err != nil || len(files) < 12 {
		t.Fatalf("the corpus: %d files, %v", len(files), err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			paths, refused := Check(string(b))
			if refused != nil {
				t.Errorf("refused:\n%s", strings.Join(parts(refused), "\n"))
			}
			if len(paths) == 0 {
				t.Error("no paths")
			}
		})
	}
}
