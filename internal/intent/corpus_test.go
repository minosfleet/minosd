package intent

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestTheCorpusIsAccepted: real configuration without secrets is accepted
// whole: the output of talosctl gen config for each supported Talos line
// with what the hub refuses taken out, and the patches owners write for
// the kubelet, the control plane, sysctls, the network, the CNI, disk
// encryption and the documents of Talos 1.14. Each of these once refused an
// ordinary setting: authorization-mode, anonymous-auth: "false", a feature
// gate Authorize...=true, kernel.keys.maxkeys, a key slot, a key size, a
// keyless image rule, a comment with a link.
func TestTheCorpusIsAccepted(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("testdata", "corpus", "*.yaml"))
	if err != nil || len(files) < 12 {
		t.Fatalf("the corpus: %d files, %v", len(files), err)
	}
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			paths, refused := Check(string(b))
			if refused != nil {
				t.Errorf("refused:\n%s", strings.Join(parts(refused), "\n"))
			}
			if len(paths) == 0 {
				t.Error("no paths")
			}
		})
	}
}

// TestTheNameRuleStillRefuses: what the narrowed name rule must still
// refuse, beside the cases of TestRefusals and TestReviewProbes: a value
// that can be a credential under a name of a secret, also where a harmless
// value, a kernel parameter or a name of the machinery's own would pass.
func TestTheNameRuleStillRefuses(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"a password", "machine:\n  kubelet:\n    extraArgs:\n      password: hunter2\n", "4 machine.kubelet.extraArgs.password keyMaterial"},
		{"a client secret", "cluster:\n  apiServer:\n    extraArgs:\n      oidc-client-secret: abc\n", "4 cluster.apiServer.extraArgs.oidc-client-secret keyMaterial"},
		{"a word holding a secret word", "machine:\n  kubelet:\n    extraArgs:\n      dbpasswordfile: abc\n", "4 machine.kubelet.extraArgs.dbpasswordfile keyMaterial"},
		{"camel case", "machine:\n  nodeAnnotations:\n    example.com/apiKey: abc\n", "3 machine.nodeAnnotations.\"example.com/apiKey\" keyMaterial"},
		{"an upper-case environment name", "machine:\n  install:\n    extraKernelArgs: [AWS_SECRET_ACCESS_KEY=abc]\n", "3 machine.install.extraKernelArgs[0] keyMaterial"},
		{"a header name alone", "machine:\n  nodeAnnotations:\n    Authorization: abc\n", "3 machine.nodeAnnotations.Authorization keyMaterial"},
		{"a header name last", "machine:\n  nodeAnnotations:\n    proxy-authorization: abc\n", "3 machine.nodeAnnotations.proxy-authorization keyMaterial"},
		{"authentication last", "machine:\n  nodeAnnotations:\n    x-authentication: abc\n", "3 machine.nodeAnnotations.x-authentication keyMaterial"},
		{"a number", "machine:\n  kubelet:\n    extraArgs:\n      pin-key: \"1234\"\n", "4 machine.kubelet.extraArgs.pin-key keyMaterial"},
		{"a path in upper case", "machine:\n  kubelet:\n    extraArgs:\n      api-token: /Abc/Def\n", "4 machine.kubelet.extraArgs.api-token keyMaterial"},
		{"a path of one part", "machine:\n  kubelet:\n    extraArgs:\n      api-token: /hunter2\n", "4 machine.kubelet.extraArgs.api-token keyMaterial"},
		{"a relative path", "machine:\n  kubelet:\n    extraArgs:\n      api-token: abc/def\n", "4 machine.kubelet.extraArgs.api-token keyMaterial"},
		{"a boolean and more", "machine:\n  kubelet:\n    extraArgs:\n      api-token: true-abc\n", "4 machine.kubelet.extraArgs.api-token keyMaterial"},
		{"a NAME=value with a value", "machine:\n  install:\n    extraKernelArgs: [talos.token=abc]\n", "3 machine.install.extraKernelArgs[0] keyMaterial"},
		{"a NAME = value with spaces", "machine:\n  install:\n    extraKernelArgs: [\"password = hunter 2\"]\n", "3 machine.install.extraKernelArgs[0] keyMaterial"},
		{"a NAME = value with spaces and a harmless word first", "machine:\n  install:\n    extraKernelArgs: [\"password = true hunter2\"]\n", "3 machine.install.extraKernelArgs[0] keyMaterial"},
		{"a sysctl text", "machine:\n  sysctls:\n    kernel.keys.mytoken: abc\n", "3 machine.sysctls.\"kernel.keys.mytoken\" keyMaterial"},
		{"a number at a sysctl not named as one", "machine:\n  sysctls:\n    api-token: \"1234\"\n", "3 machine.sysctls.api-token keyMaterial"},
		{"a number named like a secret outside the kernel's", "machine:\n  nodeLabels:\n    kernel.keys.maxkeys: \"2000\"\n", "3 machine.nodeLabels.\"kernel.keys.maxkeys\" keyMaterial"},
		{"a 1.14 sysctl text", "apiVersion: v1alpha1\nkind: SysctlConfig\nparams:\n  kernel.keys.secret: abc\n", "4 params.\"kernel.keys.secret\" keyMaterial"},
		{"a static passphrase under the machinery's keys", "machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys:\n        - slot: 0\n          static:\n            passphrase: abc\n",
			"8 machine.systemDiskEncryption.state.keys[0].static.passphrase keyMaterial"},
		{"a commented password", "machine:\n  kubelet:\n    image: a # password: hunter2\n", "3  keyMaterial"},
		{"a commented flag with a value after a URL", "# see https://example.com token: abc\nmachine:\n  kubelet:\n    image: a\n", "1  keyMaterial"},
		{"a commented harmless value and more", "# api-token: true hunter2\nmachine:\n  kubelet:\n    image: a\n", "1  keyMaterial"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths, refused := Check(tc.text)
			if paths != nil {
				t.Errorf("accepted with paths %v", paths)
			}
			if got := strings.Join(parts(refused), "\n"); got != tc.want {
				t.Errorf("refused:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

// TestHarmlessValuesUnderSecretNames: the values that a setting named like
// a secret takes in real configuration, and that cannot be a credential by
// their form, pass at such a name, in a comment and as a NAME=value.
func TestHarmlessValuesUnderSecretNames(t *testing.T) {
	for _, v := range []string{"true", "\"false\"", "48h", "1m30s", "250ms", "/etc/kubernetes/auth.yaml", "/usr/local/lib/kubelet-plugins/"} {
		text := "machine:\n  kubelet:\n    extraArgs:\n      api-token: " + v + "\n"
		if _, refused := Check(text); refused != nil {
			t.Errorf("%s: refused %v", v, parts(refused))
		}
		text = "# api-token: " + v + "\nmachine:\n  kubelet:\n    image: a\n"
		if _, refused := Check(text); refused != nil {
			t.Errorf("%s in a comment: refused %v", v, parts(refused))
		}
		text = "machine:\n  install:\n    extraKernelArgs: [\"api-token=" + strings.Trim(v, "\"") + "\"]\n"
		if _, refused := Check(text); refused != nil {
			t.Errorf("%s as a NAME=value: refused %v", v, parts(refused))
		}
	}
}
