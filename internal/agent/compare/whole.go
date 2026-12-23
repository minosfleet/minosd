package compare

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strings"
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

// WholeParts reads an intent of the whole form: its text and its layers,
// in the order they take effect. A text this program's checks refuse
// refuses the whole intent, as Parts does.
func WholeParts(in linkclient.Intent) ([]Part, error) {
	if !in.Whole {
		return nil, ErrParts
	}
	var out []Part
	if in.Patches != "" {
		if _, refused := intent.CheckWholeDetailedWith(in.Patches, intent.TalosRedaction); len(refused) > 0 {
			return nil, ErrParts
		}
		out = append(out, Part{Whole: true, Text: in.Patches})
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
		out = append(out, Part{Layer: l.ID, Whole: true, Text: l.Patches, target: l})
	}
	if len(out) == 0 {
		return nil, ErrParts
	}
	return out, nil
}

// ErrNothingReaches says that no part of an intent reaches a machine.
var ErrNothingReaches = errors.New("compare: no part of the intent reaches the machine")

// Render is a machine's configuration as the parts of an intent of the
// whole form that reach it render it, with the role and label layers among
// them. ErrUnknownFacts: which parts reach it cannot be told;
// ErrNothingReaches: none does.
func Render(parts []Part, f Facts) (wholeimport.Rendering, []string, error) {
	var (
		layers  []wholeimport.Layer
		reached []string
	)
	for _, w := range parts {
		if !w.Whole {
			return wholeimport.Rendering{}, nil, ErrParts
		}
		ok, err := w.reaches(f)
		if err != nil {
			return wholeimport.Rendering{}, nil, err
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
		return wholeimport.Rendering{}, nil, ErrNothingReaches
	}
	r, err := wholeimport.Render(layers)
	if err != nil {
		return wholeimport.Rendering{}, nil, err
	}
	return r, reached, nil
}

// compareWhole is Compare for an intent of the whole form.
func (p *Pass) compareWhole(ctx context.Context, in linkclient.Intent, machines []string) []linkclient.IntentReport {
	parts, err := WholeParts(in)
	if err != nil {
		p.Log.Warn("agent: this agent's checks refuse the intent (its version may be older than the hub's); nothing is compared", "version", in.Version)
		return refusedAll(in, machines)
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
	k := p.key(ctx)
	var out []linkclient.IntentReport
	for _, m := range machines {
		if ctx.Err() != nil {
			return nil
		}
		rep, no := p.wholeMachine(ctx, r, m, timeout, parts, wholeRender, k)
		if no.words != "" {
			p.Log.Info("agent: a machine was not compared with the intent", "machine", m, "why", no.words)
			rep = linkclient.IntentReport{Machine: m, NotCompared: true, Why: no.reason}
		}
		rep.IntentVersion, rep.IntentDigest = in.Version, in.Digest
		out = append(out, rep)
	}
	return out
}

// wholeRender renders an intent of the whole form for a machine; raw is
// not read.
func wholeRender(parts []Part, f Facts, _ []byte) (wholeimport.Rendering, []string, error) {
	return Render(parts, f)
}

// renderFunc renders a machine's configuration from the parts that reach
// it, in the whole form's terms; raw is the machine's configuration.
type renderFunc func(parts []Part, f Facts, raw []byte) (wholeimport.Rendering, []string, error)

func (p *Pass) wholeMachine(ctx context.Context, r observe.TalosReader, addr string, timeout time.Duration, parts []Part, render renderFunc, k *observe.Key) (linkclient.IntentReport, why) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	f := Facts{Address: addr}
	if NeedsLabels(parts) {
		lr, ok := r.(observe.LabelReader)
		if !ok {
			return linkclient.IntentReport{}, why{linkclient.NotJudged, "its node labels cannot be read by this agent"}
		}
		labels, err := lr.NodeLabels(ctx, addr)
		if err != nil {
			return linkclient.IntentReport{}, why{linkclient.NotRead, "its node labels could not be read"}
		}
		f.Labels, f.LabelsKnown = labels, true
	}
	v, err := r.Version(ctx, addr)
	if err != nil {
		return linkclient.IntentReport{}, why{linkclient.NotRead, "its version could not be read"}
	}
	if _, ok := allowlist.StringFormats[allowlist.FormatVersion](v.Tag); !ok {
		return linkclient.IntentReport{}, why{linkclient.NotJudged, "its version is not in the form of a Talos version"}
	}
	was, since := p.Memory.begin(addr)
	raw, err := r.MachineConfig(ctx, addr)
	switch {
	case err != nil:
		return linkclient.IntentReport{}, why{linkclient.NotRead, "its configuration could not be read"}
	case len(raw) > observe.MaxConfigBytes:
		return linkclient.IntentReport{}, why{linkclient.TooLarge, "its configuration is larger than the agent reads"}
	}
	f.ControlPlane, f.RoleKnown = Role(raw)
	rendered, reached, err := render(parts, f, raw)
	if at, msg := settingsInvalid(err); msg != "" {
		// Settings that cannot be given to the machine: the report says
		// where, by the settings' own paths, and nothing else.
		if len(at) > intent.MaxPaths {
			return linkclient.IntentReport{}, why{linkclient.TooLarge, "its rendering has more paths than a report holds"}
		}
		rep := linkclient.IntentReport{Machine: addr, TalosVersion: v.Tag, Whole: true, Reached: reached}
		for _, p := range at {
			rep.Paths = append(rep.Paths, linkclient.PathResult{Document: p.Document, Path: p.Path, State: linkclient.Invalid, Message: msg})
		}
		return rep, why{}
	}
	switch {
	case errors.Is(err, ErrNothingReaches):
		return linkclient.IntentReport{}, why{linkclient.NothingReaches, "no part of the intent reaches it"}
	case errors.Is(err, ErrUnknownFacts):
		return linkclient.IntentReport{}, why{linkclient.NotRead, "which parts of the intent reach it cannot be told"}
	case errors.Is(err, ErrNoCluster):
		return linkclient.IntentReport{}, why{linkclient.NotRead, "the cluster's secrets bundle could not be read from a control plane"}
	case err != nil:
		return linkclient.IntentReport{}, why{linkclient.NotJudged, "the parts of the intent that reach it cannot be rendered"}
	}
	if len(rendered.Sources) > intent.MaxPaths {
		return linkclient.IntentReport{}, why{linkclient.TooLarge, "its rendering has more paths than a report holds"}
	}
	// The machine is read as an import reads it: Talos's redaction first,
	// and nothing after works on the unredacted copy.
	text, _, err := intent.ReadWhole(raw)
	raw = nil //nolint:ineffassign,wastedassign // the unredacted copy is not used again
	_ = raw
	switch {
	case errors.Is(err, intent.ErrWholeSecretElsewhere):
		p.Log.Warn("agent: a value Talos redacts is also written where Talos does not redact it; the machine is not compared", "machine", addr)
		return linkclient.IntentReport{}, why{linkclient.SecretElsewhere, "a value Talos redacts is also written elsewhere"}
	case err != nil:
		return linkclient.IntentReport{}, why{linkclient.NotJudged, "its configuration cannot be read in the whole form"}
	}
	diffs, held, err := wholeimport.CompareHeld(rendered, text)
	if err != nil {
		return linkclient.IntentReport{}, why{linkclient.NotJudged, "its configuration cannot be compared in the whole form"}
	}
	changed := make([]bool, len(diffs))
	if p.Memory.read(addr, since, seen{text: text}) {
		changed = changedText(rendered, was.text, diffs, held)
	}
	// Of every difference, those not named below too.
	rep := linkclient.IntentReport{Machine: addr, TalosVersion: v.Tag, Whole: true, Reached: reached,
		Values: valuesDigest(k, addr, HeldWhole(diffs, held))}
	// A report holds the rendering's paths and the named extra ones, at
	// most intent.MaxPaths together, as the hub stores it.
	room := intent.MaxPaths - len(rendered.Sources)
	for i, d := range diffs {
		res := linkclient.PathResult{Document: d.Path.Document, Path: d.Path.Path, Layer: d.Layer, Changed: changed[i]}
		switch d.State {
		case wholeimport.Differs:
			res.State = linkclient.Differs
		case wholeimport.Absent:
			res.State = linkclient.Absent
			if d.Path.Path == "" {
				// A document the rendering adds: a path of the report
				// besides the rendering's own.
				if room == 0 {
					return linkclient.IntentReport{}, why{linkclient.TooLarge, "its rendering has more paths than a report holds"}
				}
				room--
			}
		case wholeimport.Extra:
			if !p.NamesExtra || room == 0 {
				rep.Unnamed++
				continue
			}
			room--
			res.State = linkclient.Extra
		default:
			return linkclient.IntentReport{}, why{linkclient.NotJudged, "its configuration cannot be compared in the whole form"}
		}
		rep.Paths = append(rep.Paths, res)
	}
	return rep, why{}
}

// compareSettings is Compare for an intent of the settings form: each
// machine is compared as one of the whole form is, with its configuration
// rendered from Talos's base (RenderSettings). The cluster's secrets
// bundle is read from the first control plane among all whose
// configuration gives one; without it nothing is compared.
func (p *Pass) compareSettings(ctx context.Context, in linkclient.Intent, machines, all []string) []linkclient.IntentReport {
	parts, err := SettingsParts(in)
	if err != nil {
		p.Log.Warn("agent: this agent's checks refuse the intent (its version may be older than the hub's); nothing is compared", "version", in.Version)
		return refusedAll(in, machines)
	}
	p.keepSaid(all)
	if len(machines) == 0 {
		return nil
	}
	r, err := p.Open(ctx)
	if err != nil {
		p.Log.Warn("agent: the Talos API could not be opened; nothing is compared")
		return nil
	}
	defer r.Close() //nolint:errcheck // a reader that does not close has nothing to lose

	timeout := p.timeout()
	c := p.clusterOf(ctx, r, parts, all, timeout)
	if HasMatch(parts) {
		parts, _ = HoldMatches(parts, ReadKeys(ctx, r, all, timeout))
	}
	render := func(parts []Part, f Facts, raw []byte) (wholeimport.Rendering, []string, error) {
		if c == nil {
			return wholeimport.Rendering{}, nil, ErrNoCluster
		}
		r, reached, err := RenderSettings(parts, f, c, raw)
		var u *UnmergedError
		if errors.As(err, &u) {
			p.sayUnmerged(f.Address, in.Digest, u.Paths)
		} else if err == nil {
			p.forgetSaid(f.Address)
		}
		return r, reached, err
	}
	k := p.key(ctx)
	var out []linkclient.IntentReport
	for _, m := range machines {
		if ctx.Err() != nil {
			return nil
		}
		rep, no := p.wholeMachine(ctx, r, m, timeout, parts, render, k)
		if no.words != "" {
			p.Log.Info("agent: a machine was not compared with the intent", "machine", m, "why", no.words)
			rep = linkclient.IntentReport{Machine: m, NotCompared: true, Why: no.reason}
		}
		rep.IntentVersion, rep.IntentDigest = in.Version, in.Digest
		out = append(out, rep)
	}
	return out
}

// settingsInvalid are the places and the message of a machine whose
// settings cannot be given to it: an UnmergedError, a KeptAbsentError or
// a TalosKeepsError;
// no message for any other error.
func settingsInvalid(err error) ([]intent.Path, string) {
	var u *UnmergedError
	var k *KeptAbsentError
	var t *TalosKeepsError
	switch {
	case errors.As(err, &u) && len(u.At) > 0:
		return u.At, intent.MsgSettingsUnmerged
	case errors.As(err, &k) && len(k.At) > 0:
		return k.At, intent.MsgSettingsKeptAbsent
	case errors.As(err, &t) && len(t.At) > 0:
		return t.At, intent.MsgSettingsTalosKeeps
	}
	return nil, ""
}

// clusterOf reads the cluster's secrets bundle from the first machine of
// machines whose configuration is a control plane's and gives one; nil
// when none does. The configurations read are not kept.
func (p *Pass) clusterOf(ctx context.Context, r observe.TalosReader, parts []Part, machines []string, timeout time.Duration) *Cluster {
	for _, m := range machines {
		if ctx.Err() != nil {
			return nil
		}
		mctx, cancel := context.WithTimeout(ctx, timeout)
		raw, err := r.MachineConfig(mctx, m)
		cancel()
		if err != nil || len(raw) > observe.MaxConfigBytes {
			continue
		}
		if cp, known := Role(raw); !known || !cp {
			continue
		}
		if c, err := ClusterOf(parts, raw); err == nil {
			return c
		}
	}
	p.Log.Warn("agent: no control plane gave the cluster's secrets bundle; the settings are not compared")
	return nil
}

// sayUnmerged logs, once per machine, intent digest and paths, that the
// settings' merge refuses the machine. Field names only: the owner says
// the value with !replace or !remove at these paths. It is said again
// once the machine rendered in between (forgetSaid) or left the pass's
// members and came back (keepSaid).
func (p *Pass) sayUnmerged(machine, digest string, paths []string) {
	key := digest + "\x00" + strings.Join(paths, "\x00")
	p.saidMu.Lock()
	if p.said == nil {
		p.said = map[string]string{}
	}
	same := p.said[machine] == key
	p.said[machine] = key
	p.saidMu.Unlock()
	if !same {
		p.Log.Warn("agent: the settings' layers merge otherwise than Talos applies them one after another; say the value exactly with !replace or !remove", "machine", machine, "paths", paths)
	}
}

// forgetSaid drops what the log said of a machine that rendered, so that
// a later refusal is said again.
func (p *Pass) forgetSaid(machine string) {
	p.saidMu.Lock()
	delete(p.said, machine)
	p.saidMu.Unlock()
}

// keepSaid drops what the log said of the machines that are not among
// members, the machines of the pass: a machine that left is forgotten.
func (p *Pass) keepSaid(members []string) {
	p.saidMu.Lock()
	for m := range p.said {
		if !slices.Contains(members, m) {
			delete(p.said, m)
		}
	}
	p.saidMu.Unlock()
}
