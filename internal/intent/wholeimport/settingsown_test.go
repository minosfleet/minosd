package wholeimport

import (
	"errors"
	"fmt"
	"strings"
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
		"a document with an image upgrades own": {
			ownHead, ownHead + "---\napiVersion: v1alpha1\nkind: UnattendedInstallConfig\ninstaller:\n  image: ghcr.io/siderolabs/installer:v1.14.5\nprovisioning:\n  diskSelector:\n    match: disk.dev_path == \"/dev/vda\"\n  wipe: false\n",
			"apiVersion: v1alpha1\nkind: UnattendedInstallConfig\nprovisioning:\n  diskSelector:\n    match: disk.dev_path == \"/dev/vda\"\n  wipe: false\n",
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

// A machine that differs in more than maxOwn places is refused by a name of
// its own, before anything is written; one at the bound is taken.
func TestSettingsOwnIsBounded(t *testing.T) {
	text := func(n int, value string) string {
		var b strings.Builder
		b.WriteString(ownHead + "  sysctls:\n")
		for i := range n {
			fmt.Fprintf(&b, "    k%d: %q\n", i, value)
		}
		return b.String()
	}
	if own, err := SettingsOwn(text(maxOwn, "1"), text(maxOwn, "2")); err != nil || strings.Count(own, "\n") != maxOwn+2 {
		t.Errorf("at the bound: %v, %d lines", err, strings.Count(own, "\n"))
	}
	if _, err := SettingsOwn(text(maxOwn+1, "1"), text(maxOwn+1, "2")); !errors.Is(err, ErrManyOwn) {
		t.Errorf("past the bound: %v", err)
	}
}

// A text that cannot be brought to what the machine holds is refused by the
// last look at the result, never given: a key that Talos's patcher reads as
// its own word.
func TestSettingsOwnGivesNothingItCannotStandBehind(t *testing.T) {
	for name, c := range map[string]struct{ rendered, machine string }{
		"$patch as a field":           {ownHead + "  $patch: delete\n", ownHead + "  $patch: x\n  a: 1\n"},
		"$patch in the machine's map": {ownHead + "  a: {b: 1}\n", ownHead + "  a: {$patch: delete}\n---\napiVersion: v1alpha1\nkind: X\n$patch: delete\n"},
	} {
		if own, err := SettingsOwn(c.rendered, c.machine); !errors.Is(err, ErrEdit) || own != "" {
			t.Errorf("%s: %v %q", name, err, own)
		}
	}
}
