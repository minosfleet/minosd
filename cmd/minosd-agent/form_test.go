package main

import (
	"go/ast"
	"os"
	"strings"
	"testing"
)

// The observe build's command makes nothing of its surroundings itself:
// the Talos credential, the clients and objects of Kubernetes, the CA file
// and the host's name come from the form (here). The manage build's files
// are left out: their own clients of Kubernetes are not the form's yet.
//
// It reads the text, so it guards against a slip, not against intent: a
// name under an import alias, or here assigned anew in a function, passes.
func TestTheObserveCommandTakesItsSurroundingsFromTheForm(t *testing.T) {
	own := map[string]bool{
		"observe.MountedTalosConfig": true, "observe.InClusterNodes": true, "observe.InClusterSystemWorkloads": true,
		"observe.InClusterSecrets": true, "observe.SecretKeyStore": true, "observe.NodesOf": true,
		"kube.InCluster": true, "kube.IdentityStore": true, "kube.Going": true,
		"clusterca.OfPod": true, "clusterca.PodFile": true, "os.Hostname": true,
	}
	files, heres := 0, 0
	for _, w := range wiredFiles(t, ".") {
		src, err := os.ReadFile(w.name)
		if err != nil {
			t.Fatal(err)
		}
		if strings.HasPrefix(string(src), "//go:build manage\n") {
			continue
		}
		files++
		ast.Inspect(w.f, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.SelectorExpr:
				if own[text(n)] {
					t.Errorf("%s: %s is made by the command, not taken from the form", w.fset.Position(n.Pos()), text(n))
				}
			case *ast.ValueSpec:
				for i, name := range n.Names {
					if name.Name == "here" {
						heres++
						if len(n.Values) <= i || text(n.Values[i]) != "pod.Form{...}" {
							t.Errorf("%s: here is not the pod's form", w.fset.Position(n.Pos()))
						}
					}
				}
			}
			return true
		})
	}
	if files < 2 || heres != 1 {
		t.Errorf("%d files of the observe build read, %d forms declared: the check is not looking", files, heres)
	}
}
