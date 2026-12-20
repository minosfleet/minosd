package compare

import (
	"context"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// importRender renders the machines of a config import from the cluster's
// intent of the settings form, as a comparison renders them
// (RenderSettings): the machine's configuration over Talos's base, read as
// the import reads the machine (Talos's redaction, every secret `!kept`,
// the image fields upgrades own left out). The cluster's secrets bundle
// stays in it and goes nowhere.
type importRender struct {
	parts   []Part
	c       *Cluster
	version uint64
	labels  bool
	// reason, when set, is every machine's: nothing is rendered.
	reason string
}

// importRenderOf prepares the rendering of an import's machines from in;
// nil when in is not an intent of the settings form, so that no machine
// says anything of a rendering. machines are the import's, among which
// the bundle is read from the first control plane that gives it.
func (p *Pass) importRenderOf(ctx context.Context, r observe.TalosReader, in *linkclient.Intent, machines []string, timeout time.Duration) *importRender {
	if in == nil || !in.Settings {
		return nil
	}
	parts, err := SettingsParts(*in)
	if err != nil {
		return &importRender{reason: linkclient.RenderedUnreadable}
	}
	// Layers matched by keys are of the patches form; the settings form
	// takes none (its comparison holds them to keys it reads besides).
	if HasMatch(parts) {
		return &importRender{reason: linkclient.RenderedUnknown}
	}
	c := p.clusterOf(ctx, r, parts, machines, timeout)
	if c == nil {
		return &importRender{reason: linkclient.RenderedNoCluster}
	}
	return &importRender{parts: parts, c: c, version: in.Version, labels: NeedsLabels(parts)}
}

// machine renders one machine read at addr (raw: as it holds its
// configuration, secrets included, never kept): the rendering and its
// version, or the reason there is none. Nothing when ir is nil.
func (ir *importRender) machine(ctx context.Context, r observe.TalosReader, addr string, raw []byte) (rendered string, version uint64, reason string) {
	if ir == nil {
		return "", 0, ""
	}
	if ir.reason != "" {
		return "", 0, ir.reason
	}
	f := Facts{Address: addr}
	f.ControlPlane, f.RoleKnown = Role(raw)
	if ir.labels {
		lr, ok := r.(observe.LabelReader)
		if !ok {
			return "", 0, linkclient.RenderedUnknown
		}
		labels, err := lr.NodeLabels(ctx, addr)
		if err != nil {
			return "", 0, linkclient.RenderedUnknown
		}
		f.Labels, f.LabelsKnown = labels, true
	}
	out, _, err := RenderSettings(ir.parts, f, ir.c, raw)
	var (
		u *UnmergedError
		k *KeptAbsentError
		t *TalosKeepsError
	)
	switch {
	case err == nil:
		return out.Text, ir.version, ""
	case errors.As(err, &u), errors.Is(err, ErrSettingsUnmerged):
		return "", 0, linkclient.RenderedUnmerged
	case errors.As(err, &k), errors.Is(err, ErrKeptAbsent):
		return "", 0, linkclient.RenderedKeptAbsent
	case errors.As(err, &t):
		return "", 0, linkclient.RenderedTalosKeeps
	case errors.Is(err, ErrNothingReaches):
		return "", 0, linkclient.RenderedNotReached
	case errors.Is(err, ErrUnknownFacts):
		return "", 0, linkclient.RenderedUnknown
	}
	return "", 0, linkclient.RenderedUnreadable
}
