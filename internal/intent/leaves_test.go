package intent

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
)

// The table of kinds speaks for every kind the pinned machinery registers:
// a kind a later machinery adds fails here until its first line is
// written down. Every kind of the table is registered, too.
func TestTheTableOfKindsCoversTheMachinery(t *testing.T) {
	kinds := registeredKinds(t)
	for _, k := range kinds {
		if _, ok := kindsSince[k]; !ok {
			t.Errorf("the machinery registers %s and the table of kinds does not say from which Talos line", k)
		}
	}
	for k := range kindsSince {
		if !slices.Contains(kinds, k) {
			t.Errorf("the table of kinds names %s, which the machinery does not register", k)
		}
	}
}

func TestKnownTo(t *testing.T) {
	for _, c := range []struct {
		kind, tag      string
		known, decided bool
	}{
		{"", "v1.13.12", true, true},
		{"v1alpha1", "v1.14.5", true, true},
		{"HostnameConfig", "v1.13.0", true, true},
		{"SysctlConfig", "v1.13.12", false, true},
		{"SysctlConfig", "v1.14.5", true, true},
		{"SysctlConfig", "v1.15.0", false, false},
		{"", "v2.0.0", false, false},
		{"", "v1.0014.0", false, false},
		{"", "v1.14.5-alpha.1", true, true},
		{"SysctlConfig", "v1.12.9", false, false},
		{"NoSuchConfig", "v1.14.5", false, false},
		{"SysctlConfig", "1.14.5", false, false},
		{"SysctlConfig", "v1.14", false, false},
		{"SysctlConfig", "", false, false},
	} {
		known, decided := KnownTo(c.kind, c.tag)
		if known != c.known || decided != c.decided {
			t.Errorf("KnownTo(%q, %q) = %v, %v; want %v, %v", c.kind, c.tag, known, decided, c.known, c.decided)
		}
	}
}

// The agent names the paths as the hub does: Leaves gives Check's paths,
// in its order, with the names and the values of the text.
func TestLeavesAreNamedAsCheckNamesThem(t *testing.T) {
	text := "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n  certSANs: [a, b]\n  install:\n    disk: /dev/sda\n" +
		"---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/x: \"y\"\n"
	paths, refused := Check(text)
	if refused != nil {
		t.Fatalf("refused: %v", refused)
	}
	leaves, err := Leaves(text)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaves) != len(paths) {
		t.Fatalf("%d leaves, %d paths", len(leaves), len(paths))
	}
	for i, l := range leaves {
		if l.Path != paths[i] {
			t.Errorf("leaf %d is %v, path %v", i, l.Path, paths[i])
		}
		if RenderNames(l.Names) != l.Path.Path {
			t.Errorf("leaf %d: names %v render as %q, not %q", i, l.Names, RenderNames(l.Names), l.Path.Path)
		}
	}
	if v, ok := leaves[1].Value.([]any); !ok || len(v) != 2 {
		t.Errorf("the list's value: %#v", leaves[1].Value)
	}
	if leaves[3].Kind != "KubeNodeConfig" || leaves[3].Identity["kind"] != "KubeNodeConfig" || leaves[3].Identity["apiVersion"] != "v1alpha1" {
		t.Errorf("the document of a leaf: %+v", leaves[3])
	}
	if _, err := Leaves("machine:\n  token: abc\n"); !errors.Is(err, ErrRefused) {
		t.Errorf("a refused text gave leaves: %v", err)
	}
}

// A message is one of the fixed forms, for its own document and path.
func TestValidMessage(t *testing.T) {
	for _, c := range []struct {
		msg, doc, path string
		ok             bool
	}{
		{MsgInvalid, "v1alpha1", "machine.x", true},
		{MsgNotApplied, "v1alpha1", "machine.x", true},
		{MsgWholeIntent, "v1alpha1", "machine.x", true},
		{MsgInvalidAt("machine.nodeLabels"), "v1alpha1", `machine.nodeLabels."a/b"`, true},
		{MsgInvalidAt("machine.nodeLabels"), "v1alpha1", "machine.nodeLabels", true},
		{MsgInvalidAt("machine.node"), "v1alpha1", "machine.nodeLabels", false},
		{MsgInvalidAt("4096"), "v1alpha1", "machine.x", false},
		{MsgInvalidAt(""), "v1alpha1", "machine.x", false},
		{MsgUnknownKind("1.13", "SysctlConfig"), "SysctlConfig", "params.x", true},
		{MsgUnknownKind("1.13", "SysctlConfig"), "KubeletConfig", "image", false},
		{MsgUnknownKind("1.13", "Named"), "Named/n1", "x", true},
		{MsgUnknownKind("one", "SysctlConfig"), "SysctlConfig", "x", false},
		{MsgUnknownKind("1.14", "SysctlConfig"), "SysctlConfig", "x", false},
		{MsgUnknownKind("1.13.12", "SysctlConfig"), "SysctlConfig", "x", false},
		{"the value is hunter2", "v1alpha1", "machine.x", false},
		{MsgInvalid + " ", "v1alpha1", "machine.x", false},
	} {
		if got := ValidMessage(c.msg, c.doc, c.path, "v1.13.12"); got != c.ok {
			t.Errorf("ValidMessage(%q, %q, %q) = %v, want %v", c.msg, c.doc, c.path, got, c.ok)
		}
	}
}

