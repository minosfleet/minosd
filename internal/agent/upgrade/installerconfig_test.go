package upgrade

import (
	"bytes"
	"context"
	"log/slog"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/gendata"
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
	noDisk := strings.Replace(plain, "    disk: /dev/sda\n", "", 1)
	unknown := plain + "---\napiVersion: v1alpha1\nkind: NoSuchConfig\n"
	if gendata.VersionTag == target {
		t.Fatalf("the tests' target is the library's own %s: another patch is wanted", target)
	}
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
		{"no disk to install to", noDisk, "metal", gendata.VersionTag, ReasonInstallerRefuses},
		// Passed: the plan goes on to the installer, which the fake registry
		// has of the target alone. Talos changes its rules between patches.
		{"no disk, in a cloud", noDisk, "cloud", gendata.VersionTag, ReasonNoInstaller},
		{"no disk, to another patch of the library's minor", noDisk, "metal", target, ""},
		{"no disk, to another minor", noDisk, "metal", "v1.13.14", ReasonNoInstaller},
		{"a document the version does not know", unknown, "metal", gendata.VersionTag, ReasonInstallerRefuses},
		{"a document this agent does not know", unknown, "metal", target, ReasonConfigUnread},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var edit []func(*Config)
			if tc.to == gendata.VersionTag {
				// The library's own release is of a line not supported
				// yet: the full check is held here as it will run when
				// the line opens, by the agent Talos runs (one in a
				// Deployment never goes to that line).
				openEveryLine(t)
				edit = append(edit, containerForm)
			}
			c := newCluster(3, 2)
			c.m("10.0.1.11").raw, c.m("10.0.1.11").mode = []byte(tc.raw), tc.mode
			r := req()
			r.ToVersion = tc.to
			if tc.why != "" {
				refused(t, c, r, "10.0.0.10", EndRefused, tc.why, edit...)
				return
			}
			if rep := engine(t, c, "10.0.0.10", edit...).Run(context.Background(), r, Control{}); rep.End != "" || states(rep)["10.0.1.11"] != "done/" {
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

	// Talos's own errors quote what the owner wrote: here a file's name.
	c = newCluster(1, 2)
	c.m("10.0.1.11").raw = []byte(plainConfig("worker", `key: ""`) + "---\napiVersion: v1alpha1\nkind: EtcFileConfig\nname: ../quoted-name\ncontents: a\n")
	cfg, err := configloader.NewFromBytes(c.m("10.0.1.11").raw)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := cfg.ValidateAsClient(talosMode("metal")); err == nil || !strings.Contains(err.Error(), "quoted-name") {
		t.Fatalf("Talos does not quote the name: %v", err)
	}
	log.Reset()
	openEveryLine(t) // the library's release, of a line not supported yet
	r = req()
	r.ToVersion = gendata.VersionTag
	// Asked of the agent Talos runs: one in a Deployment never goes there.
	rep = engine(t, c, "10.0.0.10", containerForm, func(cfg *Config) { cfg.Log = slog.New(slog.NewTextHandler(&log, nil)) }).Run(context.Background(), r, Control{})
	if rep.Refused != ReasonInstallerRefuses || strings.Contains(log.String(), "quoted-name") {
		t.Errorf("refused %q, the log: %s", rep.Refused, log.String())
	}

	c = newCluster(1, 1)
	rep = engine(t, c, "10.0.0.10", func(cfg *Config) { cfg.OpenConfigs = nil }).Run(context.Background(), req(), Control{})
	if rep.End != EndRefused || rep.Refused != ReasonConfigUnread || len(c.writes) != 0 {
		t.Errorf("without a reader: %q (%q), wrote %v", rep.End, rep.Refused, c.writes)
	}
}

// The read of how a machine runs may miss: it is read again, as its
// configuration is, and a machine that does not answer refuses the request.
func TestTheInstallersCheckReadsTheModeAgain(t *testing.T) {
	c := newCluster(1, 1)
	c.m("10.0.1.10").raw, c.m("10.0.1.10").mode = conflicting(), "cloud"
	c.m("10.0.1.10").versionsAt, c.m("10.0.1.10").noVersion = 1, 1
	if rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{}); rep.End != "" || c.m("10.0.1.10").noVersion != 0 {
		t.Errorf("one missed read: ended %q (%q), %d left", rep.End, rep.Refused, c.m("10.0.1.10").noVersion)
	}
	c = newCluster(1, 1)
	c.m("10.0.1.10").versionsAt, c.m("10.0.1.10").noVersion = 1, 1<<20
	refused(t, c, req(), "10.0.0.10", EndRefused, ReasonUnreachable)
}

// openEveryLine lets the plan take a target of a line not supported yet, as
// it will when the line opens.
func openEveryLine(t *testing.T) {
	t.Helper()
	was := beyondNewest
	beyondNewest = func(string) bool { return false }
	t.Cleanup(func() { beyondNewest = was })
}
