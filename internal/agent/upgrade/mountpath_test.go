package upgrade

import (
	"testing"
)

// extensionWith is the worker's configuration of the tests with an
// extension service's configuration of these mount paths.
func extensionWith(name string, paths ...string) []byte {
	doc := "---\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: " + name + "\nconfigFiles:\n"
	for _, p := range paths {
		doc += "  - content: a\n    mountPath: " + p + "\n"
	}
	return []byte(plainConfig("worker", `key: ""`) + doc)
}

// Talos 1.15 takes an extension service's configuration file only at an
// absolute, clean mount path that is not "/", once, and not under another
// one of the same service, and only of a service name of its form
// (extensions.ServiceConfigV1Alpha1.Validate in v1.15.0; 1.14 asked only
// that the path be set). A machine of 1.14 may hold what 1.15 refuses: the
// installer of every 1.15 patch is held to the rule, while that of a 1.14
// patch is not.
func TestTheMountPathRuleIsAskedOfEvery115Patch(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  []byte
		want Reason
	}{
		{"an absolute path", extensionWith("svc", "/etc/svc/a.conf"), ""},
		{"two paths side by side", extensionWith("svc", "/etc/svc/a.conf", "/etc/svc/b.conf"), ""},
		{"a relative path", extensionWith("svc", "etc/svc/a.conf"), ReasonInstallerRefuses},
		{"a path not clean", extensionWith("svc", "/etc/svc/../a.conf"), ReasonInstallerRefuses},
		{"a path ending in a slash", extensionWith("svc", "/etc/svc/"), ReasonInstallerRefuses},
		{"the root", extensionWith("svc", "/"), ReasonInstallerRefuses},
		{"the same path twice", extensionWith("svc", "/etc/a.conf", "/etc/a.conf"), ReasonInstallerRefuses},
		{"a path under another", extensionWith("svc", "/etc/a", "/etc/a/b.conf"), ReasonInstallerRefuses},
		{"a name not of the form", extensionWith("Svc_1", "/etc/a.conf"), ReasonInstallerRefuses},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, to := range []string{"v1.15.1", "v1.15.20", "v1.15.0-beta.0"} {
				if why, checked := installerRefuses(tc.raw, talosMode("metal"), to); why != tc.want || checked {
					t.Errorf("to %s: %q (full check %v), want %q of the rule alone", to, why, checked, tc.want)
				}
			}
			// 1.14 asks only that a path be set.
			if why, _ := installerRefuses(tc.raw, talosMode("metal"), target); why != "" {
				t.Errorf("to %s: %q, want none", target, why)
			}
		})
	}
}
