package compare

import (
	"errors"
	"strings"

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
			sizes = append(sizes, linkclient.ContractSize{Contract: contractName(c), Lines: n, Secret: ch.Secret[c.String()]})
		}
	}
	var use *config.VersionContract
	switch {
	case contract != "":
		for _, c := range talosbase.Contracts() {
			if contractName(c) == contract {
				use = c
			}
		}
		switch {
		case use == nil:
			refuse(linkclient.SettingsUnknownContract)
			return
		case ch.Secret[use.String()]:
			refuse(linkclient.SettingsSecretInSettings)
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
	for i := range out {
		if out[i].Reason != "" {
			continue
		}
		text, why := machineSettings(live[i], out[i].Role, bundle, use)
		if why != "" {
			out[i].SettingsReason = why
			continue
		}
		out[i].Settings, out[i].Contract, out[i].Contracts = text, contractName(use), sizes
	}
}

// machineSettings is one machine's settings text, or the reason there is
// none.
func machineSettings(live config.Provider, role string, bundle *secrets.Bundle, use *config.VersionContract) (string, string) {
	if live == nil {
		return "", linkclient.SettingsUnreadable
	}
	r := machine.TypeWorker
	if role == "controlplane" {
		r = machine.TypeControlPlane
	}
	in, err := talosbase.InputsOf(live, use)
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
	d, err := talosbase.Difference(base, stripped)
	if err != nil {
		return "", reasonOf(err)
	}
	if d.HoldsSecret {
		return "", linkclient.SettingsSecretInSettings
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
	default:
		return "", linkclient.SettingsUnreadable
	}
	// What is sent must give the machine back: the text, compiled and
	// rendered on the base, is the machine without the owned fields.
	c, err := talosbase.Compile([]byte(judged))
	if err != nil {
		return "", reasonOf(err)
	}
	back, err := talosbase.Render(base, c)
	if err != nil {
		return "", reasonOf(err)
	}
	if diff, err := talosbase.Equal(back, stripped); err != nil || len(diff) > 0 {
		return "", linkclient.SettingsNotFixpoint
	}
	return judged, ""
}

// contractName is a contract as the link names it: "1.14", without the
// machinery's "v".
func contractName(c *config.VersionContract) string { return strings.TrimPrefix(c.String(), "v") }

// reasonOf is the closed-list word for a talosbase error; never its text.
func reasonOf(err error) string {
	if errors.Is(err, talosbase.ErrNotFixpoint) {
		return linkclient.SettingsNotFixpoint
	}
	return linkclient.SettingsUnreadable
}
