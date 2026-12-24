package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The three former names of minosctl config's commands do what the new ones
// do, to the letter: people's CI calls them.
func TestFormerNamesOfConfigCommandsStillWork(t *testing.T) {
	file := filepath.Join(t.TempDir(), "cluster.yaml")
	if err := os.WriteFile(file, []byte("apiVersion: minosd.io/v1alpha1\nkind: Cluster\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	old := map[string][]string{}
	for _, v := range fileVerbs {
		old["describe "+v] = []string{"config", v}
	}
	for _, v := range []string{"show", "external", "take", "hub"} {
		old["lead "+v] = []string{"config", "source", v}
	}
	old["intent format"], old["intent rewrite"] = []string{"config", "format"}, []string{"config", "migrate"}
	for was, now := range old {
		// The help, a refused use, and a run on a file: the last needs a hub
		// for most, and says so the same way under both names.
		for _, flags := range [][]string{{"-h"}, {"--no-such-flag"}, {}, {"-f", file}, {"-f", file, "--cluster-id", "cl-1", "--hub-url", "https://127.0.0.1:1"}} {
			c1, out1, err1 := minosctl(append(strings.Fields(was), flags...)...)
			c2, out2, err2 := minosctl(append(append([]string{}, now...), flags...)...)
			if c1 != c2 || out1 != out2 || err1 != err2 {
				t.Errorf("minosctl %s %v: %d %q %q\nminosctl %v: %d %q %q", was, flags, c1, out1, err1, now, c2, out2, err2)
			}
			if strings.Contains(err1, "unknown command") {
				t.Errorf("minosctl %s is not known: %s", was, err1)
			}
		}
	}
	if code, _, errOut := minosctl("describe", "validate", "-f", file); code != 1 || !strings.Contains(errOut, "minosctl config: ") {
		t.Errorf("describe validate of a file that is no description: %d %s", code, errOut)
	}
}

// minosctl config explains every command it has, and refuses the others.
func TestConfigHelpNamesEveryCommand(t *testing.T) {
	code, help, _ := minosctl("config", "--help")
	if code != 0 {
		t.Fatalf("exit %d", code)
	}
	for _, v := range append(append([]string{"source"}, fileVerbs...), textVerbs...) {
		if !strings.Contains(help, "  minosctl config "+v+" ") {
			t.Errorf("the help does not name config %s", v)
		}
		if c, _, errOut := minosctl("config", v, "-h"); c != 0 {
			t.Errorf("config %s -h: exit %d: %s", v, c, errOut)
		}
	}
	for _, args := range [][]string{{"config"}, {"config", "rewrite"}, {"config", "show"}, {"intent", "tidy"}, {"describe", "tidy"}, {"lead", "tidy"}} {
		if c, _, errOut := minosctl(args...); c != 2 || errOut == "" {
			t.Errorf("%v: exit %d, %q", args, c, errOut)
		}
	}
}
