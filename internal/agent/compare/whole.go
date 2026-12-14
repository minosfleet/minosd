package compare

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// An intent of the whole form is compared as a config import reads: each
// machine's configuration is rendered from the parts that reach it
// (wholeimport.Render), the machine is read in the same form
// (intent.ReadWhole: Talos's own redaction first), and the two are compared
// leaf by leaf (wholeimport.Compare). Only what does not match is reported,
// by path and state; a path only the machine holds is named only where the
// owner allows config imports (Pass.NamesExtra), since it is a name of the
// machine's own configuration, and counted otherwise.

// wholePart is a part of an intent of the whole form: the text (Layer "")
// or a layer, with its target.
type wholePart struct {
	Layer  string
	Text   string
	target linkclient.Layer
}

// wholeParts reads an intent of the whole form. A text this program's
// checks refuse refuses the whole intent, as Parts does.
func wholeParts(in linkclient.Intent) ([]wholePart, error) {
	var out []wholePart
	if in.Patches != "" {
		if _, refused := intent.CheckWholeDetailedWith(in.Patches, intent.TalosRedaction); len(refused) > 0 {
			return nil, ErrParts
		}
		out = append(out, wholePart{Text: in.Patches})
	}
	layers := slices.Clone(in.Layers)
	slices.SortStableFunc(layers, func(a, b linkclient.Layer) int {
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), cmp.Compare(a.Position, b.Position), cmp.Compare(a.ID, b.ID))
	})
	for _, l := range layers {
		if l.ID == "" || len(l.Removals) > 0 {
			return nil, ErrParts
		}
		if _, refused := intent.CheckWholeLayerDetailedWith(l.Patches, intent.TalosRedaction); len(refused) > 0 {
			return nil, ErrParts
		}
		out = append(out, wholePart{Layer: l.ID, Text: l.Patches, target: l})
	}
	if len(out) == 0 {
		return nil, ErrParts
	}
	return out, nil
}

// asPart is the part as the selection of Parts reads it.
func (w wholePart) asPart() Part { return Part{Layer: w.Layer, target: w.target} }

// compareWhole is Compare for an intent of the whole form.
func (p *Pass) compareWhole(ctx context.Context, in linkclient.Intent, machines []string) []linkclient.IntentReport {
	parts, err := wholeParts(in)
	if err != nil {
		p.Log.Warn("agent: this agent's checks refuse the intent (its version may be older than the hub's); nothing is compared", "version", in.Version)
		return nil
	}
	if len(machines) == 0 {
		return nil
	}
	r, err := p.Open(ctx)
	if err != nil {
		p.Log.Warn("agent: the Talos API could not be opened; nothing is compared")
		return nil
	}
	defer r.Close() //nolint:errcheck // a reader that does not close has nothing to lose

	timeout := p.MachineTimeout
	if timeout <= 0 {
		timeout = observe.DefaultMachineTimeout
	}
	var out []linkclient.IntentReport
	for _, m := range machines {
		if ctx.Err() != nil {
			return nil
		}
		rep, why := p.wholeMachine(ctx, r, m, timeout, parts)
		if why != "" {
			p.Log.Info("agent: a machine was not compared with the intent", "machine", m, "why", why)
			rep = linkclient.IntentReport{Machine: m, NotCompared: true}
		}
		rep.IntentVersion, rep.IntentDigest = in.Version, in.Digest
		out = append(out, rep)
	}
	return out
}

func (p *Pass) wholeMachine(ctx context.Context, r observe.TalosReader, addr string, timeout time.Duration, parts []wholePart) (linkclient.IntentReport, string) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	f := Facts{Address: addr}
	selection := make([]Part, len(parts))
	for i, w := range parts {
		selection[i] = w.asPart()
	}
	if NeedsLabels(selection) {
		lr, ok := r.(observe.LabelReader)
		if !ok {
			return linkclient.IntentReport{}, "its node labels cannot be read by this agent"
		}
		labels, err := lr.NodeLabels(ctx, addr)
		if err != nil {
			return linkclient.IntentReport{}, "its node labels could not be read"
		}
		f.Labels, f.LabelsKnown = labels, true
	}
	v, err := r.Version(ctx, addr)
	if err != nil {
		return linkclient.IntentReport{}, "its version could not be read"
	}
	if _, ok := allowlist.StringFormats[allowlist.FormatVersion](v.Tag); !ok {
		return linkclient.IntentReport{}, "its version is not in the form of a Talos version"
	}
	raw, err := r.MachineConfig(ctx, addr)
	switch {
	case err != nil:
		return linkclient.IntentReport{}, "its configuration could not be read"
	case len(raw) > observe.MaxConfigBytes:
		return linkclient.IntentReport{}, "its configuration is larger than the agent reads"
	}
	f.ControlPlane, f.RoleKnown = Role(raw)
	var (
		layers  []wholeimport.Layer
		reached []string
	)
	for i, w := range parts {
		ok, err := selection[i].reaches(f)
		if err != nil {
			return linkclient.IntentReport{}, "which parts of the intent reach it cannot be told"
		}
		if !ok {
			continue
		}
		layers = append(layers, wholeimport.Layer{Name: w.Layer, Text: w.Text})
		if w.Layer != "" && w.target.Rank != linkclient.RankMachine {
			reached = append(reached, w.Layer)
		}
	}
	if len(layers) == 0 {
		return linkclient.IntentReport{}, "no part of the intent reaches it"
	}
	rendered, err := wholeimport.Render(layers)
	if err != nil {
		return linkclient.IntentReport{}, "the parts of the intent that reach it cannot be rendered"
	}
	if len(rendered.Sources) > intent.MaxPaths {
		return linkclient.IntentReport{}, "its rendering has more paths than a report holds"
	}
	// The machine is read as an import reads it: Talos's redaction first,
	// and nothing after works on the unredacted copy.
	text, _, err := intent.ReadWhole(raw)
	raw = nil //nolint:ineffassign,wastedassign // the unredacted copy is not used again
	_ = raw
	switch {
	case errors.Is(err, intent.ErrWholeSecretElsewhere):
		p.Log.Warn("agent: a value Talos redacts is also written where Talos does not redact it; the machine is not compared", "machine", addr)
		return linkclient.IntentReport{}, "a value Talos redacts is also written elsewhere"
	case err != nil:
		return linkclient.IntentReport{}, "its configuration cannot be read in the whole form"
	}
	diffs, err := wholeimport.Compare(rendered, text)
	if err != nil {
		return linkclient.IntentReport{}, "its configuration cannot be compared in the whole form"
	}
	rep := linkclient.IntentReport{Machine: addr, TalosVersion: v.Tag, Whole: true, Reached: reached}
	// A report holds the rendering's paths and the named extra ones, at
	// most intent.MaxPaths together, as the hub stores it.
	room := intent.MaxPaths - len(rendered.Sources)
	for _, d := range diffs {
		res := linkclient.PathResult{Document: d.Path.Document, Path: d.Path.Path, Layer: d.Layer}
		switch d.State {
		case wholeimport.Differs:
			res.State = linkclient.Differs
		case wholeimport.Absent:
			res.State = linkclient.Absent
		case wholeimport.Extra:
			if !p.NamesExtra || room == 0 {
				rep.Unnamed++
				continue
			}
			room--
			res.State = linkclient.Extra
		default:
			return linkclient.IntentReport{}, "its configuration cannot be compared in the whole form"
		}
		rep.Paths = append(rep.Paths, res)
	}
	return rep, ""
}
