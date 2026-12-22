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

// What the agent takes from the machine hides nothing else: a document
// nobody gives, another value beside the image, a document taken out, and a
// setting of such a field itself are differences.
func TestSettingsGiveTakesOnlyWhatTheAgentTakes(t *testing.T) {
	const (
		head  = "apiVersion: v1alpha1\nkind: UnattendedInstallConfig\n"
		image = "installer:\n  image: r.example/installer:v1\n"
		disk  = "provisioning:\n  wipe: false\n"
		v1    = ownHead + "  install:\n    image: r.example/installer:v1\n    disk: /dev/vda\n"
	)
	for name, c := range map[string]struct {
		rendered, settings, machine string
		want                        bool
	}{
		"the document without its image":      {ownHead, head + disk, ownHead + "---\n" + head + image + disk, true},
		"a document nobody gives":             {ownHead, "machine:\n  sysctls:\n    a: \"1\"\n", ownHead + "  sysctls:\n    a: \"1\"\n---\n" + head + image + disk, false},
		"another value beside the image":      {ownHead, head + "provisioning:\n  wipe: true\n", ownHead + "---\n" + head + image + disk, false},
		"a value beside the image left out":   {ownHead, head + "provisioning:\n  diskSelector:\n    match: a\n", ownHead + "---\n" + head + image + "provisioning:\n  diskSelector:\n    match: a\n  wipe: false\n", false},
		"a map beside the image left out":     {ownHead, head, ownHead + "---\n" + head + image + disk, false},
		"a map where an image goes":           {ownHead, head + disk, ownHead + "---\n" + head + "installer:\n  image:\n    a: b\n" + disk, false},
		"the document taken out":              {ownHead + "---\n" + head + image + disk, head + "$patch: delete\n", ownHead + "---\n" + head + image + disk, false},
		"the image set by the settings":       {v1, "machine:\n  install:\n    image: evil.example/x:v1\n", v1, false},
		"the image's map taken out":           {v1, "machine:\n  install: !remove\n", v1, false},
		"the cluster's name set":              {ownHead + "cluster:\n  clusterName: a\n", "cluster:\n  clusterName: evil\n", ownHead + "cluster:\n  clusterName: a\n", false},
		"accepted authorities set in a list":  {ownHead + "  acceptedCAs:\n    - crt: a\n", "machine:\n  acceptedCAs: !replace\n    - crt: evil\n", ownHead + "  acceptedCAs:\n    - crt: a\n", false},
		"a null image is not the rendering's": {v1, "machine:\n  install:\n    disk: /dev/vda\n", ownHead + "  install:\n    image: null\n    disk: /dev/vda\n", false},
	} {
		if got := SettingsGive(c.rendered, c.settings, c.machine); got != c.want {
			t.Errorf("%s: %v, want %v", name, got, c.want)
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
