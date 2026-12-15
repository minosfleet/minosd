package intentview

import (
	"errors"
	"fmt"
	"math"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/textdiff"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// MaxPreviewDiff bounds a preview's diff, as the contract does.
const MaxPreviewDiff = 4 << 20

// Preview diffs a machine's read against the rendering of the layers
// that reach it, and judges what changes on the machine's Talos line.
func Preview(layers []wholeimport.Layer, read, line string) (server.ConfigImportPreview, error) {
	out := server.ConfigImportPreview{Warnings: []server.ApplyWarning{}, Paths: []server.ApplyWarningPath{}}
	want, err := wholeimport.Render(layers)
	if err != nil {
		return out, errors.New("a layer puts a value over one the machine keeps, or a part cannot be rendered")
	}
	have, err := wholeimport.Render([]wholeimport.Layer{{Text: read}})
	if err != nil {
		return out, errors.New("the machine's read cannot be written again")
	}
	diff, err := textdiff.Diff(have.Text, want.Text)
	if err != nil {
		return out, err
	}
	if len(diff) > MaxPreviewDiff {
		return out, errors.New("the diff is larger than a preview holds")
	}
	out.Diff = diff
	// The lines after textdiff's own header: a line of the configuration
	// may itself start with "---".
	body, _ := strings.CutPrefix(diff, "--- a\n+++ b\n")
	for _, l := range strings.Split(body, "\n") {
		switch {
		case strings.HasPrefix(l, "-"):
			out.Removed = min(out.Removed+1, math.MaxInt32)
		case strings.HasPrefix(l, "+"):
			out.Added = min(out.Added+1, math.MaxInt32)
		}
	}
	diffs, err := wholeimport.Compare(want, read)
	if err != nil {
		return out, errors.New("the machine's read cannot be compared")
	}
	var changing []core.Leaf
	for _, d := range diffs {
		l, ok := core.WholeLeaf(d.Path, d.State == wholeimport.Extra)
		if !ok {
			return out, fmt.Errorf("the path %q of %s cannot be judged", d.Path.Path, d.Path.Document)
		}
		changing = append(changing, l)
	}
	w := ApplyWarnings(changing, line)
	out.Warnings, out.Paths = w.Warnings, w.Paths
	if len(out.Paths) > MaxWarningPaths {
		out.Paths = out.Paths[:MaxWarningPaths]
	}
	return out, nil
}
