package apply

import (
	"bytes"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// ownLabel is a node label of the owner's on a machine of a line.
var ownLabel = map[string]string{
	"1.13": "machine:\n  nodeLabels:\n    minosd.io/own: x\n",
	"1.14": "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/own: x\n",
}

// imported is a machine's configuration as an import reads it.
func imported(t *testing.T, raw []byte) string {
	t.Helper()
	text, _, err := intent.ReadWhole(raw)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func rendered(t *testing.T, text string) wholeimport.Rendering {
	t.Helper()
	r, err := wholeimport.Render([]wholeimport.Layer{{Text: text}})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func replaceOnce(t *testing.T, s, old, new string) string {
	t.Helper()
	if n := strings.Count(s, old); n != 1 {
		t.Fatalf("%q is in the text %d times, want once", old, n)
	}
	return strings.Replace(s, old, new, 1)
}

// dropLine takes the one line that holds what out of a text.
func dropLine(t *testing.T, text, what string) string {
	t.Helper()
	lines := strings.SplitAfter(text, "\n")
	for i, l := range lines {
		if strings.Contains(l, what) {
			return strings.Join(append(lines[:i:i], lines[i+1:]...), "")
		}
	}
	t.Fatalf("%q is not in the text", what)
	return ""
}

// changedKeys are the flattened leaves two configurations differ in.
func changedKeys(t *testing.T, a, b []byte) []string {
	t.Helper()
	before, err := loadQuiet(a)
	if err != nil {
		t.Fatal(err)
	}
	after, err := loadQuiet(b)
	if err != nil {
		t.Fatal(err)
	}
	fb, _ := flatten(before)
	fa, _ := flatten(after)
	return changes(fb, fa)
}

// A machine's configuration as an import read it is what it runs: no
// change. A value changed in that text, or a line taken out, is the one
// change of the result: the machine's secrets, its identity and the images
// upgrades own stay as the machine has them, and the result built again
// is no change.
func TestBuildWholeAppliesTheTextAndKeepsWhatIsKept(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			raw := node(t, line, mt, ownLabel[line])
			text := imported(t, raw)
			if !strings.Contains(text, intent.KeptTag) {
				t.Fatalf("%s %s: the import keeps nothing", line, mt)
			}
			if _, why := BuildWhole(raw, tags[line], rendered(t, text), nil); why != ReasonNoChange {
				t.Fatalf("%s %s: the machine's own text gives %q, want %q", line, mt, why, ReasonNoChange)
			}
			for name, edit := range map[string]string{
				"changed": "minosd.io/own: \"y\"",
				"removed": "",
			} {
				edited := replaceOnce(t, text, "minosd.io/own: x", edit)
				if edit == "" {
					edited = dropLine(t, text, "minosd.io/own: x")
				}
				if i := strings.Index(edited, "\nlabels:\n"); i >= 0 && !strings.HasPrefix(edited[i+len("\nlabels:\n"):], "  ") {
					// The document's only label was taken out.
					edited = edited[:i] + "\nlabels: {}\n" + edited[i+len("\nlabels:\n"):]
				}
				if testing.Verbose() {
					t.Logf("%s %s %s:\n%s", line, mt, name, edited)
				}
				r := rendered(t, edited)
				out, why := BuildWhole(raw, tags[line], r, nil)
				if why != "" {
					t.Fatalf("%s %s %s: refused: %s", line, mt, name, why)
				}
				ch := changedKeys(t, raw, out)
				if len(ch) != 1 || !strings.Contains(ch[0], "minosd.io/own") {
					t.Errorf("%s %s %s: the result changes %q, want the one label", line, mt, name, ch)
				}
				if _, why := BuildWhole(out, tags[line], r, nil); why != ReasonNoChange {
					t.Errorf("%s %s %s: the result built again gives %q, want %q", line, mt, name, why, ReasonNoChange)
				}
			}
		}
	}
}

// A document the text no longer holds is not in the result: the machine
// stops running it, with its warnings acknowledged.
func TestBuildWholeRemovesADocumentTheTextDoesNotHold(t *testing.T) {
	doc := "apiVersion: v1alpha1\nkind: EtcFileConfig\nname: app.conf\ncontents: x\n"
	raw := node(t, "1.14", machine.TypeWorker, doc)
	text := imported(t, raw)
	var kept []string
	for _, d := range strings.Split(text, "---\n") {
		if !strings.Contains(d, "kind: EtcFileConfig") {
			kept = append(kept, d)
		}
	}
	r := rendered(t, strings.Join(kept, "---\n"))
	if _, why := BuildWhole(raw, tags["1.14"], r, nil); why != ReasonNotAcknowledged {
		t.Fatalf("without its warnings acknowledged: %q, want %q", why, ReasonNotAcknowledged)
	}
	// The removal is a word of its own: every other word acknowledged is
	// not enough.
	others := slices.DeleteFunc(slices.Clone(livelist.Words), func(w livelist.Word) bool { return w == livelist.RemovesDocument })
	if _, why := BuildWhole(raw, tags["1.14"], r, others); why != ReasonNotAcknowledged {
		t.Fatalf("without removesDocument acknowledged: %q, want %q", why, ReasonNotAcknowledged)
	}
	out, why := BuildWhole(raw, tags["1.14"], r, livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if bytes.Contains(out, []byte("EtcFileConfig")) {
		t.Error("the result still holds the document")
	}
	for _, k := range changedKeys(t, raw, out) {
		if !strings.HasPrefix(k, "EtcFileConfig") {
			t.Errorf("the result also changes %q", k)
		}
	}
}

// A `!kept` value the machine does not hold stays out: the result holds no
// key for it, and nothing is made up.
func TestBuildWholeLeavesAnAbsentKeptValueAbsent(t *testing.T) {
	raw := node(t, "1.13", machine.TypeWorker, ownLabel["1.13"])
	text := imported(t, raw)
	if strings.Contains(text, "r.example") {
		t.Fatal("the generated machine has the registry")
	}
	edited := replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\"")
	edited = replaceOnce(t, edited, "machine:\n", "machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n")
	out, why := BuildWhole(raw, tags["1.13"], rendered(t, edited), livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if bytes.Contains(out, []byte("password")) || bytes.Contains(out, []byte(intent.KeptTag)) {
		t.Errorf("the result holds the absent kept value:\n%s", out)
	}
}

// A `!kept` value in a list element is the machine's own element's: an
// element moved to another place in the text is refused, never given
// another element's secret.
func TestBuildWholeRefusesAKeptValueThatWouldMove(t *testing.T) {
	links := "machine:\n  network:\n    interfaces:\n" +
		"      - interface: wg0\n        mtu: 1420\n        wireguard:\n          privateKey: " + wgKey(1) + "\n          listenPort: 51820\n" +
		"      - interface: wg1\n        mtu: 1420\n        wireguard:\n          privateKey: " + wgKey(2) + "\n          listenPort: 51821\n"
	raw := node(t, "1.13", machine.TypeWorker, links)
	text := imported(t, raw)
	if strings.Count(text, "privateKey: "+intent.KeptTag) != 2 {
		t.Fatalf("the import does not keep both keys:\n%s", text)
	}
	swapped := replaceOnce(t, text, "interface: wg0", "interface: wgX")
	swapped = replaceOnce(t, swapped, "interface: wg1", "interface: wg0")
	swapped = replaceOnce(t, swapped, "interface: wgX", "interface: wg1")
	if _, why := BuildWhole(raw, tags["1.13"], rendered(t, swapped), livelist.Words); why != ReasonKeptMoved {
		t.Errorf("a list with its elements swapped gives %q, want %q", why, ReasonKeptMoved)
	}
	// The same element, another value beside its key: built, the key kept.
	mtu := replaceOnce(t, text, "listenPort: 51821", "listenPort: 51822")
	out, why := BuildWhole(raw, tags["1.13"], rendered(t, mtu), livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if !bytes.Contains(out, []byte(wgKey(2))) || !bytes.Contains(out, []byte(wgKey(1))) {
		t.Error("the result lost a key")
	}
}

// wgKey is a WireGuard key of one repeated byte, in its base64 form.
func wgKey(b byte) string {
	const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789+/"
	return strings.Repeat(string(alphabet[b]), 43) + "="
}

// The text of the whole form never holds a field upgrades own: one there
// is refused, and the machine's image is what the result runs.
func TestBuildWholeTakesTheImagesUpgradesOwnFromTheMachine(t *testing.T) {
	raw := node(t, "1.13", machine.TypeWorker, ownLabel["1.13"])
	text := imported(t, raw)
	if strings.Contains(text, "kubelet:\n    image:") {
		t.Fatal("the import holds the kubelet's image")
	}
	edited := replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\"")
	out, why := BuildWhole(raw, tags["1.13"], rendered(t, edited), nil)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	image := func(b []byte) string {
		docs, err := documentList(b)
		if err != nil || len(docs) == 0 {
			t.Fatal("unreadable")
		}
		for _, d := range docs {
			if d.kind == "" {
				if v := nodeAt(d.root, []string{"machine", "kubelet", "image"}); v != nil {
					return v.Value
				}
			}
		}
		return ""
	}
	if image(out) == "" || image(out) != image(raw) {
		t.Errorf("the kubelet's image is %q, the machine's %q", image(out), image(raw))
	}
	if _, why := fillWhole(replaceOnce(t, edited, "machine:\n", "machine:\n  kubelet:\n    image: ghcr.io/x/kubelet:v1\n"), raw); why != ReasonInvalid {
		t.Errorf("an upgrade-owned field in the text gives %q, want %q", why, ReasonInvalid)
	}
}

// A document the comparison cannot see (its fields empty, or images
// upgrades own) is neither removed nor added unseen: one that holds an
// image upgrades own on the machine is never removed, and one no path of
// the comparison names is refused, whatever else the text changes.
func TestBuildWholeChangesNoDocumentUnseen(t *testing.T) {
	raw := node(t, "1.14", machine.TypeControlPlane, ownLabel["1.14"])
	text := imported(t, raw)
	edited := replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\"")
	var docs []string
	for _, d := range strings.Split(edited, "---\n") {
		if !strings.Contains(d, "kind: KubeSchedulerConfig\n") {
			docs = append(docs, d)
		}
	}
	if len(docs) == len(strings.Split(edited, "---\n")) {
		t.Fatal("the control plane's import has no KubeSchedulerConfig")
	}
	if _, why := BuildWhole(raw, tags["1.14"], rendered(t, strings.Join(docs, "---\n")), livelist.Words); why != ReasonNotLive {
		t.Errorf("a document that holds the scheduler's image, removed: %q, want %q", why, ReasonNotLive)
	}
	// A document of its header alone, added: the comparison names it as a
	// document, and it is applied.
	added := edited + "---\napiVersion: v1alpha1\nkind: TimeSyncConfig\n"
	out, why := BuildWhole(raw, tags["1.14"], rendered(t, added), livelist.Words)
	if why != "" || !bytes.Contains(out, []byte("kind: TimeSyncConfig\n")) {
		t.Errorf("a document of its header alone, added: %q", why)
	}
}

// A result the comparison does not find equal to the rendering is not
// sent: a document written without a field Talos fills in.
func TestBuildWholeRefusesAResultThatDoesNotMatch(t *testing.T) {
	raw := node(t, "1.14", machine.TypeWorker, "")
	text := imported(t, raw) + "---\napiVersion: v1alpha1\nkind: EtcFileConfig\nname: app.conf\ncontents: x\n"
	if _, why := BuildWhole(raw, tags["1.14"], rendered(t, text), livelist.Words); why != ReasonNotMatched {
		t.Errorf("a document Talos fills in: %q, want %q", why, ReasonNotMatched)
	}
}

// A secret the machine holds is never taken away by a text that leaves
// out its `!kept` line.
func TestBuildWholeRemovesNoSecret(t *testing.T) {
	raw := node(t, "1.13", machine.TypeWorker, "machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: u\n          password: p\n")
	text := imported(t, raw)
	if !strings.Contains(text, "password: "+intent.KeptTag) {
		t.Fatalf("the import does not keep the password:\n%s", text)
	}
	if _, why := BuildWhole(raw, tags["1.13"], rendered(t, dropLine(t, text, "password: "+intent.KeptTag)), livelist.Words); why != ReasonSecret {
		t.Errorf("the password left out: %q, want %q", why, ReasonSecret)
	}
}

// proposed is the rendering for machine id of an import's proposal of
// the machines, each machine's text as ReadWhole gives it.
func proposed(t *testing.T, ms []wholeimport.Machine, id string, edit func(string) string) wholeimport.Rendering {
	t.Helper()
	p, err := wholeimport.Propose(ms, func(string, []string) bool { return false })
	if err != nil {
		t.Fatal(err)
	}
	var role wholeimport.Role
	for _, m := range ms {
		if m.ID == id {
			role = m.Role
		}
	}
	var layers []wholeimport.Layer
	for _, part := range p.Parts {
		tg := part.Target
		if tg.Kind == wholeimport.All || tg.Kind == wholeimport.OfRole && tg.Role == role || tg.Kind == wholeimport.OneMachine && tg.MachineID == id {
			layers = append(layers, wholeimport.Layer{Text: edit(part.Text)})
		}
	}
	r, err := wholeimport.Render(layers)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestBuildWholeAppliesAnImportedProposal(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		cp := node(t, line, machine.TypeControlPlane, ownLabel[line])
		w := node(t, line, machine.TypeWorker, ownLabel[line])
		ms := []wholeimport.Machine{
			{ID: "cp", Role: wholeimport.ControlPlane, Text: imported(t, cp)},
			{ID: "w", Role: wholeimport.Worker, Text: imported(t, w)},
		}
		for _, m := range []struct {
			id  string
			raw []byte
		}{{"cp", cp}, {"w", w}} {
			same := proposed(t, ms, m.id, func(s string) string { return s })
			if _, why := BuildWhole(m.raw, tags[line], same, livelist.Words); why != ReasonNoChange {
				t.Errorf("%s %s, the proposal as it is: %q, want %q", line, m.id, why, ReasonNoChange)
			}
			label := proposed(t, ms, m.id, func(s string) string {
				return strings.ReplaceAll(s, "minosd.io/own: x", "minosd.io/own: \"y\"")
			})
			out, why := BuildWhole(m.raw, tags[line], label, livelist.Words)
			if why != "" {
				t.Errorf("%s %s, a label changed in the proposal: %q", line, m.id, why)
				continue
			}
			if got := changedKeys(t, m.raw, out); len(got) != 1 {
				t.Errorf("%s %s: the apply changes %v, want the label alone", line, m.id, got)
			}
		}
	}
}

func TestBuildWholeRefusesADocumentRemovedUnseen(t *testing.T) {
	// A document of the machine with no field the comparison sees, and no
	// image upgrades own: only the guard of unseen documents stops its
	// removal.
	raw := append(node(t, "1.14", machine.TypeWorker, ownLabel["1.14"]), []byte("---\napiVersion: v1alpha1\nkind: TimeSyncConfig\n")...)
	text := imported(t, raw)
	var docs []string
	for _, d := range strings.Split(text, "---\n") {
		if !strings.Contains(d, "kind: TimeSyncConfig\n") {
			docs = append(docs, d)
		}
	}
	if len(docs) == len(strings.Split(text, "---\n")) {
		t.Fatalf("the import has no TimeSyncConfig:\n%s", text)
	}
	// Alone in the text's change: the comparison names the document as
	// extra, and it is removed.
	without := rendered(t, strings.Join(docs, "---\n"))
	out, why := BuildWhole(raw, tags["1.14"], without, livelist.Words)
	if why != "" || bytes.Contains(out, []byte("kind: TimeSyncConfig")) {
		t.Fatalf("a document of its header alone, removed: %q", why)
	}
	// The guard itself: a document that comes or goes with no difference
	// of the document named is refused, also when its fields are named.
	diffs, err := wholeDifferences(raw, without)
	if err != nil {
		t.Fatal(err)
	}
	var unnamed []wholeimport.Difference
	for _, d := range diffs {
		if d.Path.Path != "" {
			unnamed = append(unnamed, d)
		}
	}
	if why := documentsShown(raw, out, unnamed); why != ReasonDocumentNotShown {
		t.Errorf("a document removed with no difference of the document: %q, want %q", why, ReasonDocumentNotShown)
	}
	if why := documentsShown(out, raw, nil); why != ReasonDocumentNotShown {
		t.Errorf("a document added with no difference of the document: %q, want %q", why, ReasonDocumentNotShown)
	}
	if why := documentsShown(raw, out, diffs); why != "" {
		t.Errorf("a document removed with its difference: %q", why)
	}
}

func TestBuildWholeKeepsADocumentThatHoldsAnImage(t *testing.T) {
	// The scheduler's document holds a field the comparison names beside
	// the image upgrades own: its removal is seen, and only the image
	// stops it.
	raw := node(t, "1.14", machine.TypeControlPlane, ownLabel["1.14"])
	raw = []byte(replaceOnce(t, string(raw), "kind: KubeSchedulerConfig\n", "kind: KubeSchedulerConfig\nextraArgs:\n  v: \"2\"\n"))
	text := imported(t, raw)
	var docs []string
	for _, d := range strings.Split(text, "---\n") {
		if !strings.Contains(d, "kind: KubeSchedulerConfig\n") {
			docs = append(docs, d)
		} else if !strings.Contains(d, "extraArgs:") {
			t.Fatalf("the scheduler's document names no other field:\n%s", d)
		}
	}
	if _, why := BuildWhole(raw, tags["1.14"], rendered(t, strings.Join(docs, "---\n")), livelist.Words); why != ReasonNotLive {
		t.Errorf("a named document that holds the scheduler's image, removed: %q, want %q", why, ReasonNotLive)
	}
}

func TestBuildWholeIsBoundToWhatWasShown(t *testing.T) {
	raw := node(t, "1.14", machine.TypeWorker, ownLabel["1.14"])
	text := imported(t, raw)
	edited := rendered(t, replaceOnce(t, text, "minosd.io/own: x", "minosd.io/own: \"y\""))
	diffs, err := wholeDifferences(raw, edited)
	if err != nil {
		t.Fatal(err)
	}
	var named []intent.Shown
	for _, d := range diffs {
		named = append(named, intent.Shown{Document: d.Path.Document, Path: d.Path.Path, State: d.State, Layer: d.Layer})
	}
	right, wrong := intent.ShownDigest(named), intent.ShownDigest(nil)
	if _, why := buildWhole(raw, tags["1.14"], edited, livelist.Words, &right); why != "" {
		t.Errorf("bound to what it was judged on: %q", why)
	}
	if _, why := buildWhole(raw, tags["1.14"], edited, livelist.Words, &wrong); why != ReasonChangedCompared {
		t.Errorf("bound to other differences: %q, want %q", why, ReasonChangedCompared)
	}
	// A machine that already matches is no change, whatever the binding.
	if _, why := buildWhole(raw, tags["1.14"], rendered(t, text), livelist.Words, &right); why != ReasonNoChange {
		t.Errorf("a machine that matches: %q, want %q", why, ReasonNoChange)
	}
}

func TestBuildWholeNeedsTheDocumentNamedNotOnlyItsFields(t *testing.T) {
	raw := append(node(t, "1.14", machine.TypeWorker, ownLabel["1.14"]), []byte("---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n")...)
	text := imported(t, raw)
	var docs []string
	for _, d := range strings.Split(text, "---\n") {
		if !strings.Contains(d, "kind: TimeSyncConfig\n") {
			docs = append(docs, d)
		}
	}
	without := rendered(t, strings.Join(docs, "---\n"))
	out, why := BuildWhole(raw, tags["1.14"], without, livelist.Words)
	if why != "" {
		t.Fatalf("a document removed with its difference: %q", why)
	}
	diffs, err := wholeDifferences(raw, without)
	if err != nil {
		t.Fatal(err)
	}
	var fields []wholeimport.Difference
	for _, d := range diffs {
		if d.Path.Path != "" {
			fields = append(fields, d)
		}
	}
	if len(fields) == 0 {
		t.Fatal("the document's field is not named")
	}
	if why := documentsShown(raw, out, fields); why != ReasonDocumentNotShown {
		t.Errorf("a document removed with only its fields named: %q, want %q", why, ReasonDocumentNotShown)
	}
}

// keyOrder is a configuration's documents and, in each, the paths of its
// mapping keys, in the order they are written.
func keyOrder(t *testing.T, b []byte) []string {
	t.Helper()
	docs, err := documentList(b)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	var walk func(prefix string, n *yaml.Node)
	walk = func(prefix string, n *yaml.Node) {
		switch n.Kind {
		case yaml.MappingNode:
			for i := 0; i+1 < len(n.Content); i += 2 {
				p := prefix + "." + n.Content[i].Value
				out = append(out, p)
				walk(p, n.Content[i+1])
			}
		case yaml.SequenceNode:
			for i, c := range n.Content {
				walk(fmt.Sprintf("%s[%d]", prefix, i), c)
			}
		}
	}
	for _, d := range docs {
		out = append(out, "--- "+d.key)
		walk(d.key, d.root)
	}
	return out
}

// An import that put a document only control planes hold in their role
// layer renders it after the documents of the base, where the machine
// holds it between them: the configuration written keeps the machine's
// order of documents and keys, so that it changes only where a value does,
// as the preview shows it.
func TestBuildWholeWritesInTheMachinesOrder(t *testing.T) {
	const line = "1.14"
	roots := "apiVersion: v1alpha1\nkind: TrustedRootsConfig\nname: corp\ncertificates: |-\n  X\n"
	cp := node(t, line, machine.TypeControlPlane, ownLabel[line])
	docs := strings.Split(string(cp), "---\n")
	if len(docs) < 2 {
		t.Fatalf("the control plane has %d documents, want two at least", len(docs))
	}
	cp = []byte(strings.Join(append([]string{docs[0], roots}, docs[1:]...), "---\n"))
	w := node(t, line, machine.TypeWorker, ownLabel[line])
	ms := []wholeimport.Machine{
		{ID: "cp", Role: wholeimport.ControlPlane, Text: imported(t, cp)},
		{ID: "w", Role: wholeimport.Worker, Text: imported(t, w)},
	}
	label := proposed(t, ms, "cp", func(s string) string {
		return strings.ReplaceAll(s, "minosd.io/own: x", "minosd.io/own: \"y\"")
	})
	if r := keyOrder(t, []byte(label.Text)); slices.Index(r, "--- TrustedRootsConfig\x00corp") < slices.Index(r, "--- KubeNodeConfig\x00") {
		t.Fatalf("the rendering already holds the machine's order: the test shows nothing\n%s", label.Text)
	}
	out, why := BuildWhole(cp, tags[line], label, livelist.Words)
	if why != "" {
		t.Fatalf("refused: %s", why)
	}
	if got := changedKeys(t, cp, out); len(got) != 1 {
		t.Errorf("the apply changes %v, want the label alone", got)
	}
	if got, want := keyOrder(t, out), keyOrder(t, cp); !slices.Equal(got, want) {
		t.Errorf("the result is not in the machine's order:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// The built step names the field paths a change of the whole form touches,
// each with a path, as the link takes a step's paths: a document the
// rendering adds is named by its fields, not by its document alone (a path
// "" would make the hub refuse every report of the run).
func TestTheBuiltStepOfTheWholeFormNamesFields(t *testing.T) {
	raw := node(t, "1.14", machine.TypeWorker, ownLabel["1.14"])
	text := imported(t, raw) + "---\napiVersion: v1alpha1\nkind: StaticHostConfig\nname: 10.5.0.203\nhostnames:\n  - whole.example.invalid\n"
	r := rendered(t, text)
	w := want{whole: &r}
	got := w.touched(raw, tags["1.14"], true)
	field := false
	for _, p := range got {
		if p.Path == "" {
			t.Errorf("the built step names %q without a field path", p.Document)
		}
		if p.Document == "StaticHostConfig/10.5.0.203" && p.Path == "hostnames" {
			field = true
		}
	}
	if !field {
		t.Errorf("the added document's field is not named: %v", got)
	}
}

// The built step of the whole form never names a path only the machine
// holds, also where the agent names such paths for the settings form: of
// the whole form it is a name of the machine's own configuration.
func TestTheBuiltStepOfTheWholeFormNamesNoExtraPath(t *testing.T) {
	raw := node(t, "1.14", machine.TypeWorker, ownLabel["1.14"]+"  minosd.io/other: y\n")
	text := dropLine(t, imported(t, raw), "minosd.io/own")
	r := rendered(t, text)
	if d, err := wholeDifferences(raw, r); err != nil || !slices.ContainsFunc(d, func(d wholeimport.Difference) bool { return d.State == wholeimport.Extra }) {
		t.Fatalf("the machine holds no path the rendering lacks: %v %v", d, err)
	}
	w := want{whole: &r}
	for _, p := range w.touched(raw, tags["1.14"], true) {
		if strings.Contains(p.Document+" "+p.Path, "minosd.io/own") {
			t.Errorf("the whole form names the machine's own path %v", p)
		}
	}
}
