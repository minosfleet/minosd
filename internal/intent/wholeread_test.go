package intent

import (
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	pemenc "encoding/pem"
	"errors"
	"math/big"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/talostest"
)

// Documents with secrets beside the generated configuration: Talos redacts
// a value inside a URL, inside an untyped tree and inside list elements.
const secretDocs = `apiVersion: v1alpha1
kind: SideroLinkConfig
apiUrl: https://link.example.invalid:8090?jointoken=joinsecretvalue0001
uniqueToken: uniquesecretvalue0002
---
apiVersion: v1alpha1
kind: KubeEtcdEncryptionConfig
config:
  apiVersion: apiserver.config.k8s.io/v1
  kind: EncryptionConfiguration
  resources:
    - resources: [secrets]
      providers:
        - secretbox:
            keys:
              - name: key1
                secret: etcdsecretvalue0003
---
apiVersion: v1alpha1
kind: WireguardConfig
name: wg0
privateKey: wgprivatesecret0004
peers:
  - publicKey: wgpublicvalue0005
    presharedKey: wgpresharedsecret0006
    allowedIPs: [10.9.0.0/24]
---
apiVersion: v1alpha1
kind: RegistryAuthConfig
name: registry.example.invalid
username: someone
password: registrysecret0007
`

// generatedConfig is a configuration of a machine type as Talos generates
// it, with secretDocs after it.
func generatedConfig(t *testing.T, mt machine.Type) []byte {
	t.Helper()
	in, err := generate.NewInput("minosd-whole", "https://10.255.0.1:6443", talostest.Kubernetes, generate.WithVersionContract(talostest.Newest))
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(mt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	docs := strings.Split(secretDocs, "---\n")
	if mt == machine.TypeControlPlane {
		// The generated control plane keeps its encryption secret in
		// v1alpha1, which a KubeEtcdEncryptionConfig conflicts with.
		docs = slices.DeleteFunc(docs, func(d string) bool { return strings.Contains(d, "KubeEtcdEncryptionConfig") })
	}
	return append(raw, []byte("---\n"+strings.Join(docs, "---\n"))...)
}

// secretsOf are the values Talos's redaction changes in a configuration,
// found without this package: every scalar of the encoded configuration
// that is not in the same configuration redacted, compared by path.
func secretsOf(t *testing.T, raw []byte) []string {
	t.Helper()
	loaded, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	before, err := loaded.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	after, err := loaded.RedactSecrets("X").EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	b, a := scalars(t, before), scalars(t, after)
	var out []string
	for path, v := range b {
		if a[path] != v && v != "" {
			out = append(out, v)
			if d, err := base64.StdEncoding.DecodeString(v); err == nil && len(d) > 8 {
				out = append(out, string(d))
			}
		}
	}
	return out
}

func scalars(t *testing.T, text []byte) map[string]string {
	t.Helper()
	out := map[string]string{}
	dec := yaml.NewDecoder(strings.NewReader(string(text)))
	for i := 0; ; i++ {
		var n yaml.Node
		if err := dec.Decode(&n); err != nil {
			break
		}
		var walk func(n *yaml.Node, p string)
		walk = func(n *yaml.Node, p string) {
			switch n.Kind {
			case yaml.DocumentNode, yaml.SequenceNode:
				for j, c := range n.Content {
					walk(c, p+"/"+string(rune('0'+j)))
				}
			case yaml.MappingNode:
				for j := 0; j+1 < len(n.Content); j += 2 {
					walk(n.Content[j+1], p+"/"+n.Content[j].Value)
				}
			case yaml.ScalarNode:
				out[p] = n.Value
			}
		}
		walk(&n, string(rune('a'+i)))
	}
	return out
}

func TestReadWholeLeavesNoSecret(t *testing.T) {
	for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
		t.Run(mt.String(), func(t *testing.T) {
			raw := generatedConfig(t, mt)
			secrets := secretsOf(t, raw)
			if len(secrets) < 8 {
				t.Fatalf("only %d secrets found in the generated configuration: the check would prove little", len(secrets))
			}
			text, owned, err := ReadWhole(raw)
			if err != nil {
				t.Fatalf("ReadWhole: %v", err)
			}
			for _, s := range secrets {
				if strings.Contains(text, s) {
					t.Errorf("a value Talos redacts is in the read (%d bytes)", len(s))
				}
			}
			for _, s := range []string{"joinsecretvalue0001", "uniquesecretvalue0002", "etcdsecretvalue0003", "wgprivatesecret0004", "wgpresharedsecret0006", "registrysecret0007"} {
				if strings.Contains(text, s) {
					t.Errorf("the planted secret %s is in the read", s)
				}
			}
			for _, s := range []string{"wgpublicvalue0005", "someone", "registry.example.invalid"} {
				if !strings.Contains(text, s) {
					t.Errorf("%s, which is no secret, is not in the read", s)
				}
			}
			if _, refused := CheckWholeDetailedWith(text, TalosRedaction); refused != nil {
				t.Errorf("the hub would refuse the read: %+v", refused)
			}
			// The identity is kept, never written.
			for _, s := range []string{"minosd-whole", "https://10.255.0.1:6443", "clusterName"} {
				if s == "clusterName" {
					if !strings.Contains(text, "clusterName: !kept") {
						t.Errorf("cluster.clusterName is not written !kept:\n%s", text)
					}
					continue
				}
				if strings.Contains(text, s) {
					t.Errorf("the identity value %s is in the read", s)
				}
			}
			// The images upgrades own are left out and listed.
			paths := map[string]bool{}
			for _, p := range owned {
				paths[p.Document+" "+p.Path] = true
			}
			// Talos 1.14 writes the images in their own documents.
			if !paths["KubeletConfig image"] {
				t.Errorf("the upgrade-owned images listed are %v", owned)
			}
			if mt == machine.TypeControlPlane && !paths["KubeAPIServerConfig image"] {
				t.Errorf("the control plane's apiServer image is not listed: %v", owned)
			}
			if strings.Contains(text, "ghcr.io/siderolabs/kubelet") || strings.Contains(text, "registry.k8s.io/kube-apiserver") {
				t.Errorf("an upgrade-owned image is in the read")
			}
		})
	}
}

