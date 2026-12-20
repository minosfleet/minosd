package compare

import (
	"errors"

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
	// reason, when set, is every machine's: nothing is rendered.
	reason string
}

// importRenderOf prepares the rendering of an import's machines from in;
// nil when in is not an intent of the settings form, so that no machine
// says anything of a rendering. raws are the configurations the import's
// read took, in its order (nil for a machine not read): the cluster's
// secrets bundle is read from the first control plane among them that
// gives it, and no machine is read again.
func importRenderOf(in *linkclient.Intent, raws [][]byte) *importRender {
	if in == nil || !in.Settings {
		return nil
	}
	parts, err := SettingsParts(*in)
	if err != nil {
		return &importRender{reason: linkclient.RenderedUnreadable}
	}
	// Layers matched by keys are of the patches form; and which layers
	// targeted by node labels reach a machine the hub cannot tell, so it
	// shows no rendering of such an intent: none is made, and no label
	// is read.
	if HasMatch(parts) || NeedsLabels(parts) {
		return &importRender{reason: linkclient.RenderedUnknown}
	}
	for _, raw := range raws {
		if raw == nil {
			continue
		}
		if cp, known := Role(raw); !known || !cp {
			continue
		}
		if c, err := ClusterOf(parts, raw); err == nil {
			return &importRender{parts: parts, c: c, version: in.Version}
		}
	}
	return &importRender{reason: linkclient.RenderedNoCluster}
}

// machine renders one machine read at addr (raw: as it holds its
// configuration, secrets included, never kept): the rendering and its
// version, or the reason there is none. Nothing when ir is nil.
func (ir *importRender) machine(addr string, raw []byte) (rendered string, version uint64, reason string) {
	if ir == nil {
		return "", 0, ""
	}
	if ir.reason != "" {
		return "", 0, ir.reason
	}
	f := Facts{Address: addr}
	f.ControlPlane, f.RoleKnown = Role(raw)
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
