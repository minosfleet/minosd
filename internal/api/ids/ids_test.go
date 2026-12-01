package ids

import (
	"strings"
	"testing"
)

// TestNewClusterHasTheForm: what New makes for a cluster is what Cluster
// accepts, so the hub never hands out an id its clients refuse.
func TestNewClusterHasTheForm(t *testing.T) {
	for range 100 {
		if id := New(ClusterPrefix); !Cluster(id) {
			t.Fatalf("New(%q) = %q, which Cluster refuses", ClusterPrefix, id)
		}
	}
}

func TestCluster(t *testing.T) {
	hex24 := strings.Repeat("0a", 12)
	for _, s := range []string{
		"", "test12", "c-1", "cl-", "cl-" + hex24[:23], "cl-" + hex24 + "0",
		"cl-" + strings.ToUpper(hex24), "CL-" + hex24, "op-" + hex24,
		"cl-" + hex24 + "\n", " cl-" + hex24, "cl_" + hex24,
	} {
		if Cluster(s) {
			t.Errorf("Cluster(%q) = true", s)
		}
	}
	if !Cluster("cl-" + hex24) {
		t.Errorf("Cluster(%q) = false", "cl-"+hex24)
	}
}
