package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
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
		if got := l.secretIn("c", "m", c.text); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}
