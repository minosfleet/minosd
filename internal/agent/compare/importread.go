package compare

import (
	"context"
	"errors"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// ReadImport reads the machines of a config import, each named by the
// address it was read at in the snapshot: its configuration in the whole
// form (intent.ReadWhole: Talos's own redaction, secrets and identity
// `!kept`, the images upgrades own left out), its role, or the reason it
// was not read; and the settings of each machine read (settings), from
// Talos's generated base of contract ("" to infer it). tooLarge says that
// the read is larger than the agent sends; nothing of it is then
// returned. When in is the cluster's intent of the settings form, each
// machine read is also rendered from it (importRender), or says why not.
// It reads through the Talos API only, as Compare does, and writes
// nothing.
func (p *Pass) ReadImport(ctx context.Context, machines []string, contract string, in *linkclient.Intent) (out []linkclient.ConfigImportMachine, tooLarge bool) {
	if len(machines) == 0 {
		return nil, false
	}
	if len(machines) > linkclient.MaxConfigImportMachines {
		p.Log.Warn("agent: the config import names more machines than the agent sends; nothing of it is sent")
		return nil, true
	}
	unread := func(reason string) []linkclient.ConfigImportMachine {
		out := make([]linkclient.ConfigImportMachine, len(machines))
		for i, m := range machines {
			out[i] = linkclient.ConfigImportMachine{Machine: m, Reason: reason}
		}
		return out
	}
	r, err := p.Open(ctx)
	if err != nil {
		p.Log.Warn("agent: the Talos API could not be opened; no machine is read for the config import")
		return unread(linkclient.ImportUnreachable), false
	}
	defer r.Close() //nolint:errcheck // a reader that does not close has nothing to lose

	timeout := p.MachineTimeout
	if timeout <= 0 {
		timeout = observe.DefaultMachineTimeout
	}
	// The key the reads are digested with; without one they go without.
	var key *observe.Key
	if p.Key != nil {
		if k, err := p.Key(ctx); err == nil {
			key = k
		} else {
			p.Log.Warn("agent: the digest key could not be read; the config import is sent without the reads' digests, and no apply request can be bound to it")
		}
	}
	total := 0
	// The configurations read, kept only until the machines are rendered.
	var raws [][]byte
	// The machines read, loaded, for their settings; dropped when they are
	// computed.
	var live []config.Provider
	for _, m := range machines {
		if ctx.Err() != nil {
			return nil, false
		}
		rm, cfg, raw := p.importMachine(ctx, r, m, timeout)
		if rm.Reason != "" {
			raw = nil
		}
		if rm.Reason == "" && key != nil {
			rm.Read = ReadDigest(key, m, rm.Text)
		}
		if rm.Reason != "" {
			// The address and a fixed reason; never what Talos answered.
			p.Log.Info("agent: a machine was not read for the config import", "machine", m, "why", rm.Reason)
		}
		// Counted as the hub's link counts it: every field of the machine.
		total += len(rm.Text) + len(rm.Machine) + len(rm.Role) + len(rm.Reason) + len(rm.Read)
		for _, o := range rm.OwnedByUpgrades {
			total += len(o.Document) + len(o.Path)
		}
		if len(rm.Text) > linkclient.MaxConfigImportText || total > linkclient.MaxConfigImportRead {
			p.Log.Warn("agent: the config import is larger than the agent sends; nothing of it is sent")
			return nil, true
		}
		out = append(out, rm)
		live = append(live, cfg)
		if in != nil {
			raws = append(raws, raw)
		}
	}
	if render := importRenderOf(in, raws); render != nil {
		for i := range out {
			if ctx.Err() != nil {
				return nil, false
			}
			if out[i].Reason != "" {
				continue
			}
			out[i].Rendered, out[i].RenderedVersion, out[i].RenderedReason = render.machine(out[i].Machine, raws[i])
			if out[i].RenderedReason != "" {
				p.Log.Info("agent: a machine was not rendered from the intent for the config import", "machine", out[i].Machine, "why", out[i].RenderedReason)
			}
		}
	}
	raws = nil //nolint:ineffassign,wastedassign // the configurations are not kept
	_ = raws
	settingsOf(out, live, contract)
	live = nil //nolint:ineffassign,wastedassign // the configurations are not used again
	_ = live
	// Settings ride beside the text and never fail the read: where a
	// machine's text and settings together, or the read with them, would
	// pass the bounds, its settings are dropped and said tooLarge.
	for i := range out {
		rm := &out[i]
		if rm.Settings == "" {
			continue
		}
		size := len(rm.Settings) + len(rm.Contract)
		for _, c := range rm.Contracts {
			size += len(c.Contract) + 8
		}
		if len(rm.Text)+len(rm.Settings) > linkclient.MaxConfigImportText || total+size > linkclient.MaxConfigImportRead {
			rm.Settings, rm.Contract, rm.Contracts, rm.SettingsReason = "", "", nil, linkclient.SettingsTooLarge
			size = len(rm.SettingsReason)
		}
		total += size
	}
	// So does the rendering, after the settings.
	for i := range out {
		rm := &out[i]
		if rm.Rendered == "" {
			continue
		}
		if len(rm.Text)+len(rm.Settings)+len(rm.Rendered) > linkclient.MaxConfigImportText || total+len(rm.Rendered) > linkclient.MaxConfigImportRead {
			rm.Rendered, rm.RenderedVersion, rm.RenderedReason = "", 0, linkclient.RenderedTooLarge
			continue
		}
		total += len(rm.Rendered)
	}
	// What the link counts decides (ConfigImportMachineSize: every field,
	// the reasons and 8 bytes a machine included). Past its bound the
	// largest rendering is dropped, then the largest settings, until the
	// read fits; a read that does not fit without them is too large.
	if !fitImport(out) {
		p.Log.Warn("agent: the config import is larger than the agent sends; nothing of it is sent")
		return nil, true
	}
	for _, rm := range out {
		if rm.SettingsReason != "" {
			p.Log.Info("agent: a machine's settings were not taken for the config import", "machine", rm.Machine, "why", rm.SettingsReason)
		}
	}
	return out, false
}

// importMachine reads one machine: what is sent of it, its configuration
// loaded (secrets included, never sent) for its settings, or nil when it
// was not read or Talos's loader does not take it, and the configuration
// as read (never sent) for its rendering, nil when it was not read.
func (p *Pass) importMachine(ctx context.Context, r observe.TalosReader, addr string, timeout time.Duration) (linkclient.ConfigImportMachine, config.Provider, []byte) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	out := linkclient.ConfigImportMachine{Machine: addr}
	m, err := r.MachineConfig(ctx, addr)
	switch {
	case errors.Is(err, observe.ErrConfigTooLarge), errors.Is(err, agentdocs.ErrUnreadable):
		out.Reason = linkclient.ImportUnreadable
		return out, nil, nil
	case err != nil:
		out.Reason = linkclient.ImportUnreachable
		return out, nil, nil
	}
	// The owner's part is imported; what was left out of it is counted, so
	// that the import never reads as the whole machine when it is not.
	raw, err := m.Bytes()
	left, lerr := m.Left()
	switch {
	case err != nil || lerr != nil:
		out.Reason = linkclient.ImportUnreadable
		return out, nil, nil
	case len(raw) > observe.MaxConfigBytes:
		out.Reason = linkclient.ImportUnreadable
		return out, nil, nil
	}
	controlPlane, known := Role(raw)
	if !known {
		out.Reason = linkclient.ImportUnreadable
		return out, nil, nil
	}
	text, owned, err := intent.ReadWhole(raw)
	switch {
	case errors.Is(err, intent.ErrWholeKeyMaterial):
		out.Reason = linkclient.ImportPrivateKey
		return out, nil, nil
	case errors.Is(err, intent.ErrWholeSecretElsewhere):
		// The owner's to fix; which value is never said.
		p.Log.Warn("agent: a value Talos redacts is also written where Talos does not redact it; the machine is not read for the config import", "machine", addr)
		out.Reason = linkclient.ImportSecretCopied
		return out, nil, nil
	case err != nil:
		out.Reason = linkclient.ImportUnreadable
		return out, nil, nil
	}
	// Loaded only for the settings, which judge what they send themselves;
	// a machine Talos's loader refuses is read without them.
	cfg, err := talosbase.Load(raw)
	if err != nil {
		cfg = nil
	}
	out.Role = "worker"
	if controlPlane {
		out.Role = "controlplane"
	}
	out.Text = text
	out.LeftOut = linkclient.LeftOut{Agent: left.Agent, Foreign: left.Foreign}
	for _, o := range owned {
		out.OwnedByUpgrades = append(out.OwnedByUpgrades, linkclient.ImportPath{Document: o.Document, Path: o.Path})
	}
	return out, cfg, raw
}

// fitImport holds a read to the link's bound as the link counts it:
// renderings first, then settings, the largest first, are dropped and said
// tooLarge until it fits. False when it does not fit without them.
func fitImport(out []linkclient.ConfigImportMachine) bool {
	size := 0
	for _, m := range out {
		size += linkclient.ConfigImportMachineSize(m)
	}
	for size > linkclient.MaxConfigImportRead {
		r, s := -1, -1
		for i, m := range out {
			if m.Rendered != "" && (r < 0 || len(m.Rendered) > len(out[r].Rendered)) {
				r = i
			}
			if m.Settings != "" && (s < 0 || len(m.Settings) > len(out[s].Settings)) {
				s = i
			}
		}
		i := r
		if i < 0 {
			i = s
		}
		if i < 0 {
			return false
		}
		size -= linkclient.ConfigImportMachineSize(out[i])
		if r >= 0 {
			out[i].Rendered, out[i].RenderedVersion, out[i].RenderedReason = "", 0, linkclient.RenderedTooLarge
		} else {
			out[i].Settings, out[i].Contract, out[i].Contracts, out[i].SettingsReason = "", "", nil, linkclient.SettingsTooLarge
		}
		size += linkclient.ConfigImportMachineSize(out[i])
	}
	return true
}
