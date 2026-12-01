package intent

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/types/v1alpha1"
)

// laterRedaction is what a later Talos machinery might redact: everything
// the pinned one does, and the machine's hostname, which it does not.
func laterRedaction(cfg config.Provider, replacement string) config.Provider {
	red := TalosRedaction(cfg, replacement)
	// A patch without "version" is a document of the container, not its
	// machine configuration; the redacted copy is the test's own.
	for _, doc := range red.Documents() {
		if c, ok := doc.(*v1alpha1.Config); ok && c.MachineConfig != nil && c.MachineConfig.MachineNetwork != nil &&
			c.MachineConfig.MachineNetwork.NetworkHostname != "" {
			c.MachineConfig.MachineNetwork.NetworkHostname = replacement
		}
	}
	return red
}

// laterText names the hostname, which the pinned machinery does not redact.
const laterText = "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n  network:\n    hostname: node-hidden-7\n"

// TestALaterMachineryRefusesWhatAnEarlierKept: a text the pinned machinery
// keeps is refused, at the path the later one redacts and with nothing of
// its value, by a check given the later machinery's redaction; the agent's
// reading of it (Leaves) gives nothing either.
func TestALaterMachineryRefusesWhatAnEarlierKept(t *testing.T) {
	paths, refused := CheckDetailed(laterText)
	if refused != nil || !slices.Contains(paths, Path{Document: "v1alpha1", Path: "machine.network.hostname"}) {
		t.Fatalf("the pinned machinery: %v, %+v", paths, refused)
	}
	paths, refused = CheckDetailedWith(laterText, laterRedaction)
	if paths != nil {
		t.Errorf("a later machinery gave paths: %v", paths)
	}
	got := []string{}
	for _, r := range refused {
		got = append(got, r.Document+" "+parts([]Part{r.Part})[0])
	}
	if want := []string{"v1alpha1 5 machine.network.hostname redactedPath"}; !slices.Equal(got, want) {
		t.Errorf("refused %q, want %q", got, want)
	}
	if s := fmt.Sprintf("%+v %v", refused, got); strings.Contains(s, "node-hidden") {
		t.Errorf("a refusal carries the value: %s", s)
	}
	// Empty there, the later machinery refuses it too.
	_, refused = CheckDetailedWith("machine:\n  network:\n    hostname: \"\"\n", laterRedaction)
	if got := parts(partsOf(refused)); !slices.Equal(got, []string{"3 machine.network.hostname redactedPath"}) {
		t.Errorf("an empty value at the later path: %q", got)
	}
}

func partsOf(rs []Refusal) []Part {
	out := make([]Part, len(rs))
	for i, r := range rs {
		out[i] = r.Part
	}
	return out
}

// TestAnEmptyValueAtARedactedPathIsRefused: Talos redacts only what is not
// empty, and its merge skips an empty value; an empty value at a place it
// redacts is refused as that place, of every empty form and type of field,
// in a list too, while an empty value elsewhere is a path as before.
func TestAnEmptyValueAtARedactedPathIsRefused(t *testing.T) {
	cases := []struct {
		name, text string
		want       []string
	}{
		{"an empty text", "cluster:\n  secret: \"\"\n", []string{"2 cluster.secret redactedPath"}},
		{"a null", "machine:\n  token: ~\n", []string{"2 machine.token redactedPath"}},
		{"no value", "machine:\n  token:\n", []string{"2 machine.token redactedPath"}},
		{"bytes", "machine:\n  ca:\n    key: \"\"\n", []string{"3 machine.ca.key redactedPath"}},
		{"in a list", "machine:\n  network:\n    interfaces:\n      - interface: eth0\n        wireguard:\n          privateKey: \"\"\n",
			[]string{"6 machine.network.interfaces[0].wireguard.privateKey redactedPath"}},
		{"a document", "apiVersion: v1alpha1\nkind: WireguardConfig\nname: wg0\nprivateKey: ''\n", []string{"4 privateKey redactedPath"}},
		{"beside empties of other types", "machine:\n  install:\n    wipe: null\n    diskSelector:\n      size: ~\n  network:\n    interfaces:\n      - interface: eth0\n        mtu: ~\n  token: \"\"\n",
			[]string{"10 machine.token redactedPath"}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, refused := Check(c.text)
			if got := parts(refused); !slices.Equal(got, c.want) {
				t.Errorf("refused %q, want %q", got, c.want)
			}
		})
	}
	// Empty values elsewhere are paths, and the text is as written after.
	text := "machine:\n  kubelet:\n    image: \"\"\n  install:\n    wipe: null\n  sysctls:\n    vm.x: \"1\"\n"
	paths, refused := CheckDetailed(text)
	if refused != nil || len(paths) != 3 {
		t.Errorf("empty values at places Talos does not redact: %v, %+v", paths, refused)
	}
	leaves, err := Leaves(text)
	if err != nil || len(leaves) != 3 || leaves[0].Value != "" || leaves[1].Value != nil {
		t.Errorf("leaves after the probe: %+v, %v", leaves, err)
	}
}

