package intent

import (
	"encoding/base64"
	"fmt"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// part is a refused part as a test writes it: "line path reason".
func parts(refused []Part) []string {
	var out []string
	for _, p := range refused {
		path := ""
		if p.Path != nil {
			path = *p.Path
		}
		out = append(out, fmt.Sprintf("%d %s %s", p.Line, path, p.Reason))
	}
	return out
}

// pem is the start of a PEM block, written apart so that no scanner of this
// repository takes the test for a key.
const pem = "-----BEGIN " + "EC PRIVATE KEY-----"

// TestRefusals: each reason of the contract is given for the part of the
// text that has it, with its line and path, and never with a value.
func TestRefusals(t *testing.T) {
	cases := []struct {
		name, text string
		want       []string
	}{
		{"empty", "# only a comment\n", []string{"1  empty"}},
		{"empty documents", "---\n---\n", []string{"1  empty"}},
		{"not yaml", "machine:\n  sysctls: [a\n", []string{"1  notYaml"}},
		{"json6902", "- op: add\n  path: /machine/sysctls\n  value: {}\n", []string{"1  json6902"}},
		{"a scalar document", "just words\n", []string{"1  notConfigDocument"}},
		{"unknown field", "machine:\n  noSuchField: 1\n", []string{"1  notConfigDocument"}},
		{"unknown kind", "apiVersion: v1alpha1\nkind: NoSuchConfig\nfoo: bar\n", []string{"1  notConfigDocument"}},
		{"duplicate document", "machine:\n  sysctls: {a: \"1\"}\n---\nmachine:\n  sysctls: {b: \"1\"}\n", []string{"4  duplicateDocument"}},
		{"duplicate named document", "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels: {a: b}\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels: {c: d}\n",
			[]string{"5  duplicateDocument"}},
		{"patch delete", "machine:\n  network:\n    $patch: delete\n", []string{"3 machine.network.$patch patchDirective"}},
		{"other directive", "machine:\n  $retainKeys: [a]\n", []string{"2 machine.$retainKeys patchDirective"}},
		{"unknown dollar key", "machine:\n  $what: x\n", []string{"2 machine patchDirective"}},
		{"pem value", "machine:\n  kubelet:\n    image: \"" + pem + "\"\n", []string{"3  keyMaterial"}},
		{"base64 pem value", "machine:\n  kubelet:\n    image: LS0tLS1CRUdJTiBGT08=\n", []string{"3  keyMaterial"}},
		{"pem as a map key", "machine:\n  nodeLabels:\n    \"" + pem + "\": x\n", []string{"3  keyMaterial"}},
		{"secret-named text", "machine:\n  kubelet:\n    extraArgs:\n      api-token: abc\n", []string{"4 machine.kubelet.extraArgs.api-token keyMaterial"}},
		{"secret-named number", "machine:\n  kubelet:\n    extraArgs:\n      api-token: 12345\n", []string{"4 machine.kubelet.extraArgs.api-token keyMaterial"}},
		{"secret word inside a name", "machine:\n  kubelet:\n    extraArgs:\n      tokenfile-path: abc\n", []string{"4 machine.kubelet.extraArgs.tokenfile-path keyMaterial"}},
		{"secret name with spaces", "machine:\n  nodeLabels:\n    \" api-secret \": abc\n", []string{"3 machine.nodeLabels keyMaterial"}},
		{"NAME=value by its name", "machine:\n  install:\n    extraKernelArgs: [talos.auth=abc]\n", []string{"3 machine.install.extraKernelArgs[0] keyMaterial"}},
		{"binary scalar", "machine:\n  kubelet:\n    image: !!binary aGVsbG8=\n", []string{"3 machine.kubelet.image keyMaterial"}},
		{"redacted v1alpha1 field", "cluster:\n  clusterName: x\n  secret: c2VjcmV0\n", []string{"3 cluster.secret keyMaterial"}},
		{"a URL whose query names a secret", "apiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: https://hub.example:8099?jointoken=abc\n",
			[]string{"3 apiUrl keyMaterial"}},
		{"alias", "machine:\n  sysctls: &s {a: \"1\"}\n", []string{"2 machine notYaml"}},
		{"duplicate key", "machine:\n  sysctls: {a: \"1\"}\n  sysctls: {b: \"1\"}\n", []string{"3 machine notYaml"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths, refused := Check(tc.text)
			if paths != nil {
				t.Errorf("paths %v given for a refused text", paths)
			}
			if got := strings.Join(parts(refused), "\n"); got != strings.Join(tc.want, "\n") {
				t.Errorf("refused:\n%s\nwant:\n%s", got, strings.Join(tc.want, "\n"))
			}
		})
	}
}

// TestNoValueInARefusal: nothing of a refused value is in a refusal, for
// every kind of refusal of TestRefusals' texts.
func TestNoValueInARefusal(t *testing.T) {
	for _, text := range []string{
		"cluster:\n  secret: c2VjcmV0\n",
		"machine:\n  kubelet:\n    extraArgs:\n      api-token: abcdefgh\n",
		"machine:\n  sysctls: [abcdefgh\n",
		"machine:\n  noSuchField: abcdefgh\n",
	} {
		_, refused := Check(text)
		if len(refused) == 0 {
			t.Fatalf("%q was not refused", text)
		}
		for _, p := range parts(refused) {
			for _, value := range []string{"c2VjcmV0", "abcdefgh", "BEGIN"} {
				if strings.Contains(p, value) {
					t.Errorf("a refusal of %q holds a value: %s", text, p)
				}
			}
		}
	}
}

// TestPaths: an accepted text gives its leaves in the order of the text, a
// list as one path, a dotted name in quotes, the identity of a document left
// out.
// TestATabIsAccepted: a tab is plain text, not a control character the
// scan refuses.
func TestATabIsAccepted(t *testing.T) {
	if _, refused := Check("machine:\n  sysctls: {a: \"1\"}\t# tab\n"); refused != nil {
		t.Errorf("refused: %v", parts(refused))
	}
}

func TestPaths(t *testing.T) {
	text := `machine:
  sysctls:
    net.ipv4.ip_forward: "1"
  certSANs: [a.example, b.example]
  kubelet:
    extraArgs:
      max-pods: "200"
---
apiVersion: v1alpha1
kind: KubeletConfig
extraArgs:
  rotate-server-certificates: "true"
---
apiVersion: v1alpha1
kind: StaticHostConfig
name: 10.5.0.2
hostnames: [a.example]
`
	paths, refused := Check(text)
	if refused != nil {
		t.Fatalf("refused: %v", parts(refused))
	}
	var got []string
	for _, p := range paths {
		got = append(got, p.Document+" "+p.Path)
	}
	want := []string{
		`v1alpha1 machine.sysctls."net.ipv4.ip_forward"`,
		`v1alpha1 machine.certSANs`,
		`v1alpha1 machine.kubelet.extraArgs.max-pods`,
		`KubeletConfig extraArgs.rotate-server-certificates`,
		`StaticHostConfig/10.5.0.2 hostnames`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("paths:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// TestTooManyPaths: a text that names more paths than a report holds is
// refused.
func TestTooManyPaths(t *testing.T) {
	var b strings.Builder
	b.WriteString("machine:\n  sysctls:\n")
	for i := range MaxPaths + 1 {
		fmt.Fprintf(&b, "    k%d: \"1\"\n", i)
	}
	if _, refused := Check(b.String()); len(refused) != 1 || refused[0].Reason != "limit" {
		t.Errorf("refused: %v", parts(refused))
	}
}

// TestKeyMaterialAnywhereInTheText: the whole text is scanned before it is
// parsed, comments and what follows "..." included, and a PEM block's base64
// in every alignment and across lines.
func TestKeyMaterialAnywhereInTheText(t *testing.T) {
	b64 := func(prefix string) string {
		// The middle of the base64 of prefix+pem, cut where it no longer
		// depends on the prefix: written here, not taken from the code.
		e := base64.StdEncoding.EncodeToString([]byte(prefix + pem))
		k := len(prefix)
		return e[(8*k+5)/6 : 20]
	}
	body := "machine:\n  sysctls: {a: \"1\"}\n"
	cases := []struct{ name, text, want string }{
		{"a comment", "# " + pem + "\n" + body, "1  keyMaterial"},
		{"after the end of the documents", body + "...\n" + pem + "\n", "4  keyMaterial"},
		{"base64 in a trailing comment", "machine:\n  sysctls: {a: \"1\"} # " + base64.StdEncoding.EncodeToString([]byte(pem)) + "\n", "2  keyMaterial"},
		{"base64, second alignment", "# " + b64("x") + "\n" + body, "1  keyMaterial"},
		{"base64, third alignment", "# " + b64("xy") + "\n" + body, "1  keyMaterial"},
		{"base64, first alignment, inside", "# " + b64("xyz") + "\n" + body, "1  keyMaterial"},
		{"base64 across lines", "machine:\n  kubelet:\n    image: >\n      LS0tLS1C\n      RUdJTiBF\n", "4  keyMaterial"},
		{"a commented bootstrap token", "# token: abcdef.0123456789abcdef\n" + body, "1  keyMaterial"},
		{"a URL with user information in a comment", "# https://user:pass@proxy.example\n" + body, "1  keyMaterial"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, refused := Check(tc.text)
			if got := strings.Join(parts(refused), "|"); got != tc.want {
				t.Errorf("refused %q, want %q", got, tc.want)
			}
		})
	}
}

// TestEverySecretFieldIsRefused: each entry of secretFields and
// secretDocuments is refused whatever it holds.
func TestEverySecretFieldIsRefused(t *testing.T) {
	for kind, fields := range secretFields {
		for _, f := range fields {
			var b strings.Builder
			if kind != "v1alpha1" {
				b.WriteString("apiVersion: v1alpha1\nkind: " + kind + "\nname: probe\n")
			}
			for i, name := range f {
				if name == "*" {
					name = "r.example"
				}
				b.WriteString(strings.Repeat("  ", i) + `"` + name + `":` + "\n")
			}
			b.WriteString(strings.Repeat("  ", len(f)) + "plain: harmless\n")
			_, refused := Check(b.String())
			if len(refused) != 1 || refused[0].Reason != ReasonSecretField {
				t.Errorf("%s %v: refused %v", kind, f, parts(refused))
			}
		}
	}
	for kind := range secretDocuments {
		_, refused := Check("apiVersion: v1alpha1\nkind: " + kind + "\nname: r.example\n")
		if got := strings.Join(parts(refused), "|"); got != "1  secretField" {
			t.Errorf("document %s: refused %q", kind, got)
		}
	}
}

// TestReviewProbes are the secrets in free-form fields that a review put
// into an intent and the hub took; each is refused now.
func TestReviewProbes(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"a file with a password", "machine:\n  files:\n    - content: password=hunter2\n      path: /var/x\n      op: create\n", "2 machine.files secretField"},
		{"an extension's environment", "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: tailscale\nenvironment: [TS_AUTHKEY=tskey-abc]\n", "4 environment secretField"},
		{"a proxy with a password", "machine:\n  env:\n    HTTPS_PROXY: http://u:p@proxy.example\n", "3  keyMaterial"},
		{"a manifest header", "cluster:\n  extraManifestHeaders:\n    Authorization: Bearer abc\n", "2 cluster.extraManifestHeaders secretField"},
		{"an inline Secret", "cluster:\n  inlineManifests:\n    - name: s\n      contents: \"kind: Secret\\nstringData: {a: b}\"\n", "2 cluster.inlineManifests secretField"},
		{"a static pod's env", "machine:\n  pods:\n    - kind: Pod\n      spec: {containers: [{env: [{name: X, value: y}]}]}\n", "2 machine.pods secretField"},
		{"an encryption configuration in a file", "machine:\n  files:\n    - content: \"kind: EncryptionConfiguration\"\n      path: /var/e\n      op: create\n", "2 machine.files secretField"},
		{"a kernel argument URL with credentials", "machine:\n  install:\n    extraKernelArgs: [talos.config=https://u:p@cfg.example/x]\n", "3  keyMaterial"},
		{"an environment with a secret value", "machine:\n  env:\n    SECRET_VALUE: abc\n    DB_PASS: def\n", "2 machine.env secretField"},
		{"1.14: EnvironmentConfig", "apiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n  DB_PASS: hunter2\n", "1  secretField"},
		{"1.14: EtcFileConfig", "apiVersion: v1alpha1\nkind: EtcFileConfig\nname: app.conf\ncontents: x\n", "4 contents secretField"},
		{"1.14: CRICustomizationConfig", "apiVersion: v1alpha1\nkind: CRICustomizationConfig\ncontent: x\n", "3 content secretField"},
		{"1.14: ContainerConfig", "apiVersion: v1alpha1\nkind: ContainerConfig\nname: c\nenvironment: [DB_PASS=x]\n", "4 environment secretField"},
		{"the API server's env", "cluster:\n  apiServer:\n    env:\n      X: y\n", "3 cluster.apiServer.env secretField"},
		{"the controller manager's env", "cluster:\n  controllerManager:\n    env:\n      X: y\n", "3 cluster.controllerManager.env secretField"},
		{"the scheduler's env", "cluster:\n  scheduler:\n    env:\n      X: y\n", "3 cluster.scheduler.env secretField"},
		{"a credential provider's env", "machine:\n  kubelet:\n    credentialProviderConfig:\n      providers: [{name: p, env: [{name: X, value: y}]}]\n", "3 machine.kubelet.credentialProviderConfig secretField"},
		{"a commented-out secret field", "machine:\n  sysctls: {a: \"1\"}\n# secretboxEncryptionSecret: abc\n", "3  keyMaterial"},
		{"a commented-out private key", "machine:\n  sysctls: {a: \"1\"}\n#   privateKey: abc\n", "3  keyMaterial"},
		{"a commented-out password", "machine:\n  sysctls: {a: \"1\"} # password: hunter2\n", "2  keyMaterial"},
		{"a quote in a URL's password", "machine:\n  kubelet:\n    image: \"https://user:pa'ss@mirror.example/k\"\n", "3  keyMaterial"},
		{"a secret-named ancestor", "machine:\n  registries:\n    mirrors:\n      credentials.example:\n        endpoints: [\"https://m.example\"]\n", `5 machine.registries.mirrors."credentials.example".endpoints[0] keyMaterial`},
		{"a token-named ancestor", "machine:\n  registries:\n    mirrors:\n      statictoken.example:\n        endpoints: [\"https://m.example\"]\n", `5 machine.registries.mirrors."statictoken.example".endpoints[0] keyMaterial`},
		{"a NAME=value among words", "machine:\n  install:\n    extraKernelArgs: [\"console=ttyS0 password=hunter2\"]\n", "3 machine.install.extraKernelArgs[0] keyMaterial"},
		{"a URL query named like a secret", "cluster:\n  extraManifests: [\"https://x.example/m.yaml?token=abc\"]\n", "2 cluster.extraManifests[0] keyMaterial"},
		// The third review's probes.
		{"a caret in a URL's password", "# https://user:pa^ss@mirror.example\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a backslash in a URL's password", "machine:\n  kubelet:\n    image: 'https://us\\er:p@mirror.example/k'\n", "3  keyMaterial"},
		{"a non-ASCII letter in a URL's password", "machine:\n  kubelet:\n    image: 'https://user:pä@mirror.example/k'\n", "3  keyMaterial"},
		{"a double quote in a URL's password", "machine:\n  kubelet:\n    image: 'https://user:p\"w@mirror.example/k'\n", "3  keyMaterial"},
		{"braces and a bar in a URL's password", "machine:\n  kubelet:\n    image: 'https://user:p{a}ss|w@mirror.example/k'\n", "3  keyMaterial"},
		{"untyped: base runtime spec overrides", "machine:\n  baseRuntimeSpecOverrides:\n    process:\n      env: [\"DB_PASS=hunter2\"]\n", "2 machine.baseRuntimeSpecOverrides secretField"},
		{"untyped: CRIBaseRuntimeSpecConfig", "apiVersion: v1alpha1\nkind: CRIBaseRuntimeSpecConfig\noverrides:\n  process: {env: [\"DB_PASS=hunter2\"]}\n", "3 overrides secretField"},
		{"untyped: flannel's backend", "apiVersion: v1alpha1\nkind: KubeFlannelCNIConfig\nbackendExtraConfig:\n  PSK: abc\n", "3 backendExtraConfig secretField"},
		{"untyped: the kubelet's extra config", "machine:\n  kubelet:\n    extraConfig:\n      x: y\n", "3 machine.kubelet.extraConfig secretField"},
		{"a query name after a URL that does not parse", "machine:\n  install:\n    extraKernelArgs: [\"talos.config=https://cfg.example/x?token=abc123\"]\n", "3 machine.install.extraKernelArgs[0] keyMaterial"},
		{"a query name with a bad escape", "cluster:\n  extraManifests: [\"https://x.example/m?token=abc%zz\"]\n", "2 cluster.extraManifests[0] keyMaterial"},
		{"a query name after a semicolon", "cluster:\n  extraManifests: [\"https://x.example/m?a=1;token=abc\"]\n", "2 cluster.extraManifests[0] keyMaterial"},
		{"a fragment name", "cluster:\n  extraManifests: [\"https://x.example/m#access_token=abc\"]\n", "2  keyMaterial"},
		{"a quoted URL in a value", "machine:\n  install:\n    extraKernelArgs: [\"foo='https://x.example/m?token=abc'\"]\n", "3 machine.install.extraKernelArgs[0] keyMaterial"},
		{"comment markers run on", "## password: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a bullet in a comment", "# * password: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a flow mapping in a comment", "# machine: {password: hunter2}\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a header in a comment", "# curl -H \"Authorization: Bearer abc\"\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a NAME=value as a map key", "machine:\n  nodeLabels:\n    token=abc123: x\n", "3 machine.nodeLabels keyMaterial"},
		// The fourth review's probes.
		{"a field after a TODO in a comment", "# TODO: password: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a field after a field in a comment", "# name: token: abc123\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a field glued to a field in a comment", "# x:password: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a key that carries a password", "machine:\n  nodeLabels: {\"password:hunter2\": x}\n", "2 machine.nodeLabels keyMaterial"},
		{"a key that carries a header", "machine:\n  nodeLabels: {\"Authorization: Bearer abc\": x}\n", "2 machine.nodeLabels keyMaterial"},
		{"a key that carries items", "machine:\n  nodeLabels: {\"a=1,token=abc123\": x}\n", "2 machine.nodeLabels keyMaterial"},
		{"a key that carries a value over a map", "machine:\n  nodeLabels: {\"password:hunter2\": {}}\n", "2 machine.nodeLabels keyMaterial"},
		{"comma-separated mount options", "machine:\n  kubelet:\n    extraMounts: [{destination: /m, type: cifs, source: //s/x, options: [\"username=u,password=hunter2\"]}]\n", "3 machine.kubelet.extraMounts[0].options[0] keyMaterial"},
		{"comma-separated kernel arguments", "machine:\n  install:\n    extraKernelArgs: [\"a=1,token=abc\"]\n", "3 machine.install.extraKernelArgs[0] keyMaterial"},
		// The fifth review's probes.
		{"a lone CR before a comment", "machine:\n  sysctls: {a: \"1\"}\r# password: hunter2\r", "2  notYaml"},
		{"lone CRs only", "machine:\r# password: hunter2\r  sysctls: {a: \"1\"}\n", "1  notYaml"},
		{"LF then CR", "machine:\n  sysctls: {a: \"1\"}\n\r# password: hunter2\n", "3  notYaml"},
		{"NEL before a comment", "machine:\n  sysctls: {a: \"1\"}\u0085# password: hunter2\n", "2  notYaml"},
		{"LS before a comment", "machine:\n  sysctls: {a: \"1\"}\u2028# password: hunter2\n", "2  notYaml"},
		{"PS before a comment", "machine:\n  sysctls: {a: \"1\"}\u2029# password: hunter2\n", "2  notYaml"},
		{"CRLF is a line end", "machine:\r\n  sysctls: {a: \"1\"}\r\n# password: hunter2\r\n", "3  keyMaterial"},
		{"a name that carries a password", "apiVersion: v1alpha1\nkind: StaticHostConfig\nname: \"password:hunter2\"\nhostnames: [a.example]\n", "1  keyMaterial"},
		{"a name that carries a header", "apiVersion: v1alpha1\nkind: StaticHostConfig\nname: \"Authorization: Bearer abc\"\nhostnames: [a.example]\n", "1  keyMaterial"},
		// The sixth review's probes.
		{"a # glued to a flow mapping", "machine:\n  sysctls: {a: \"1\"}# password: hunter2\n", "2  keyMaterial"},
		{"a # glued to a quoted value", "machine:\n  sysctls:\n    a: \"1\"# password: hunter2\n", "3  keyMaterial"},
		{"a # after a comma in a flow mapping", "machine:\n  sysctls: {a: \"1\",# password: hunter2\n    b: \"2\"}\n", "2  keyMaterial"},
		{"a byte-order mark before a comment", "\ufeff# password: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  notYaml"},
		{"a byte-order mark further on", "machine:\n  sysctls: {a: \"1\"}\n\ufeff\n", "3  notYaml"},
		{"UTF-16", "\xff\xfem\x00a\x00\n\x00", "1  notYaml"},
		{"bytes that are not UTF-8", "machine:\n  sysctls: {a: \"\xc3\"}\n", "2  notYaml"},
		{"a vertical tab", "machine:\n  sysctls:\n    a: \"1\"\v\n", "3  notYaml"},
		{"a form feed", "machine:\n\f  sysctls: {a: \"1\"}\n", "2  notYaml"},
		{"a NUL", "machine:\n  sysctls: {a: \"1\"}\x00\n", "2  notYaml"},
		// The seventh review's probes.
		{"a quoted name with a space", "# \"password \": hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a name before a no-break space", "# password\u00a0: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a name with a slash", "# password/x: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a name with a word after it", "# password db: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a name of three words", "# token for ci: abc\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a name with a remark", "# api_key (old): abc\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a name in brackets", "# [\"password\"]: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a name in emphasis", "# **password**: hunter2\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a name with a question mark", "# password?: x\nmachine:\n  sysctls: {a: \"1\"}\n", "1  keyMaterial"},
		{"a DEL", "machine:\n  sysctls: {a: \"1\x7f\"}\n", "2  notYaml"},
		{"a C1 character", "machine:\n  sysctls: {a: \"1\u0090\"}\n", "2  notYaml"},
		{"a numeric token", "cluster:\n  apiServer:\n    extraArgs:\n      api-token: 123456\n", "4 cluster.apiServer.extraArgs.api-token keyMaterial"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, refused := Check(tc.text)
			if got := strings.Join(parts(refused), "|"); got != tc.want {
				t.Errorf("refused %q, want %q", got, tc.want)
			}
		})
	}
}