// A leaf's value as JSON is the text's own spelling wherever JSON would
// give another one, so that two texts Talos reads apart are told apart, and
// is the plain value everywhere else, quoted or not.
func TestALeafsValueIsSpelledAsTheTextSpellsIt(t *testing.T) {
	for written, want := range map[string]string{
		"1.10": `"1.10"`, `"1.10"`: `"1.10"`, "1.1": "1.1", "010": `"010"`, "0x10": `"0x10"`, "1e3": `"1e3"`, "1.0": `"1.0"`,
		"True": `"True"`, "true": "true", "2024-01-01": `"2024-01-01"`, "5": "5", "x": `"x"`, "null": "null", "~": "null",
		"12345678901234567890123": `"12345678901234567890123"`, "[{destination: 1.10, options: [a, 1.0]}]": `[{"destination":"1.10","options":["a","1.0"]}]`,
	} {
		ls, err := Leaves("machine:\n  sysctls:\n    a: " + written + "\n")
		if strings.HasPrefix(written, "[") {
			ls, err = Leaves("machine:\n  kubelet:\n    extraMounts: " + written + "\n")
		}
		if err != nil || len(ls) != 1 {
			t.Errorf("%s: %d leaves, %v", written, len(ls), err)
			continue
		}
		if got, err := ls[0].ValueJSON(); err != nil || string(got) != want {
			t.Errorf("%s is given as %s (%v), want %s", written, got, err, want)
		}
	}
	marker, err := json.Marshal(DeleteMarker())
	if err != nil {
		t.Fatal(err)
	}
	l, err := RemovalLeaf(Removal{Names: []string{"machine", "sysctls", "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := l.ValueJSON(); err != nil || string(got) != string(marker) {
		t.Errorf("a removal's value: %s (%v)", got, err)
	}
}

// Two values are one only where every field of Talos reads them alike: a
// number and the same characters in quotes are two (a field without a type
// keeps which it was), and so are two spellings of a number (a field of text
// keeps each). Quotes that change nothing and the order of a map's keys are
// no difference.
func TestSameValueTellsWhatTalosReadsApart(t *testing.T) {
	leaf := func(written string) Leaf {
		ls, err := Leaves("machine:\n  kubelet:\n    extraConfig:\n      a: " + written + "\n")
		if err != nil || len(ls) != 1 {
			t.Fatalf("%s: %d leaves, %v", written, len(ls), err)
		}
		return ls[0]
	}
	for _, c := range []struct {
		a, b string
		same bool
	}{
		{"1.10", `"1.10"`, false},
		{"True", `"True"`, false},
		{"010", `"010"`, false},
		{"5", `"5"`, false},
		{"~", `"~"`, false},
		{"~", `""`, false},
		{"1.1", "1.10", false},
		{"true", "True", false},
		{"[1.10]", `["1.10"]`, false},
		{"[{x: 1.10}]", `[{x: "1.10"}]`, false},
		{"[a, b]", "[b, a]", false},
		{`["a,b"]`, "[a, b]", false},
		{"[[a], b]", "[[a, b]]", false},
		{"1.10", "1.10", true},
		{"x", `"x"`, true},
		{"'x y'", `"x y"`, true},
		{"null", "~", true},
		{"[{x: 1, y: z}]", "[{y: 'z', x: 1}]", true},
	} {
		if got := leaf(c.a).SameValue(leaf(c.b)); got != c.same {
			t.Errorf("%s and %s: the same %v, want %v", c.a, c.b, got, c.same)
		}
	}
	removal, err := RemovalLeaf(Removal{Names: []string{"machine", "kubelet", "extraConfig", "a"}})
	if err != nil {
		t.Fatal(err)
	}
	if !removal.SameValue(removal) || removal.SameValue(leaf("x")) || leaf("delete").SameValue(removal) {
		t.Error("a removal is the same as a value, or not as itself")
	}
}