// TestManyEmptyValuesOfOtherTypesAreALimit: a document whose empty values
// cannot be told apart from what Talos redacts within the bound of loads is
// refused as a limit, not taken.
func TestManyEmptyValuesOfOtherTypesAreALimit(t *testing.T) {
	var b strings.Builder
	b.WriteString("machine:\n  network:\n    interfaces:\n")
	for i := range 40 {
		fmt.Fprintf(&b, "      - interface: eth%d\n        mtu: ~\n", i)
	}
	_, refused := Check(b.String())
	if got := parts(refused); !slices.Equal(got, []string{"1  limit"}) {
		t.Errorf("refused %q", got)
	}
	// Under the bound, the same form is taken.
	_, refused = Check("machine:\n  network:\n    interfaces:\n      - interface: eth0\n        mtu: ~\n      - interface: eth1\n        mtu: ~\n")
	if refused != nil {
		t.Errorf("two empty numbers: %q", parts(refused))
	}
}

// TestTheProbeBudgetIsTheTexts: the loads that tell empty values apart are
// counted for the whole text, not per document, and the reading stops at
// the first limit.
func TestTheProbeBudgetIsTheTexts(t *testing.T) {
	doc := func(i int) string {
		return fmt.Sprintf("apiVersion: v1alpha1\nkind: LinkConfig\nname: eth%d\nmtu: ~\n", i)
	}
	var docs []string
	for i := range maxProbes + 6 {
		docs = append(docs, doc(i))
	}
	_, refused := Check(strings.Join(docs, "---\n"))
	if len(refused) != 1 || refused[0].Reason != ReasonLimit {
		t.Errorf("refused %q, want one limit", parts(refused))
	}
	// Under the bound the same documents are taken.
	if paths, refused := Check(strings.Join(docs[:maxProbes], "---\n")); refused != nil || len(paths) != maxProbes {
		t.Errorf("%d documents: %d paths, refused %q", maxProbes, len(paths), parts(refused))
	}
}

// TestATagOfItsOwnIsRefused: a scalar, a map, a list or a key with a tag
// other than YAML's standard ones is refused as not YAML, also on an empty
// value at a place Talos redacts; the standard tags written out pass.
func TestATagOfItsOwnIsRefused(t *testing.T) {
	cases := []struct{ text, want string }{
		{"machine:\n  token: !foo \"\"\n", "2 machine.token notYaml"},
		{"machine:\n  token: !foo\n", "2 machine.token notYaml"},
		{"machine:\n  kubelet:\n    image: !<tag:example.com,2026:x> a\n", "3 machine.kubelet.image notYaml"},
		{"machine:\n  sysctls: !foo {a: \"1\"}\n", "2 machine.sysctls notYaml"},
		{"machine:\n  certSANs: !foo [a.example]\n", "2 machine.certSANs notYaml"},
		{"machine:\n  sysctls:\n    !foo a: \"1\"\n", "3 machine.sysctls notYaml"},
		{"machine:\n  token: !!str \"\"\n", "2 machine.token redactedPath"},
	}
	for _, c := range cases {
		_, refused := Check(c.text)
		if got := parts(refused); len(got) != 1 || got[0] != c.want {
			t.Errorf("%q: refused %q, want %q", c.text, got, c.want)
		}
	}
	if _, refused := Check("machine:\n  sysctls:\n    vm.x: !!str \"1\"\n  install:\n    wipe: !!bool false\n"); refused != nil {
		t.Errorf("standard tags: %q", parts(refused))
	}
}