// A redaction that changes a field the package does not list (here a
// registry's user name, which no Talos redacts) stands for a later
// machinery that redacts more: the read refuses rather than send that
// field in clear.
func TestReadWholeRefusesAMarkerOutsideTheList(t *testing.T) {
	raw := generatedConfig(t, machine.TypeWorker)
	more := func(cfg config.Provider, replacement string) config.Provider {
		b, err := cfg.RedactSecrets(replacement).EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			t.Fatal(err)
		}
		b = append(b, []byte("---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: planted.invalid\nusername: "+replacement+"\n")...)
		red, err := configloader.NewFromBytes(b, configloader.WithNoValidation())
		if err != nil {
			t.Fatal(err)
		}
		return red
	}
	if _, _, err := readWholeWith(raw, more); !errors.Is(err, ErrWholeUnreadable) {
		t.Fatalf("a redacted field the package does not list: %v, want ErrWholeUnreadable", err)
	}
}

func TestReadWholeRefusesAPrivateKeyInAFile(t *testing.T) {
	raw := generatedConfig(t, machine.TypeWorker)
	// The generated configuration is indented by four.
	file := "machine:\n    files:\n        - path: /var/k.pem\n          op: create\n          permissions: 0o600\n          content: |\n" +
		"            -----BEGIN EC PRIVATE KEY-----\n            MHcCAQEEIOg=\n            -----END EC PRIVATE KEY-----\n"
	if !strings.Contains(string(raw), "\nmachine:\n    type: worker\n") {
		t.Fatal("the generated configuration is not laid out as this test expects")
	}
	raw = []byte(strings.Replace(string(raw), "machine:\n", file, 1))
	if _, _, err := ReadWhole(raw); !errors.Is(err, ErrWholeKeyMaterial) {
		t.Fatalf("a private key in a file: %v, want ErrWholeKeyMaterial", err)
	}
}

func TestReadWholeNamesNoValueInItsErrors(t *testing.T) {
	for _, raw := range []string{"machine: [unclosed\n", "not: a config\n", ""} {
		_, _, err := ReadWhole([]byte(raw))
		if err == nil {
			t.Errorf("%q was read", raw)
			continue
		}
		if !slices.Contains([]error{ErrWholeUnreadable, ErrWholeKeyMaterial, ErrWholeSecretElsewhere}, err) {
			t.Errorf("%q: the error is not one of the package's: %v", raw, err)
		}
	}
}

