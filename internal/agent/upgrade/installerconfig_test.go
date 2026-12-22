package upgrade

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"
)

const kernelArgs = "    extraKernelArgs:\n      - quiet-value=20\n"

// conflicting is the worker's configuration of the tests with kernel
// arguments of its own beside the image's.
func conflicting() []byte {
	return []byte(strings.Replace(plainConfig("worker", `key: ""`), "    disk: /dev/sda\n", "    disk: /dev/sda\n    grubUseUKICmdline: true\n"+kernelArgs, 1))
}

// A machine whose configuration the target's installer refuses stops the
// request before any machine changes, wherever the machine stands in the
// order; on a platform whose installer does not ask, it does not.
func TestAConfigurationTheInstallerRefusesStopsTheUpgradeFirst(t *testing.T) {
	plain := plainConfig("worker", `key: ""`)
	for _, tc := range []struct {
		name string
		raw  string
		mode string
		to   string
		why  Reason
	}{
		{"kernel arguments beside the image's", string(conflicting()), "metal", target, ReasonKernelArgs},
		{"a mode the machine does not say", string(conflicting()), "", target, ReasonKernelArgs},
		{"to a patch of the minor before", string(conflicting()), "metal", "v1.13.14", ReasonKernelArgs},
		{"in a cloud, where the installer does not ask", string(conflicting()), "cloud", target, ""},
		{"the arguments alone", strings.Replace(string(conflicting()), "    grubUseUKICmdline: true\n", "", 1), "metal", target, ""},
		{"the image's alone", strings.Replace(string(conflicting()), kernelArgs, "", 1), "metal", target, ""},
		{"no disk to install to", strings.Replace(plain, "    disk: /dev/sda\n", "", 1), "metal", target, ReasonInstallerRefuses},
		// Passed: the plan goes on to the installer, which the fake registry has not.
		{"no disk, to a minor whose rules are not at hand", strings.Replace(plain, "    disk: /dev/sda\n", "", 1), "metal", "v1.13.14", ReasonNoInstaller},
		{"a document the version does not know", plain + "---\napiVersion: v1alpha1\nkind: NoSuchConfig\n", "metal", target, ReasonInstallerRefuses},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 2)
			c.m("10.0.1.11").raw, c.m("10.0.1.11").mode = []byte(tc.raw), tc.mode
			r := req()
			r.ToVersion = tc.to
			if tc.why != "" {
				refused(t, c, r, "10.0.0.10", EndRefused, tc.why)
				return
			}
			if rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{}); rep.End != "" || states(rep)["10.0.1.11"] != "done/" {
				t.Errorf("ended %q (%q): %v", rep.End, rep.Refused, states(rep))
			}
		})
	}
}

// A configuration that cannot be read refuses the request, and nothing of
// one is logged: neither its values nor what Talos says of them. A machine
// the request does not choose is not read.
func TestTheInstallersCheckReadsOnlyWhatItMust(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.1.11").configFails = true
	refused(t, c, req(), "10.0.0.10", EndRefused, ReasonConfigUnread)

	c = newCluster(1, 2)
	c.m("10.0.1.11").configFails = true
	r := req()
	r.Machines = []string{"10.0.0.10", "10.0.1.10"}
	if rep := engine(t, c, "10.0.0.10").Run(context.Background(), r, Control{}); rep.End != "" {
		t.Errorf("a machine not chosen: ended %q (%q)", rep.End, rep.Refused)
	}

	c = newCluster(1, 2)
	c.m("10.0.1.11").raw = conflicting()
	var log bytes.Buffer
	rep := engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.Log = slog.New(slog.NewTextHandler(&log, nil)) }).Run(context.Background(), req(), Control{})
	if rep.Refused != ReasonKernelArgs || stepOf(rep, "10.0.1.11").Reason != ReasonKernelArgs {
		t.Errorf("refused %q: %+v", rep.Refused, stepOf(rep, "10.0.1.11"))
	}
	for _, s := range []string{"quiet-value", "abcdef.0123456789abcdef", "can't be used together"} {
		if strings.Contains(log.String(), s) {
			t.Errorf("the log holds %q", s)
		}
	}

	c = newCluster(1, 1)
	rep = engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.OpenConfigs = nil }).Run(context.Background(), req(), Control{})
	if rep.End != EndRefused || rep.Refused != ReasonConfigUnread || len(c.writes) != 0 {
		t.Errorf("without a reader: %q (%q), wrote %v", rep.End, rep.Refused, c.writes)
	}
}
