package describe

import (
	"context"
	"path"
	"regexp"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// plainPrivateKey is the header of a private key's PEM block, its spaces
// removed: written here apart from the scan it judges.
var plainPrivateKey = regexp.MustCompile(`-----BEGIN[A-Z0-9]*PRIVATEKEY(BLOCK)?-----`)

// dotFirst is a path with an element that starts with a dot (".." too), or
// that Windows may read as the short name of one.
var dotFirst = regexp.MustCompile(`(^|/)\.|~[0-9]`)

func plainKey(s string) bool {
	return plainPrivateKey.MatchString(strings.Join(strings.Fields(s), ""))
}

// FuzzCheckUpload holds what a hub promises of a description it keeps: no
// private key in any file, no path outside the description's directory,
// and a text it would keep again; and that no problem quotes a key.
func FuzzCheckUpload(f *testing.F) {
	const head = `apiVersion: minosd.io/v1alpha1
kind: ClusterDescription
`
	u := exampleUpload(f)
	f.Add(u.Files[0].Text, u.Files[1].Path, u.Files[1].Text)
	f.Add(u.Files[0].Text, u.Files[2].Path, u.Files[2].Text)
	f.Add(head+"metadata: {name: a}\n", "a.yaml", "machine: {}\n")
	f.Add(head+"metadata: {name: \"\\x2d----BEGIN PRIVATE KEY-----\"}\n", "a.yaml", "machine: {}\n")
	// A path no hub keeps, named by a layer: without one the file would be
	// refused as unnamed, whatever its path.
	for _, name := range []string{"../a.yaml", "/a.yaml", "patches//a.yaml", ".git/hooks/pre-commit", ".x/a.yaml", "patches/.a.yaml", "GIT~1/a.yaml"} {
		f.Add(u.Files[0].Text+"    - to: all\n      file: "+name+"\n", name, "machine:\n  sysctls:\n    vm.x: \"1\"\n")
	}
	f.Fuzz(func(t *testing.T, description, name, layer string) {
		// The example's other files stay, so that a changed description
		// still finds its layers; the fuzzed layer replaces or joins them.
		up := Upload{File: "cluster.yaml", Files: []UploadFile{{Path: "cluster.yaml", Text: description}}}
		replaced := false
		for _, file := range u.Files[1:] {
			if file.Path == name {
				file.Text, replaced = layer, true
			}
			up.Files = append(up.Files, file)
		}
		if !replaced {
			up.Files = append(up.Files, UploadFile{Path: name, Text: layer})
		}
		d, problems, err := CheckUpload(context.Background(), up)
		if err != nil {
			return
		}
		for _, p := range problems {
			if plainKey(p.What) || plainKey(p.Where) {
				t.Fatal("a problem quotes a private key")
			}
		}
		if d == nil {
			if len(problems) == 0 {
				t.Fatal("neither a description nor a problem")
			}
			return
		}
		if len(problems) > 0 {
			t.Fatal("a description with problems")
		}
		for _, file := range up.Files {
			if path.IsAbs(file.Path) || path.Clean(file.Path) != file.Path || dotFirst.MatchString(file.Path) {
				t.Fatalf("a kept path %q", file.Path)
			}
			if plainKey(file.Text) || valueHoldsKey(file.Text) {
				t.Fatalf("the kept file %q holds a private key", file.Path)
			}
		}
		if Refuses(up) {
			t.Fatal("a description kept now is refused as a kept one")
		}
	})
}

// valueHoldsKey says whether a value or a key's name holds a private key
// as YAML reads it.
func valueHoldsKey(text string) bool {
	found := false
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		found = found || plainKey(n.Value)
		for _, c := range n.Content {
			walk(c)
		}
	}
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var doc yaml.Node
		if dec.Decode(&doc) != nil {
			return found
		}
		walk(&doc)
	}
}
