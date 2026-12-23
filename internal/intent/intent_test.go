package intent

import (
	"encoding/base64"
	"fmt"
	"math"
	"slices"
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
		{"base64 pem value cut short", "machine:\n  kubelet:\n    image: LS0tLS1CRUdJTiBGT08=\n", []string{"3  keyMaterial"}},
		{"pem as a map key", "machine:\n  nodeLabels:\n    \"" + pem + "\": x\n", []string{"3  keyMaterial"}},
		{"pem through YAML's escapes", "machine:\n  kubelet:\n    image: \"\\x2d----BEGIN EC PRIVATE KEY-----\"\n", []string{"3 machine.kubelet.image keyMaterial"}},
		{"binary scalar", "machine:\n  kubelet:\n    image: !!binary aGVsbG8=\n", []string{"3 machine.kubelet.image keyMaterial"}},
		{"redacted v1alpha1 field", "cluster:\n  clusterName: x\n  secret: c2VjcmV0\n", []string{"3 cluster.secret redactedPath"}},
		{"a URL Talos redacts", "apiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: https://hub.example:8099?jointoken=abc\n",
			[]string{"3 apiUrl redactedPath"}},
		{"a registry's password", "machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: u\n          password: hunter2\n",
			[]string{"7 machine.registries.config.\"r.example\".auth.password redactedPath"}},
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
		"machine:\n  kubelet:\n    extraArgs:\n      api-token: \"" + pem + "abcdefgh\"\n",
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

// head is a commented PEM header line of a type, written apart as pem is.
func head(typ string) string { return "# -----BEGIN " + typ + "-----\n" }

// TestKeyMaterialAnywhereInTheText: the whole text is scanned before it is
// parsed, comments and what follows "..." included, for a private key: a PEM
// block of any type but a public one, a header cut short, and its base64 in
// every alignment and across lines.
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
		{"base64 of a whole key", "machine:\n  kubelet:\n    image: " + base64.StdEncoding.EncodeToString([]byte(pem+"\nMHcCAQEE\n-----END EC PRIVATE KEY-----\n")) + "\n", "3  keyMaterial"},
		{"each form of a private key", head("PRIVATE KEY") + head("RSA PRIVATE KEY") + head("OPENSSH PRIVATE KEY") + head("ENCRYPTED PRIVATE KEY") + head("PGP PRIVATE KEY BLOCK") + head("UNHEARD OF") + "# -----BEGIN " + "CERTIFICATE but no end\n" + body,
			"1  keyMaterial|2  keyMaterial|3  keyMaterial|4  keyMaterial|5  keyMaterial|6  keyMaterial|7  keyMaterial"},
		{"a key after a certificate", head("CERTIFICATE") + "# MIIB\n# -----END CERTIFICATE-----\n# " + pem + "\n" + body, "4  keyMaterial"},
		{"a key broken by a zero-width space", "# -----BEGIN " + "EC PRI\u200bVATE KEY-----\n" + body, "1  keyMaterial"},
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

// TestEverySecretDocumentIsRefused: each kind of secretDocuments is
// refused whole, whatever it holds.
func TestEverySecretDocumentIsRefused(t *testing.T) {
	for kind := range secretDocuments {
		_, refused := Check("apiVersion: v1alpha1\nkind: " + kind + "\nname: r.example\n")
		if got := strings.Join(parts(refused), "|"); got != "1  secretField" {
			t.Errorf("document %s: refused %q", kind, got)
		}
	}
	if len(secretDocuments) != 1 {
		t.Errorf("secretDocuments: %v", secretDocuments)
	}
}

// TestARegistrysTLSIsRefusedForItsKeyAlone: the authority and the settings
// of a registry's TLS are no secret; the client's key is, and is named.
func TestARegistrysTLSIsRefusedForItsKeyAlone(t *testing.T) {
	const doc = "apiVersion: v1alpha1\nkind: RegistryTLSConfig\nname: r.example\n"
	for text, want := range map[string]string{
		doc + "insecureSkipVerify: true\n": "",
		doc + "ca: |-\n  " + strings.ReplaceAll(strings.TrimSpace(cert), "\n", "\n  ") + "\n": "",
		doc + "clientIdentity:\n  cert: Y3J0\n  key: a2V5\n":                                  "6 clientIdentity.key redactedPath",
		doc + "clientIdentity:\n  key: \"\"\n":                                                "5 clientIdentity.key redactedPath",
	} {
		paths, refused := Check(text)
		if got := strings.Join(parts(refused), "|"); got != want || (want == "" && len(paths) != 1) {
			t.Errorf("%s: refused %q, paths %v; want %q", text, got, paths, want)
		}
	}
}

// cert is a PEM certificate block, written apart as pem is.
const cert = "-----BEGIN " + "CERTIFICATE-----\nMIIBkTCB+wIJAKHBfpegPjMCMA0GCSqGSIb3DQEBCwUAMBExDzANBgNVBAMMBnRl\n-----END CERTIFICATE-----\n"

// TestTheOwnersTextIsKept: what the owner writes outside the fields Talos
// redacts is kept as written, also where a secret may live: free-form
// fields, secret-named keys, NAME=value words, URLs with credentials,
// bootstrap-token-shaped words, a certificate, comments. Each of these was
// refused by an earlier rule of the hub.
func TestTheOwnersTextIsKept(t *testing.T) {
	cases := []struct{ name, text, path string }{
		{"a file with a password", "machine:\n  files:\n    - content: password=hunter2\n      path: /var/x\n      op: create\n", "v1alpha1 machine.files"},
		{"an environment with a password-named variable", "machine:\n  env:\n    DB_PASSWORD: hunter2\n", "v1alpha1 machine.env.DB_PASSWORD"},
		{"an inline manifest with a Secret", "cluster:\n  inlineManifests:\n    - name: s\n      contents: \"apiVersion: v1\\nkind: Secret\\nmetadata: {name: s}\\nstringData: {password: hunter2}\"\n", "v1alpha1 cluster.inlineManifests"},
		{"a certificate", "machine:\n  files:\n    - content: |\n" + indent(cert, "        ") + "      path: /var/ca.crt\n      op: create\n", "v1alpha1 machine.files"},
		{"a certificate in base64", "machine:\n  kubelet:\n    image: " + base64.StdEncoding.EncodeToString([]byte(cert)) + "\n", "v1alpha1 machine.kubelet.image"},
		{"a certificate in a comment", "# " + strings.ReplaceAll(strings.TrimSpace(cert), "\n", "\n# ") + "\nmachine:\n  kubelet:\n    image: a\n", "v1alpha1 machine.kubelet.image"},
		{"an extension's environment", "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: tailscale\nenvironment: [TS_AUTHKEY=tskey-abc]\n", "ExtensionServiceConfig/tailscale environment"},
		{"EnvironmentConfig", "apiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n  DB_PASS: hunter2\n", "EnvironmentConfig variables.DB_PASS"},
		{"EtcFileConfig", "apiVersion: v1alpha1\nkind: EtcFileConfig\nname: app.conf\ncontents: token=abc\n", "EtcFileConfig/app.conf contents"},
		{"a manifest header", "cluster:\n  extraManifestHeaders:\n    Authorization: Bearer abc\n", "v1alpha1 cluster.extraManifestHeaders.Authorization"},
		{"a static pod's env", "machine:\n  pods:\n    - kind: Pod\n      spec: {containers: [{env: [{name: X, value: y}]}]}\n", "v1alpha1 machine.pods"},
		{"the kubelet's extra config", "machine:\n  kubelet:\n    extraConfig:\n      x: y\n", "v1alpha1 machine.kubelet.extraConfig.x"},
		{"a registry's user name", "machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: u\n", `v1alpha1 machine.registries.config."r.example".auth.username`},
		{"a secret-named argument", "machine:\n  kubelet:\n    extraArgs:\n      api-token: abc\n", "v1alpha1 machine.kubelet.extraArgs.api-token"},
		{"a NAME=value", "machine:\n  install:\n    extraKernelArgs: [\"console=ttyS0 password=hunter2\"]\n", "v1alpha1 machine.install.extraKernelArgs"},
		{"a URL with credentials", "machine:\n  env:\n    HTTPS_PROXY: http://u:p@proxy.example\n", "v1alpha1 machine.env.HTTPS_PROXY"},
		{"a URL query named like a secret", "cluster:\n  extraManifests: [\"https://x.example/m.yaml?token=abc\"]\n", "v1alpha1 cluster.extraManifests"},
		{"a bootstrap-token-shaped word", "machine:\n  nodeLabels:\n    tag: abcdef.0123456789abcdef\n", "v1alpha1 machine.nodeLabels.tag"},
		{"a commented password", "machine:\n  sysctls: {a: \"1\"} # password: hunter2\n", `v1alpha1 machine.sysctls.a`},
		{"a secret-named key that carries a value", "machine:\n  nodeLabels: {\"password:hunter2\": x}\n", `v1alpha1 machine.nodeLabels.password:hunter2`},
		{"CRLF line ends", "machine:\r\n  sysctls: {a: \"1\"}\r\n# password: hunter2\r\n", "v1alpha1 machine.sysctls.a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			paths, refused := Check(tc.text)
			if refused != nil {
				t.Fatalf("refused %q", parts(refused))
			}
			var got []string
			for _, p := range paths {
				got = append(got, p.Document+" "+p.Path)
			}
			if !slices.Contains(got, tc.path) {
				t.Errorf("paths %q, want %q among them", got, tc.path)
			}
		})
	}
}

