package describe

import (
	"slices"
	"strings"
	"testing"
)

// changed is sameRef with other layers, each a file and its text to all.
func changed(files ...string) *Description {
	d := sameRef()
	d.Layers = nil
	for i := 0; i+2 < len(files); i += 3 {
		to := Target{All: true}
		if files[i] != "all" {
			to = Target{Role: files[i]}
		}
		d.Layers = append(d.Layers, Layer{To: to, File: files[i+1], Text: files[i+2]})
	}
	return d
}

func lines(out []FieldChange) (ls []string) {
	for _, c := range out {
		ls = append(ls, strings.Join([]string{c.File, c.Document, c.Path, c.Was, c.Is, strings.Join(c.Machines, ",")}, "|"))
	}
	return ls
}

// Changes names a field by its layer file, once for every machine it changes
// alike on, and what a layer takes back; a comment and a layer moved to
// another file change no field.
func TestChangesAreByFieldAndMachine(t *testing.T) {
	ref := changed(
		"all", "all.yaml", "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n    net.a: \"1\"\n",
		"worker", "w.yaml", "machine:\n  sysctls:\n    net.b: \"1\"\n")
	got := changed(
		"all", "all.yaml", "machine:\n  sysctls: # tuned\n    vm.max_map_count: \"524288\"\n    net.a: '1'\n",
		"worker", "w.yaml", "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: backend\n")
	out, on, gone := Changes(ref, got)
	want := []string{
		"all.yaml|v1alpha1|machine.sysctls{=vm.max_map_count}|262144|524288|cp-1,w-1",
		"w.yaml|KubeNodeConfig|labels{=tier}||backend|w-1",
		"w.yaml|v1alpha1|machine.sysctls{=net.b}|1||w-1",
	}
	have := lines(out)
	for i := range have { // the way a path is written is not this test's
		have[i] = strings.NewReplacer(`machine.sysctls."vm.max_map_count"`, "machine.sysctls{=vm.max_map_count}", `machine.sysctls."net.b"`, "machine.sysctls{=net.b}", "labels.tier", "labels{=tier}").Replace(have[i])
	}
	if !slices.Equal(have, want) || !slices.Equal(on, []string{"cp-1", "w-1"}) || gone != nil {
		t.Errorf("on %v, gone %v\n%s", on, gone, strings.Join(have, "\n"))
	}

	moved := changed("all", "other.yaml", ref.Layers[0].Text, "worker", "w.yaml", ref.Layers[1].Text)
	if out, on, _ := Changes(ref, moved); len(out) != 0 || len(on) != 0 {
		t.Errorf("a layer in another file: %v on %v", lines(out), on)
	}
	fewer := changed("all", "all.yaml", ref.Layers[0].Text, "worker", "w.yaml", ref.Layers[1].Text)
	fewer.Machines = append(slices.Clone(fewer.Machines[:1]), Machine{Name: "w-2", Role: RoleWorker})
	out, on, gone = Changes(ref, fewer)
	if len(out) != 3 || !slices.Equal(on, []string{"w-2"}) || !slices.Equal(gone, []string{"w-1"}) {
		t.Errorf("a machine for another: %v on %v, gone %v", lines(out), on, gone)
	}
}

// A job's log is read by more people than the files: only a value that is a
// number, a yes or no, a node's label, or one the reviewed list lets stand
// in clear is shown; that a value changed is always said.
func TestChangesShowNoTextOfTheOwners(t *testing.T) {
	const marker = "s3cr3t-w0rd"
	for name, c := range map[string]struct {
		text  string
		shown string // "" for none
	}{
		"a file's content":                       {"machine:\n  files:\n    - path: /var/etc/x\n      content: " + marker + "\n", NotShown},
		"an environment":                         {"machine:\n  env:\n    http_proxy: http://user:" + marker + "@proxy:3128\n", NotShown},
		"a sysctl of text":                       {"machine:\n  sysctls:\n    kernel.x: " + marker + "\n", NotShown},
		"a label with a key":                     {"apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  x: a b " + marker + "\n", NotShown},
		"a number in a field named for a secret": {"machine:\n  env:\n    DB_PASSWORD: \"482910\"\n", NotShown},
		"a map in a field named for a secret":    {"machine:\n  kubelet:\n    extraConfig:\n      pinToken:\n        first: \"482910\"\n", NotShown},
		"a list in a field named for a secret":   {"machine:\n  kubelet:\n    extraConfig:\n      pinToken: [\"482910\"]\n", NotShown},
		"a number":                               {"machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n", "4096"},
		"a yes or no":                            {"machine:\n  features:\n    rbac: true\n", "true"},
		"a label":                                {"apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: gold\n", "gold"},
		"a removal":                              {"machine:\n  sysctls:\n    kernel.x: !remove\n", "removed"},
	} {
		out, _, _ := Changes(changed(), changed("all", "all.yaml", c.text))
		if len(out) != 1 {
			t.Errorf("%s: %v", name, lines(out))
			continue
		}
		if out[0].Is != c.shown || strings.Contains(strings.Join(lines(out), "\n"), marker) {
			t.Errorf("%s: %v, want %s", name, lines(out), c.shown)
		}
	}
	// Two values that are not shown and differ are still a change.
	text := func(v string) *Description {
		return changed("all", "all.yaml", "machine:\n  sysctls:\n    kernel.x: "+v+"\n")
	}
	if out, _, _ := Changes(text("one two"), text("one three")); len(out) != 1 || out[0].Was != NotShown || out[0].Is != NotShown {
		t.Errorf("a hidden change: %v", lines(out))
	}
}
