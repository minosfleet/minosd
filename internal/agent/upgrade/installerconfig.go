package upgrade

import (
	"context"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/types/runtime/extensions"
	"github.com/siderolabs/talos/pkg/machinery/gendata"
	"golang.org/x/mod/semver"

	"github.com/minosfleet/minosd/internal/agent/observe"
)

// A target's installer checks the machine's configuration before it writes
// anything, as for a machine about to be installed, and stops on what it
// refuses. Talos leaves the checks of an installation out when it applies a
// configuration to a machine that is installed already (modeWrapper in
// internal/app/machined/internal/server/v1alpha1/v1alpha1_server.go of
// siderolabs/talos), so a machine can run one its next installer refuses:
// the upgrade would then stop on that machine, with the ones before it
// upgraded. The plan makes the installer's check first, on every machine
// it will install, before any of them changes.

// talosMode is Talos's word for how a machine runs (observe.Version.Mode),
// as its configuration's validation asks for it.
type talosMode string

func (m talosMode) String() string { return string(m) }

// RequiresInstall is true of metal alone, as in Talos (runtime.Mode); a
// mode the machine did not say is taken as metal, the stricter one.
func (m talosMode) RequiresInstall() bool { return m == "metal" || m == "" }
func (m talosMode) InContainer() bool     { return m == "container" }

// installerRefuses says why the installer of version target would refuse a
// machine's configuration, "" when it would not. What Talos says of it is
// never kept: it may quote a value. checked is false when only the one rule
// known of every supported version was asked: the validation at hand is of
// the very Talos release this agent is built with, and Talos changes its
// rules between patches too, both ways.
func installerRefuses(raw []byte, mode talosMode, target string) (why Reason, checked bool) {
	checked = semver.Compare(target, gendata.VersionTag) == 0
	cfg, err := configloader.NewFromBytes(raw)
	if err != nil {
		if checked {
			return ReasonInstallerRefuses, true
		}
		// Not one this agent can judge, as one it could not read.
		return ReasonConfigUnread, false
	}
	if v1 := cfg.RawV1Alpha1(); mode.RequiresInstall() && v1 != nil && v1.MachineConfig != nil {
		if in := v1.MachineConfig.MachineInstall; in != nil && len(in.InstallExtraKernelArgs) > 0 && in.GrubUseUKICmdline() { //nolint:staticcheck // the deprecated section is what holds them
			return ReasonKernelArgs, checked
		}
	}
	if !checked && semver.Compare(semver.MajorMinor(target), "v1.15") >= 0 {
		// From 1.15 an extension service's configuration file is taken only
		// at an absolute, clean mount path other than "/", once, not under
		// another, and of a service name of its form; 1.14 asked only that
		// the path be set, so a machine of 1.14 may hold what every 1.15
		// installer refuses. The rule is the linked library's, of 1.15 or
		// later.
		for _, d := range cfg.Documents() {
			if svc, ok := d.(*extensions.ServiceConfigV1Alpha1); ok {
				if _, err := svc.Validate(mode); err != nil {
					return ReasonInstallerRefuses, false
				}
			}
		}
	}
	if !checked {
		return "", false
	}
	if _, err := cfg.ValidateAsClient(mode); err != nil {
		return ReasonInstallerRefuses, true
	}
	return "", true
}

// configs asks installerRefuses of every machine the run will install.
func (r *run) configs(ctx context.Context, t Talos, work []*entry) (*entry, Reason) {
	e := r.e
	if e.cfg.OpenConfigs == nil {
		return nil, ReasonConfigUnread
	}
	cs, err := e.openConfigs(ctx)
	if err != nil {
		return nil, ReasonConfigUnread
	}
	defer cs.Close() //nolint:errcheck // a reader that does not close has nothing to lose
	for _, en := range work {
		var v observe.Version
		if err := e.retried(ctx, func(rctx context.Context) (err error) {
			v, err = t.Version(rctx, en.addr)
			return err
		}); err != nil {
			return en, ReasonUnreachable
		}
		// A Talos upgrade sends no configuration: the owner's part is
		// checked, and documents of the agent's names are not.
		raw, left, why := e.readActive(ctx, cs, en.addr)
		if why != "" {
			return en, why
		}
		if left {
			e.cfg.Log.Info("agent: upgrade: the installer's check of the configuration did not see the documents of the agent's names; the installer will", "machine", en.addr)
		}
		why, checked := installerRefuses(raw, talosMode(v.Mode), r.req.ToVersion)
		if why != "" {
			return en, why
		}
		if why := r.volumes(ctx, t, en, talosMode(v.Mode)); why != "" {
			return en, why
		}
		if !checked {
			e.cfg.Log.Info("agent: upgrade: the target is not the release of this agent's Talos library: of the installer's checks of the configuration only the kernel arguments' was made, and from 1.15 the extension services'",
				"machine", en.addr, "target", r.req.ToVersion, "library", gendata.VersionTag)
		}
	}
	return nil, ""
}

// volumes refuses a machine with a volume that Talos 1.15 and later wait
// for before the kubelet starts (volumesPending), for a target of 1.15 or
// later on a machine not in a container; a read that fails refuses it too.
func (r *run) volumes(ctx context.Context, t Talos, en *entry, mode talosMode) Reason {
	if semver.Compare(semver.MajorMinor(r.req.ToVersion), "v1.15") < 0 || mode.InContainer() {
		return ""
	}
	var n int
	if err := r.e.retried(ctx, func(rctx context.Context) error {
		cs, ss, err := t.Volumes(rctx, en.addr)
		n = volumesPending(cs, ss)
		return err
	}); err != nil {
		return ReasonUnreachable
	}
	if n > 0 {
		return ReasonVolumesNotReady
	}
	return ""
}
