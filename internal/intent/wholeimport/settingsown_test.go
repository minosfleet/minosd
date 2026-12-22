package wholeimport

import (
	"testing"

	"github.com/minosfleet/minosd/internal/intent"
)

const ownHead = "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n"

// What a machine holds otherwise than it is rendered, as its own part: each
// kind of difference once.
func TestSettingsOwn(t *testing.T) {
	for name, c := range map[string]struct{ rendered, machine, want string }{
		"the same": {ownHead + "  sysctls:\n    a: \"1\"\n", ownHead + "  sysctls:\n    a: \"1\"\n", ""},
		"another value, one more and one less": {
			ownHead + "  sysctls:\n    a: \"1\"\n    gone: \"1\"\n", ownHead + "  sysctls:\n    a: \"2\"\n    more: \"1\"\n",
			"machine:\n  sysctls:\n    a: \"2\"\n    gone: !remove\n    more: \"1\"\n",
		},
		"a list, whole": {
			ownHead + "  network:\n    nameservers:\n      - 1.1.1.1\n", ownHead + "  network:\n    nameservers:\n      - 9.9.9.9\n",
			"machine:\n  network:\n    nameservers: !replace\n      - 9.9.9.9\n",
		},
		"a value that stays on the machine": {
			ownHead, ownHead + "  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n",
			"machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n",
		},
		"a document more and a document less": {
			ownHead + "---\napiVersion: v1alpha1\nkind: WatchdogTimerConfig\ndevice: /dev/watchdog0\n",
			ownHead + "---\napiVersion: v1alpha1\nkind: HostnameConfig\nhostname: w-9\n",
			"apiVersion: v1alpha1\nkind: WatchdogTimerConfig\n$patch: delete\n---\napiVersion: v1alpha1\nkind: HostnameConfig\nhostname: w-9\n",
		},
	} {
		got, err := SettingsOwn(c.rendered, c.machine)
		if err != nil || got != c.want {
			t.Errorf("%s: %v\n%s\nwant\n%s", name, err, got, c.want)
		}
		if got == "" {
			continue
		}
		if _, why := intent.CheckSettings(got, intent.TalosRedaction); why != "" {
			t.Errorf("%s: a save would refuse it: %s", name, why)
		}
	}
}
