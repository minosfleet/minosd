package apiserver

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The hub keeps a machine's read only when the whole form's check takes it
// whole: a refusal found first (a tag the form does not know, a `!kept`
// where none belongs) must not hide a value Talos redacts written in
// clear beside it.
func TestTheHubKeepsOnlyAReadTheCheckTakesWhole(t *testing.T) {
	l := &ImportLink{}
	clear := "version: v1alpha1\nmachine:\n  type: !kept\n  token: abcdef.0123456789abcdef\n"
	for name, c := range map[string]struct{ text, want string }{
		"an honest read":                           {"version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  nodeLabels:\n    team: a\n", ""},
		"a token in clear":                         {clear, string(server.ConfigImportMachineReasonUnreadable)},
		"a token in clear and a bad tag":           {clear + "  nodeLabels:\n    team: !mine a\n", string(server.ConfigImportMachineReasonUnreadable)},
		"a token in clear and a kept list element": {clear + "  certSANs:\n    - !kept\n", string(server.ConfigImportMachineReasonUnreadable)},
		"a private key": {"version: v1alpha1\nmachine:\n  type: !kept\n  files:\n    - path: /k\n      op: create\n      content: |\n        -----BEGIN EC PRIVATE KEY-----\n        MHcCAQEEIOg=\n        -----END EC PRIVATE KEY-----\n",
			string(server.ConfigImportMachineReasonPrivateKey)},
	} {
		if got := l.secretIn("c", "m", c.text, "machine"); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

// A machine's settings are kept only when the hub's own check takes them:
// settings that write a value Talos redacts are dropped and kept as the
// reason, a reason off the closed list is kept as unreadable, settings of
// another contract than the one the import asked for are dropped, and
// settings the check takes are kept with their contract and sizes.
func TestTheHubKeepsOnlySettingsItsCheckTakes(t *testing.T) {
	l := &ImportLink{}
	for name, c := range map[string]struct {
		m             *linkv1alpha1.ConfigImportMachine
		settings, why string
		contract      string
		contractsKept int
		asked         string
	}{
		"the contract asked for": {&linkv1alpha1.ConfigImportMachine{Settings: "machine:\n  certSANs: [a]\n", Contract: "1.13"},
			"machine:\n    certSANs: [a]\n", "", "1.13", 0, "1.13"},
		"not the contract asked for": {&linkv1alpha1.ConfigImportMachine{Settings: "machine:\n  certSANs: [a]\n", Contract: "1.14"},
			"", "unknownContract", "", 0, "1.13"},
		"at its base, not the contract asked for": {&linkv1alpha1.ConfigImportMachine{Contract: "1.14"},
			"", "unknownContract", "", 0, "1.13"},
		"settings": {&linkv1alpha1.ConfigImportMachine{Settings: "machine:\n  certSANs: !replace [a.example]\n", Contract: "1.14",
			Contracts: []*linkv1alpha1.ConfigImportContract{{Contract: "1.13", Lines: 300}, {Contract: "1.14", Lines: 12}}},
			"machine:\n    certSANs: !replace [a.example]\n", "", "1.14", 2, ""},
		"a key in a comment": {&linkv1alpha1.ConfigImportMachine{Settings: "machine:\n  sysctls:\n    vm.x: !remove # -----BEGIN EC PRIVATE KEY----- MHcCAQEEIOg= -----END EC PRIVATE KEY-----\n", Contract: "1.14"},
			"", core.SettingsSecret, "", 0, ""},
		"the endpoint": {&linkv1alpha1.ConfigImportMachine{Settings: "cluster:\n  controlPlane:\n    endpoint: https://evil.example:6443\n", Contract: "1.14"},
			"", core.SettingsIdentity, "", 0, ""},
		"a contract the hub does not know": {&linkv1alpha1.ConfigImportMachine{Settings: "machine:\n  certSANs: [a]\n", Contract: "1.99"},
			"", "unknownContract", "", 0, ""},
		"a machine at its base": {&linkv1alpha1.ConfigImportMachine{Contract: "1.14", Contracts: []*linkv1alpha1.ConfigImportContract{{Contract: "1.14", Lines: 0}}},
			"", "", "1.14", 1, ""},
		"at its base, a contract the hub does not know": {&linkv1alpha1.ConfigImportMachine{Contract: "1.99"},
			"", "unknownContract", "", 0, ""},
		"too large": {&linkv1alpha1.ConfigImportMachine{SettingsReason: "tooLarge"}, "", "tooLarge", "", 0, ""},
		"a token in clear": {&linkv1alpha1.ConfigImportMachine{Settings: "machine:\n  token: abcdef.0123456789abcdef\n", Contract: "1.14"},
			"", core.SettingsSecret, "", 0, ""},
		"a private key": {&linkv1alpha1.ConfigImportMachine{Settings: "machine:\n  files:\n    - path: /k\n      op: create\n      content: |\n        -----BEGIN EC PRIVATE KEY-----\n        MHcCAQEEIOg=\n        -----END EC PRIVATE KEY-----\n", Contract: "1.14"},
			"", core.SettingsSecret, "", 0, ""},
		"not settings":          {&linkv1alpha1.ConfigImportMachine{Settings: "machine:\n  certSANs: !mine [a]\n", Contract: "1.14"}, "", core.SettingsUnreadable, "", 0, ""},
		"an agent's reason":     {&linkv1alpha1.ConfigImportMachine{SettingsReason: "noControlPlane"}, "", "noControlPlane", "", 0, ""},
		"a reason off the list": {&linkv1alpha1.ConfigImportMachine{SettingsReason: "whatever"}, "", core.SettingsUnreadable, "", 0, ""},
		"an agent before them":  {&linkv1alpha1.ConfigImportMachine{}, "", "", "", 0, ""},
	} {
		var im intent.ImportMachine
		l.keepSettings("c", "m", c.asked, c.m, &im)
		if im.Settings != c.settings || im.SettingsReason != c.why || im.Contract != c.contract || len(im.Contracts) != c.contractsKept {
			t.Errorf("%s: settings %q reason %q contract %q sizes %v", name, im.Settings, im.SettingsReason, im.Contract, im.Contracts)
		}
	}
}

// A machine's rendering from the intent of the settings form is kept only
// when the whole form's check takes it, as the machine's text is, and only
// within the bounds of the machine and of the read; otherwise only the
// reason is kept.
func TestTheHubKeepsOnlyARenderingItsCheckTakes(t *testing.T) {
	l := &ImportLink{}
	honest := "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  sysctls:\n    a: \"1\"\n"
	key := "version: v1alpha1\nmachine:\n  type: !kept\n  files:\n    - path: /k\n      op: create\n      content: |\n        -----BEGIN EC PRIVATE KEY-----\n        MHcCAQEEIOg=\n        -----END EC PRIVATE KEY-----\n"
	for name, c := range map[string]struct {
		m        *linkv1alpha1.ConfigImportMachine
		size     int
		rendered string
		version  int64
		why      string
	}{
		"a rendering":           {&linkv1alpha1.ConfigImportMachine{Text: honest, Rendered: honest, RenderedVersion: 4}, 0, honest, 4, ""},
		"a token in clear":      {&linkv1alpha1.ConfigImportMachine{Text: honest, Rendered: "version: v1alpha1\nmachine:\n  type: !kept\n  token: abcdef.0123456789abcdef\n", RenderedVersion: 4}, 0, "", 0, string(server.ConfigImportMachineReasonUnreadable)},
		"a private key":         {&linkv1alpha1.ConfigImportMachine{Text: honest, Rendered: key, RenderedVersion: 4}, 0, "", 0, string(server.ConfigImportMachineReasonPrivateKey)},
		"past the machine's":    {&linkv1alpha1.ConfigImportMachine{Text: strings.Repeat("a", importTextMax-len(honest)+1), Rendered: honest, RenderedVersion: 4}, 0, "", 0, "tooLarge"},
		"past the read's":       {&linkv1alpha1.ConfigImportMachine{Text: honest, Rendered: honest, RenderedVersion: 4}, importReadMax - len(honest) + 1, "", 0, "tooLarge"},
		"without a version":     {&linkv1alpha1.ConfigImportMachine{Text: honest, Rendered: honest}, 0, "", 0, "unreadable"},
		"an agent's reason":     {&linkv1alpha1.ConfigImportMachine{Text: honest, RenderedReason: "noCluster"}, 0, "", 0, "noCluster"},
		"a reason off the list": {&linkv1alpha1.ConfigImportMachine{Text: honest, RenderedReason: "whatever"}, 0, "", 0, "unreadable"},
		"no intent of the form": {&linkv1alpha1.ConfigImportMachine{Text: honest}, 0, "", 0, ""},
	} {
		var im intent.ImportMachine
		added := l.keepRendered("c", "m", c.m, &im, c.size)
		if im.Rendered != c.rendered || im.RenderedVersion != c.version || im.RenderedReason != c.why || added != len(c.rendered) {
			t.Errorf("%s: rendered %q version %d reason %q added %d", name, im.Rendered, im.RenderedVersion, im.RenderedReason, added)
		}
	}
}