// In the whole form a registry's credentials document is the machine's own,
// read back with its password `!kept`; a written password is still refused,
// and the patches form refuses the document whole.
func TestWholeFormTakesARegistryAuthOnlyWithItsSecretKept(t *testing.T) {
	keptText := "apiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nusername: someone\npassword: !kept\n"
	if _, refused := CheckWholeDetailedWith(keptText, TalosRedaction); refused != nil {
		t.Errorf("the whole form refuses a kept password: %+v", refused)
	}
	written := strings.Replace(keptText, "password: !kept", "password: written", 1)
	if _, refused := CheckWholeDetailedWith(written, TalosRedaction); refused == nil {
		t.Error("the whole form takes a written password")
	}
	if _, refused := CheckDetailed("apiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nusername: someone\n"); refused == nil {
		t.Error("the patches form takes a registry's credentials document")
	}
}

// A value Talos redacts in its own field and also written where Talos does
// not redact it would leave in clear: the read is refused.
func TestReadWholeRefusesARedactedValueWrittenElsewhere(t *testing.T) {
	raw := string(generatedConfig(t, machine.TypeWorker))
	m := regexp.MustCompile(`\n    token: (\S+)\n`).FindStringSubmatch(raw)
	if m == nil {
		t.Fatal("the generated configuration has no machine token where this test expects it")
	}
	cases := map[string]string{
		"the machine token in an environment variable": strings.Replace(raw, "machine:\n", "machine:\n    env:\n        LEAK: "+m[1]+"\n", 1),
		"a registry password in an environment document": raw + "---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nusername: someone\npassword: copiedpassword42\n" +
			"---\napiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n    P: copiedpassword42\n",
		// The alias follows its anchor, as YAML wants.
		"the machine token as a YAML alias": strings.Replace(raw, "\n    token: "+m[1]+"\n", "\n    token: &tok "+m[1]+"\n    nodeAnnotations:\n        leak: *tok\n", 1),
	}
	auth := func(password, extra string) string {
		return raw + "---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nusername: someone\npassword: " + password + "\n" + extra
	}
	env := func(v string) string {
		return "---\napiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n    P: " + v + "\n"
	}
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	link := func(url, extra string) string {
		return raw + "---\napiVersion: v1alpha1\nkind: SideroLinkConfig\napiUrl: " + url + "\n" + extra
	}
	token := m[1]
	_, secretHalf, _ := strings.Cut(token, ".")
	// Forms of a copy that a reading of the text alone would miss.
	cases["a password quoted with an apostrophe"] = auth(`'!it''s-a-secret-pw'`, env(`'!it''s-a-secret-pw'`))
	cases["a password with a tab, double-quoted"] = auth(`"tab\tsecret-pw-123"`, env(`"tab\tsecret-pw-123"`))
	cases["the machine token in base64"] = strings.Replace(raw, "machine:\n", "machine:\n    env:\n        LEAK: "+enc(token)+"\n", 1)
	cases["the secret half of the machine token"] = strings.Replace(raw, "machine:\n", "machine:\n    env:\n        LEAK: "+secretHalf+"\n", 1)
	cases["the machine token upper-cased"] = strings.Replace(raw, "machine:\n", "machine:\n    env:\n        LEAK: "+strings.ToUpper(token)+"\n", 1)
	cases["the password of an auth alone"] = raw + "---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nauth: " + enc("someone:hunter2hunter2") + "\n" + env("hunter2hunter2")
	cases["a join token before another query value"] = link("https://link.example.invalid:8090?jointoken=joinsecretvalue0009&grpc_tunnel=true", env("joinsecretvalue0009"))
	cases["a join token after another query value"] = link("https://link.example.invalid:8090?zz=1&jointoken=joinsecretvalue0009", env("joinsecretvalue0009"))
	cases["a token inside a Secret's base64 data"] = strings.Replace(raw, "machine:\n", "machine:\n    env:\n        LEAK: "+enc("token: "+token+"\n")+"\n", 1)
	// Copies inside a file's text: a pull secret as kubectl writes it, a
	// docker config.json with only its auth, a bootstrap token's Secret,
	// and a file's text in base64 wrapped over lines.
	file := func(regAuth, content string) string {
		var b strings.Builder
		for _, l := range strings.Split(content, "\n") {
			b.WriteString("            " + l + "\n")
		}
		return strings.Replace(raw, "machine:\n", "machine:\n    files:\n        - path: /var/f\n          op: create\n          permissions: 0o600\n          content: |\n"+b.String(), 1) + regAuth
	}
	regAuth := "---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nusername: someone\npassword: pullpassword77\n"
	dockerJSON := `{"auths":{"r.example.invalid":{"auth":"` + enc("someone:pullpassword77") + `"}}}`
	cases["a pull secret's data in a file"] = file(regAuth, "apiVersion: v1\nkind: Secret\ntype: kubernetes.io/dockerconfigjson\ndata:\n  .dockerconfigjson: "+enc(dockerJSON))
	cases["a docker config.json with only its auth"] = file(regAuth, dockerJSON)
	// 17 bytes: the base64 ends in "=", the run before it in 3 characters.
	cases["a password's base64 with its last bytes after a padding"] = auth("pullpassword7777x", env(enc("pullpassword7777x")))
	cases["the machine token's base64 after a URL's slash"] = strings.Replace(raw, "machine:\n", "machine:\n    env:\n        LEAK: https://x.example.invalid/hook/"+enc(token)+"\n", 1)
	cases["the machine token's base64 after a URL's slash, with more after it"] = strings.Replace(raw, "machine:\n", "machine:\n    env:\n        LEAK: https://x.example.invalid/hook/"+enc(token+"xy")+"\n", 1)
	cases["the secret half's base64 after a URL's slash"] = strings.Replace(raw, "machine:\n", "machine:\n    env:\n        LEAK: https://x.example.invalid/hook/"+base64.RawStdEncoding.EncodeToString([]byte(secretHalf))+"\n", 1)
	// Eight bytes, the shortest value looked for: 11 letters and a "=".
	cases["an 8-byte password in base64"] = auth("hunter22", env(enc("hunter22")))
	cases["an 8-byte password in base64 after a prefix"] = auth("hunter22", env("x/"+enc("hunter22")))
	cases["an 8-byte password of an auth, in base64"] = raw + "---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nauth: " + enc("someone:hunter22") + "\n" + env(enc("hunter22"))
	cases["a password under three layers of base64"] = auth("hunter2210hunter", env(enc(enc(enc("hunter2210hunter")))))
	cases["a bootstrap token's Secret"] = file("", "apiVersion: v1\nkind: Secret\ntype: bootstrap.kubernetes.io/token\ndata:\n  token-secret: "+enc(secretHalf))
	wrapped := enc("first line\nexport TOKEN=" + token + "\nlast line of a longer script\n")
	cases["a file's text in base64 wrapped over lines"] = file("", "data: |\n  "+wrapped[:20]+"\n  "+wrapped[20:])
	for name, text := range cases {
		if _, _, err := ReadWhole([]byte(text)); !errors.Is(err, ErrWholeSecretElsewhere) {
			t.Errorf("%s: %v, want ErrWholeSecretElsewhere", name, err)
		}
	}
	// The same password only in its own field is read; so is a weak one
	// that is also a key's name, or one that is short once squeezed.
	for name, text := range map[string]string{
		"a password in its own field":            auth("copiedpassword42", ""),
		"a password that is a key's name":        auth("password", ""),
		"a password that is short once squeezed": auth(`"a        b"`, env("ab")),
		// A JSON key's words, a user name's, and the user name itself are
		// the configuration's own names.
		"a JSON key as a password beside a googleapis URL": auth(`'{"type":"service_account","client_email":"pull@project.iam.gserviceaccount.com","token_uri":"https://oauth2.googleapis.com/token"}'`,
			env("https://storage.googleapis.com/bucket/manifest.yaml")),
		"the user of an auth in an image's name": raw + "---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nauth: " + enc("mycompany:hunter2hunter2") + "\n" + env("ghcr.io/mycompany/tool:v1"),
		"a user name in an image's name":         raw + "---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nusername: mycompany\nauth: " + enc("mycompany:hunter2hunter2") + "\n" + env("ghcr.io/mycompany/tool:v1"),
	} {
		if _, _, err := ReadWhole([]byte(text)); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A private key under two layers of base64 (a kubeconfig's client-key-data
// in a Secret's data) is key material; a certificate so encoded is not.
func TestAKeyUnderTwoLayersOfBase64(t *testing.T) {
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	kubeconfig := func(pem string) string {
		return "apiVersion: v1\nkind: Config\nusers:\n- name: u\n  user:\n    client-key-data: " + enc(pem) + "\n"
	}
	key := "-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIOg=\n-----END EC PRIVATE KEY-----\n"
	cert := "-----BEGIN CERTIFICATE-----\nMIIBszCCAVmgAwIBAgIQ\n-----END CERTIFICATE-----\n"
	if !hasPrivateKey("data:\n  kubeconfig: " + enc(kubeconfig(key)) + "\n") {
		t.Error("a key under two layers of base64 is not found")
	}
	if hasPrivateKey("data:\n  kubeconfig: " + enc(kubeconfig(cert)) + "\n") {
		t.Error("a certificate under two layers of base64 is taken for a key")
	}
	raw := string(generatedConfig(t, machine.TypeWorker))
	file := "machine:\n    files:\n        - path: /var/s.yaml\n          op: create\n          permissions: 0o600\n          content: |\n" +
		"            kubeconfig: " + enc(kubeconfig(key)) + "\n"
	if _, _, err := ReadWhole([]byte(strings.Replace(raw, "machine:\n", file, 1))); !errors.Is(err, ErrWholeKeyMaterial) {
		t.Fatalf("a key under two layers of base64 in a file: %v, want ErrWholeKeyMaterial", err)
	}
}

// A text of the whole form that only keeps fields on the machine (a
// worker's role layer when everything else is shared) is not empty; the
// same text with nothing in it is.
func TestAWholeTextOfKeptValuesIsNotEmpty(t *testing.T) {
	if _, refused := CheckWholeDetailedWith("version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n", TalosRedaction); refused != nil {
		t.Errorf("kept values alone: %+v", refused)
	}
	if _, refused := CheckWholeDetailedWith("", TalosRedaction); len(refused) != 1 || refused[0].Part.Reason != ReasonEmpty {
		t.Errorf("nothing: %+v", refused)
	}
}

// A document of its header alone in a text of the whole form says that the
// machine holds the document: the text is not empty, as a text and as a
// layer. In the patches form the same text changes nothing and is refused
// as a header alone, at its first line.
func TestAWholeTextOfADocumentHeaderIsNotEmpty(t *testing.T) {
	const head = "apiVersion: v1alpha1\nkind: KubeAPIServerConfig\n"
	if _, refused := CheckWholeDetailedWith(head, TalosRedaction); refused != nil {
		t.Errorf("a header alone, whole: %+v", refused)
	}
	if _, refused := CheckWholeLayerDetailedWith(head, TalosRedaction); refused != nil {
		t.Errorf("a header alone, a layer of the whole form: %+v", refused)
	}
	if _, refused := CheckDetailedWith(head, TalosRedaction); len(refused) != 1 || refused[0].Part.Reason != ReasonHeaderOnly || refused[0].Part.Line != 1 {
		t.Errorf("a header alone, patches: %+v", refused)
	}
}

// A document of its header alone beside other fields of the patches form
// is refused at that document, not passed over: Talos's patcher adds a
// named document the machine lacks (a kernel module loaded by its name),
// and a text that passed it over would end done without it (the stand's
// apply matrix). The same document with a field is taken.
func TestAPatchesDocumentOfItsHeaderAloneIsRefused(t *testing.T) {
	const sysctl = "machine:\n  sysctls:\n    net.ipv4.tcp_keepalive_time: \"601\"\n"
	const module = "apiVersion: v1alpha1\nkind: KernelModuleConfig\nname: vrf\n"
	for _, c := range []struct {
		text string
		line int32
	}{
		{sysctl + "---\n" + module, 5},
		{module + "---\n" + sysctl, 1},
	} {
		_, refused := CheckDetailedWith(c.text, TalosRedaction)
		if len(refused) != 1 || refused[0].Part.Reason != ReasonHeaderOnly || refused[0].Part.Line != c.line ||
			refused[0].Part.Path != nil || refused[0].Document != "KernelModuleConfig/vrf" {
			t.Errorf("a module's header beside a sysctl, want headerOnly at line %d: %+v", c.line, refused)
		}
	}
	paths, refused := CheckDetailedWith(sysctl+"---\n"+module+"parameters: []\n", TalosRedaction)
	if refused != nil || len(paths) != 2 {
		t.Errorf("a module with its parameters beside a sysctl: %v %+v", paths, refused)
	}
}

// A document whose name is empty is named by its kind alone.
func TestADocumentOfAnEmptyNameIsNamedByItsKind(t *testing.T) {
	paths, refused := CheckWholeDetailedWith("apiVersion: v1alpha1\nkind: LinkConfig\nname: \"\"\nmtu: 1500\n", TalosRedaction)
	if refused != nil || len(paths) != 1 || paths[0].Document != "LinkConfig" {
		t.Errorf("an empty name: %+v %+v", paths, refused)
	}
}

// decodedRuns reads base64 wrapped over lines, and a run one letter past
// its last full group.
func TestDecodedRuns(t *testing.T) {
	const secret = "minosd-wrapped-secret-0042"
	w := base64.StdEncoding.EncodeToString([]byte("export TOKEN=" + secret + "\n"))
	has := func(runs []string, v string) bool {
		for _, r := range runs {
			if strings.Contains(r, v) {
				return true
			}
		}
		return false
	}
	// Wrapped inside the secret's letters: only the squeezed text holds it.
	if !has(decodedRuns(w[:24]+"\n"+w[24:]), secret) {
		t.Error("base64 wrapped over lines is not read")
	}
	v := "eighteen-bytes-pw!" // 18 bytes: 24 letters, no padding
	if !has(decodedRuns(base64.StdEncoding.EncodeToString([]byte(v))+"Z"), v) {
		t.Error("a run of 4k+1 letters is not read")
	}
}

// Values that are not UTF-8 are compared as bytes: two unrelated binaries
// (a decoded value, a certificate's DER) do not match.
func TestBinaryValuesAreComparedAsBytes(t *testing.T) {
	taken := []string{"\xff\xfe\xfd\xfc\xfb\xfa\xf9\xf8\xf7"}
	other := base64.StdEncoding.EncodeToString([]byte("\x80\x81\x82\x83\x84\x85\x86\x87\x88\x89\x8a\x8b"))
	if found, err := secretElsewhere("v: "+other+"\n", taken); err != nil || found {
		t.Errorf("unrelated binaries matched: %v, %v", found, err)
	}
	same := base64.StdEncoding.EncodeToString([]byte("\x00" + taken[0] + "\x00"))
	if found, err := secretElsewhere("v: "+same+"\n", taken); err != nil || !found {
		t.Errorf("the same binary not found: %v, %v", found, err)
	}
}

// A password that is itself base64 of bytes that are not UTF-8, beside
// trusted roots: the certificates' DER decoded from their PEM matches it
// by no chance of the comparison.
func TestAPasswordBesideTrustedRootsIsRead(t *testing.T) {
	raw := string(generatedConfig(t, machine.TypeWorker))
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 12 {
		tmpl := &x509.Certificate{SerialNumber: big.NewInt(int64(i + 1)), Subject: pkix.Name{CommonName: "root"}, IsCA: true, BasicConstraintsValid: true}
		der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
		if err != nil {
			t.Fatal(err)
		}
		var roots strings.Builder
		for _, l := range strings.Split(strings.TrimSpace(string(pemenc.EncodeToMemory(&pemenc.Block{Type: "CERTIFICATE", Bytes: der}))), "\n") {
			roots.WriteString("    " + l + "\n")
		}
		for _, pw := range []string{"5e7u9a3rze6y", "qqqqqqqqqqqq"} {
			text := raw + "---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nusername: someone\npassword: " + pw + "\n" +
				"---\napiVersion: v1alpha1\nkind: TrustedRootsConfig\nname: roots\ncertificates: |\n" + roots.String()
			if _, _, err := ReadWhole([]byte(text)); err != nil {
				t.Fatalf("certificate %d, password %s: %v", i, pw, err)
			}
		}
	}
}