// TestAKeyFormNameIsNeverNamed: a map key that has the form of key
// material is not in any path, also on the redacted-path pass.
func TestAKeyFormNameIsNeverNamed(t *testing.T) {
	segs := []seg{{name: "machine"}, {name: "registries"}, {name: "config"}, {name: "LS0tLS1CRUdJTi"}, {name: "auth"}}
	if got := render(segs); got != "machine.registries.config" {
		t.Errorf("render %q", got)
	}
	for _, key := range []string{"https://u:p@h.example", "abcdef.0123456789abcdef", "password:hunter2", "Authorization: Bearer abc", "a=1,token=abc123"} {
		if got := render([]seg{{name: "machine"}, {name: "nodeLabels"}, {name: key}}); got != "machine.nodeLabels" {
			t.Errorf("render names %q: %q", key, got)
		}
	}
	// A kind of a secret's form names no document, also past the raw scan.
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("apiVersion: v1alpha1\nkind: abcdef.0123456789abcdef\n"), &doc); err != nil {
		t.Fatal(err)
	}
	c := checker{seen: map[Path]bool{}, docs: map[string]bool{}}
	c.document(doc.Content[0])
	for _, r := range c.refused {
		if strings.Contains(r.Document, "abcdef") {
			t.Errorf("a refusal names the kind: %+v", r)
		}
	}
	_, refused := Check("machine:\n  registries:\n    config:\n      LS0tLS1CRUdJTi:\n        auth: {auth: dXNlcjpwYXNz}\n")
	for _, p := range parts(refused) {
		if strings.Contains(p, "LS0t") {
			t.Errorf("a refusal names the key: %s", p)
		}
	}
	if len(refused) == 0 {
		t.Error("not refused")
	}
}