func indent(s, by string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i := range lines {
		lines[i] = by + lines[i]
	}
	return strings.Join(lines, "\n") + "\n"
}

// TestWhatYAMLReadsOtherwiseIsRefused: a line break YAML reads that the scan
// does not, a byte-order mark, a control character or bytes that are not
// UTF-8 refuse the text at its line, before anything else is read.
func TestWhatYAMLReadsOtherwiseIsRefused(t *testing.T) {
	cases := []struct{ name, text, want string }{
		{"a lone CR before a comment", "machine:\n  sysctls: {a: \"1\"}\r# " + pem + "\r", "2  notYaml"},
		{"lone CRs only", "machine:\r# x\r  sysctls: {a: \"1\"}\n", "1  notYaml"},
		{"LF then CR", "machine:\n  sysctls: {a: \"1\"}\n\r# x\n", "3  notYaml"},
		{"NEL", "machine:\n  sysctls: {a: \"1\"}\u0085# x\n", "2  notYaml"},
		{"LS", "machine:\n  sysctls: {a: \"1\"}\u2028# x\n", "2  notYaml"},
		{"PS", "machine:\n  sysctls: {a: \"1\"}\u2029# x\n", "2  notYaml"},
		{"a byte-order mark first", "\ufeff# x\nmachine:\n  sysctls: {a: \"1\"}\n", "1  notYaml"},
		{"a byte-order mark further on", "machine:\n  sysctls: {a: \"1\"}\n\ufeff\n", "3  notYaml"},
		{"UTF-16", "\xff\xfem\x00a\x00\n\x00", "1  notYaml"},
		{"bytes that are not UTF-8", "machine:\n  sysctls: {a: \"\xc3\"}\n", "2  notYaml"},
		{"a vertical tab", "machine:\n  sysctls:\n    a: \"1\"\v\n", "3  notYaml"},
		{"a form feed", "machine:\n\f  sysctls: {a: \"1\"}\n", "2  notYaml"},
		{"a NUL", "machine:\n  sysctls: {a: \"1\"}\x00\n", "2  notYaml"},
		{"a DEL", "machine:\n  sysctls: {a: \"1\x7f\"}\n", "2  notYaml"},
		{"a C1 character", "machine:\n  sysctls: {a: \"1\u0090\"}\n", "2  notYaml"},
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

// TestAKeyFormNameIsNeverNamed: a map key that holds a private key is not
// in any path, also on the redacted-path pass; other keys are named as
// written.
func TestAKeyFormNameIsNeverNamed(t *testing.T) {
	segs := []seg{{name: "machine"}, {name: "registries"}, {name: "config"}, {name: "LS0tLS1CRUdJTi"}, {name: "auth"}}
	if got := render(segs); got != "machine.registries.config" {
		t.Errorf("render %q", got)
	}
	if got := render([]seg{{name: "machine"}, {name: "nodeLabels"}, {name: pem}}); got != "machine.nodeLabels" {
		t.Errorf("render names a key: %q", got)
	}
	if got := render([]seg{{name: "machine"}, {name: "env"}, {name: "DB_PASSWORD"}}); got != "machine.env.DB_PASSWORD" {
		t.Errorf("render of a plain key: %q", got)
	}
	// A kind that holds a key names no document, also past the raw scan.
	var doc yaml.Node
	if err := yaml.Unmarshal([]byte("apiVersion: v1alpha1\nkind: \"x\\x2d----BEGIN EC PRIVATE KEY-----\"\n"), &doc); err != nil {
		t.Fatal(err)
	}
	c := checker{seen: map[Path]bool{}, docs: map[string]bool{}}
	c.document(doc.Content[0])
	if len(c.refused) == 0 {
		t.Error("not refused")
	}
	for _, r := range c.refused {
		if strings.Contains(r.Document, "BEGIN") {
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

// TestNothingEchoedIsAKey: a kind, a name or a key that holds a private key
// is named in no refusal's document or path.
func TestNothingEchoedIsAKey(t *testing.T) {
	key := "\"x\\x2d----BEGIN EC PRIVATE KEY-----abc123\""
	for _, text := range []string{
		"apiVersion: v1alpha1\nkind: " + key + "\n",
		"apiVersion: v1alpha1\nkind: StaticHostConfig\nname: " + key + "\nhostnames: [a.example]\n",
		"machine:\n  nodeLabels:\n    " + key + ": x\n",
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

// A line number past int32 is kept at its largest, never wrapped.
func TestALineIsNeverWrapped(t *testing.T) {
	c := checker{}
	c.refuse(math.MaxInt32+5, "", ReasonNotYaml)
	c.refuse(-3, "", ReasonNotYaml)
	if c.refused[0].Part.Line != math.MaxInt32 || c.refused[1].Part.Line != 1 {
		t.Errorf("lines %d and %d", c.refused[0].Part.Line, c.refused[1].Part.Line)
	}
}
