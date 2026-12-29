package compare

import (
	"errors"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate/secrets"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// settingsOf fills the settings of every machine of out that was read:
// the difference from Talos's generated base of one contract, the image
// fields upgrades own taken away on both sides (the apply takes them from
// the machine), written as one text with !replace and !remove. live[i] is
// out[i]'s configuration as loaded, nil when it was not read or not
// loaded.
//
// The base needs the cluster's secrets bundle, which only a control
// plane's configuration holds: the first control plane of the read gives
// it, and the contract is inferred on it when contract is empty. Nothing
// of the bundle is sent. Settings are sent only when they hold no value
// Talos redacts (talosbase's own comparison with and without redaction)
// and pass intent.CheckSettings, the check the hub runs again.
func settingsOf(out []linkclient.ConfigImportMachine, live []config.Provider, contract string) {
	refuse := func(why string) {
		for i := range out {
			if out[i].Reason == "" {
				out[i].SettingsReason = why
			}
		}
	}
	var cp config.Provider
	for i := range out {
		if out[i].Reason == "" && out[i].Role == "controlplane" && live[i] != nil {
			cp = live[i]
			break
		}
	}
	if cp == nil {
		refuse(linkclient.SettingsNoControlPlane)
		return
	}
	bundle, err := talosbase.BundleOf(cp)
	if err != nil {
		refuse(linkclient.SettingsNoControlPlane)
		return
	}
	ch, inferred := talosbase.InferContract(cp, bundle, machine.TypeControlPlane, intent.SettingsOwned)
	var sizes []linkclient.ContractSize
	for _, c := range talosbase.Contracts() {
		if n, ok := ch.Lines[c.String()]; ok {
			sizes = append(sizes, linkclient.ContractSize{Contract: talosbase.ContractName(c), Lines: n, Secret: ch.Secret[c.String()]})
		}
	}
	var use *config.VersionContract
	switch {
	case contract != "":
		if use = talosbase.ContractNamed(contract); use == nil {
			refuse(linkclient.SettingsUnknownContract)
			return
		}
		// Another layout than the cluster's: the cluster's own secrets
		// stand where this contract's base has none. The reason is the
		// contract, not what a machine holds.
		if ch.Secret[use.String()] {
			refuse(linkclient.SettingsNoCleanContract)
			return
		}
	case errors.Is(inferred, talosbase.ErrNoCleanContract):
		refuse(linkclient.SettingsNoCleanContract)
		return
	case inferred != nil:
		refuse(reasonOf(inferred))
		return
	default:
		use = ch.Contract
	}
	name := clusterNameOf(cp)
	for i := range out {
		if out[i].Reason != "" {
			continue
		}
		// A machine whose text leaves out documents of the agent's names
		// says so by its settings' reason: its text is the owner's part,
		// and an import that gave settings too would read as the whole
		// machine.
		if out[i].LeftOut.Total() > 0 {
			out[i].SettingsReason = linkclient.SettingsAgentDocument
			continue
		}
		text, why := machineSettings(live[i], out[i].Role, name, bundle, use)
		if why != "" {
			out[i].SettingsReason = why
			continue
		}
		out[i].Settings, out[i].Contract, out[i].Contracts = text, talosbase.ContractName(use), sizes
	}
}

// machineSettings is one machine's settings text, or the reason there is
// none.
func machineSettings(live config.Provider, role, clusterName string, bundle *secrets.Bundle, use *config.VersionContract) (string, string) {
	if live == nil {
		return "", linkclient.SettingsUnreadable
	}
	r := machine.TypeWorker
	if role == "controlplane" {
		r = machine.TypeControlPlane
	}
	in, err := talosbase.InputsIn(live, use, clusterName)
	if err != nil {
		return "", reasonOf(err)
	}
	base, err := talosbase.Base(in, bundle, r)
	if err != nil {
		return "", reasonOf(err)
	}
	if base, err = talosbase.Strip(base, intent.SettingsOwned); err != nil {
		return "", reasonOf(err)
	}
	stripped, err := talosbase.Strip(live, intent.SettingsOwned)
	if err != nil {
		return "", reasonOf(err)
	}
	// What the owner wrote where Talos redacts stays here: the settings
	// carry it as !kept, and an apply takes it from the machine.
	if stripped, err = talosbase.Keep(base, stripped); err != nil {
		return "", reasonOf(err)
	}
	d, err := talosbase.Difference(base, stripped)
	if err != nil {
		return "", reasonOf(err)
	}
	if d.HoldsSecret {
		return "", linkclient.SettingsSecretInSettings
	}
	if d.Sets, err = intent.WithoutIdentityNulls(d.Sets); err != nil {
		return "", linkclient.SettingsUnreadable
	}
	text, err := talosbase.Text(d)
	if err != nil {
		return "", reasonOf(err)
	}
	judged, why := intent.CheckSettings(string(text), intent.TalosRedaction)
	switch why {
	case "":
	case intent.SettingsSecret:
		return "", linkclient.SettingsSecretInSettings
	case intent.SettingsIdentity:
		return "", linkclient.SettingsIdentity
	case intent.SettingsAgentDocument:
		// The machine holds a document of a name kept for the agent: it
		// is not taken into settings, and the import says so.
		return "", linkclient.SettingsAgentDocument
	default:
		return "", linkclient.SettingsUnreadable
	}
	if !renders(base, stripped, judged) {
		return "", linkclient.SettingsNotFixpoint
	}
	return judged, ""
}

// renders is rendersBack, a variable for the test that the check is made.
var renders = rendersBack

// rendersBack says whether a settings text, compiled and rendered on the
// base, is the machine (both without the owned fields, the machine with
// its kept values as the marker): what is sent must give the machine back.
func rendersBack(base, machine config.Provider, text string) bool {
	c, err := talosbase.Compile([]byte(text))
	if err != nil {
		return false
	}
	back, err := talosbase.Render(base, c)
	if err != nil {
		return false
	}
	diff, err := talosbase.Equal(back, machine)
	return err == nil && len(diff) == 0
}

// reasonOf is the closed-list word for a talosbase error; never its text.
func reasonOf(err error) string {
	if errors.Is(err, talosbase.ErrNotFixpoint) {
		return linkclient.SettingsNotFixpoint
	}
	return linkclient.SettingsUnreadable
}
