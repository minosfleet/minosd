package intentview

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// previewRead is a generated worker with a TimeSyncConfig, as the agent
// reads it for an import.
func previewRead(t *testing.T) string {
	t.Helper()
	in, err := generate.NewInput("minosd-preview", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion)
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(machine.TypeWorker)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	raw = append(raw, []byte("---\napiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n")...)
	text, _, err := intent.ReadWhole(raw)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

// A text that removes a document and adds a field: the diff shows both,
// counts the lines of the document removed (its "---" line included), and
// the paths that change carry their warnings. The same text again is no
// diff and no path.
func TestAPreviewDiffsTheReadAgainstTheText(t *testing.T) {
	read := previewRead(t)
	var docs []string
	for _, d := range strings.Split(read, "---\n") {
		if !strings.Contains(d, "kind: TimeSyncConfig\n") {
			docs = append(docs, d)
		}
	}
	edited := strings.Replace(strings.Join(docs, "---\n"), "machine:\n", "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n", 1)
	if edited == read {
		t.Fatal("the text was not edited")
	}
	out, _, err := Preview([]wholeimport.Layer{{Text: edited}}, read, "1.14")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"-kind: TimeSyncConfig", "+    net.core.somaxconn: \"1024\""} {
		if !strings.Contains(out.Diff, want) {
			t.Errorf("the diff does not show %q:\n%s", want, out.Diff)
		}
	}
	if out.Removed != 4 {
		t.Errorf("lines removed: %d, want 4 (the document's three and its separator)\n%s", out.Removed, out.Diff)
	}
	if out.Added < 1 {
		t.Errorf("lines added: %d\n%s", out.Added, out.Diff)
	}
	// The paths listed are those with a warning: the document removed,
	// whose kind minosd has no class for; a sysctl carries none.
	var doc bool
	for _, p := range out.Paths {
		if p.Document == "TimeSyncConfig" && p.Path == nil {
			doc = true
		}
	}
	if !doc || !slices.Contains(out.Warnings, server.ApplyWarningNotTriedByMinosd) {
		t.Errorf("the document removed is not warned of: %+v, %v", out.Paths, out.Warnings)
	}
	same, _, err := Preview([]wholeimport.Layer{{Text: read}}, read, "1.14")
	if err != nil {
		t.Fatal(err)
	}
	if same.Diff != "" || same.Removed != 0 || same.Added != 0 || len(same.Paths) != 0 || len(same.Warnings) != 0 {
		t.Errorf("the same text previews a change: %+v", same)
	}
}

// Past textdiff's bound the diff is a line of its own, with no error: the
// preview refuses it rather than show no line changed.
func TestAPreviewPastTheDiffBoundIsRefused(t *testing.T) {
	var read, text strings.Builder
	read.WriteString("version: v1alpha1\nmachine:\n  type: !kept\n  sysctls:\n")
	text.WriteString("version: v1alpha1\nmachine:\n  type: !kept\n  sysctls:\n")
	for i := range 40_000 {
		fmt.Fprintf(&read, "    k%05d: \"1\"\n", i)
		fmt.Fprintf(&text, "    k%05d: \"2\"\n", i)
	}
	_, _, err := Preview([]wholeimport.Layer{{Text: text.String()}}, read.String(), "1.14")
	if err == nil || !strings.Contains(err.Error(), "larger than a preview holds") {
		t.Errorf("a diff past textdiff's bound: %v", err)
	}
}

// An import that put a document in a role layer renders it after the
// base's documents, where the machine holds it between them: a machine that
// matches previews no change (the agent passes it over), and one value
// changed previews that line alone, not the document moved.
func TestAPreviewShowsNoMoveOfADocumentALayerHolds(t *testing.T) {
	read := previewRead(t)
	if !strings.Contains(read, "kind: HostnameConfig\n") {
		read += "---\napiVersion: v1alpha1\nkind: HostnameConfig\nauto: stable\n"
	}
	docs := strings.Split(read, "---\n")
	var time string
	var rest []string
	for _, d := range docs {
		if strings.Contains(d, "kind: TimeSyncConfig\n") {
			time = d
		} else {
			rest = append(rest, d)
		}
	}
	if time == "" || len(rest) < 2 {
		t.Fatalf("the read is not the one this test needs:\n%s", read)
	}
	// The machine holds the TimeSyncConfig second; the layer gives it last.
	read = strings.Join(append([]string{rest[0], time}, rest[1:]...), "---\n")
	base := strings.Join(rest, "---\n")
	same, shown, err := Preview([]wholeimport.Layer{{Text: base}, {Name: "worker", Text: time}}, read, "1.14")
	if err != nil {
		t.Fatal(err)
	}
	if same.Diff != "" || same.Added != 0 || same.Removed != 0 || len(shown) != 0 {
		t.Errorf("a machine that matches previews a change: +%d -%d %v\n%s", same.Added, same.Removed, shown, same.Diff)
	}
	// A matching machine on a line the manage mode does not change is still refused.
	if _, _, err := Preview([]wholeimport.Layer{{Text: base}, {Name: "worker", Text: time}}, read, "1.99"); !errors.Is(err, ErrLineNotManaged) {
		t.Errorf("a matching machine on line 1.99: %v", err)
	}
	changed := strings.Replace(time, "enabled: false", "enabled: true", 1)
	one, shown, err := Preview([]wholeimport.Layer{{Text: base}, {Name: "worker", Text: changed}}, read, "1.14")
	if err != nil {
		t.Fatal(err)
	}
	if one.Added != 1 || one.Removed != 1 || len(shown) != 1 || !strings.Contains(one.Diff, "-enabled: false\n+enabled: true\n") {
		t.Errorf("one value changed: +%d -%d %v\n%s", one.Added, one.Removed, shown, one.Diff)
	}
}