// TestRedactedPathsFollowTalos: the redacted paths are what Talos's own
// redaction changes, also for a field no rule of this package names (the
// join token in the query of SideroLink's URL).
func TestRedactedPathsFollowTalos(t *testing.T) {
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("apiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: https://hub.example:8099?jointoken=abc\n"), &doc); err != nil {
		t.Fatal(err)
	}
	paths, outcome := redactedPaths(doc.Content[0], nil, new(int))
	if ok := outcome == probeOK; !ok || len(paths) != 1 || render(paths[0]) != "apiUrl" {
		t.Errorf("redacted paths %v, %v", paths, outcome)
	}
}

// TestNothingEchoedIsACredential: a kind or a name that holds a credential
// by the rule for values is named in no refusal's document or path.
func TestNothingEchoedIsACredential(t *testing.T) {
	for _, text := range []string{
		"apiVersion: v1alpha1\nkind: token=abc123\n",
		"apiVersion: v1alpha1\nkind: StaticHostConfig\nname: token=abc123\nhostnames: [a.example]\n",
		"machine:\n  nodeLabels:\n    token=abc123: x\n",
		"apiVersion: v1alpha1\nkind: password:abc123\n",
	} {
		_, refused := CheckDetailed(text)
		if len(refused) == 0 {
			t.Errorf("%q was not refused", text)
		}
		for _, r := range refused {
			if strings.Contains(r.Document, "abc123") || (r.Part.Path != nil && strings.Contains(*r.Part.Path, "abc123")) {
				t.Errorf("%q: a refusal echoes it: %+v %v", text, r, str(r.Part.Path))
			}
		}
	}
}

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
