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

// ErrLineNotManaged is a preview for a machine on a Talos line the manage
// mode does not change: it would say nothing to acknowledge, and the agent
// refuses the machine whole.
var ErrLineNotManaged = errors.New("the machine runs a Talos line the manage mode does not change")

// Preview diffs a machine's read against the rendering of the layers
// that reach it, and judges what changes on the machine's Talos line.
// shown are the differences the comparison names, as a request is bound
// to them (core.ShownDigest): a caller holds them to the machine's
// current comparison before it gives the preview.
func Preview(layers []wholeimport.Layer, read, line string) (out server.ConfigImportPreview, shown []core.Shown, err error) {
	out = server.ConfigImportPreview{Warnings: []server.ApplyWarning{}, Paths: []server.ApplyWarningPath{}}
	want, err := wholeimport.Render(layers)
	if err != nil {
		return out, nil, errors.New("a layer puts a value over one the machine keeps, or a part cannot be rendered")
	}
	have, err := wholeimport.Render([]wholeimport.Layer{{Text: read}})
	if err != nil {
		return out, nil, errors.New("the machine's read cannot be written again")
	}
	diffs, err := wholeimport.Compare(want, read)
	if err != nil {
		return out, nil, errors.New("the machine's read cannot be compared")
	}
	if len(diffs) == 0 {
		// The machine matches: the agent passes it over and writes
		// nothing, whatever order its text is in.
		if !ApplyWarnings(nil, line).Managed {
			return out, nil, ErrLineNotManaged
		}
		return out, nil, nil
	}
	// The result in the order of the machine's read (Talos's own encoding
	// order; the agent orders by the machine's stored configuration, which
	// is the same unless it was applied in another order): a document or a
	// field a layer holds does not show as moved.
	wantText, err := wholeimport.OrderLike(want.Text, have.Text)
	if err != nil {
		return out, nil, errors.New("a part cannot be written in the order of the machine's read")
	}
	haveText, err := wholeimport.OrderLike(have.Text, have.Text)
	if err != nil {
		return out, nil, errors.New("the machine's read cannot be written again")
	}
	diff, err := textdiff.Diff(haveText, wantText)
	if err != nil {
		return out, nil, err
	}
	// textdiff gives a line of its own, with no error, past its bound.
	if len(diff) > MaxPreviewDiff || (diff != "" && !strings.HasPrefix(diff, "--- a\n+++ b\n")) {
		return out, nil, errors.New("the diff is larger than a preview holds")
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
	var changing []core.Leaf
	for _, d := range diffs {
		l, ok := core.WholeLeaf(d.Path, d.State == wholeimport.Extra)
		if !ok {
			return out, nil, fmt.Errorf("the path %q of %s cannot be judged", d.Path.Path, d.Path.Document)
		}
		changing = append(changing, l)
		shown = append(shown, core.Shown{Document: d.Path.Document, Path: d.Path.Path, State: d.State, Layer: d.Layer})
	}
	w := ApplyWarnings(changing, line)
	if !w.Managed {
		return out, nil, ErrLineNotManaged
	}
	out.Warnings, out.Paths = w.Warnings, w.Paths
	if len(out.Paths) > MaxWarningPaths {
		out.Paths = out.Paths[:MaxWarningPaths]
	}
	return out, shown, nil
}
