package intent

import (
	"encoding/base64"
	"errors"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
)

// A private key encoded in base64 twice is found with a word before it too:
// the text is searched without its whitespace, so the word joins the value
// and moves where each group of four characters starts. A key that is not
// found is stored by the hub.
func TestAKeyEncodedTwiceIsFoundWhereverItStarts(t *testing.T) {
	enc := func(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }
	twice := enc(enc("-----BEGIN EC PRIVATE KEY-----\n" + strings.Repeat("MHcCAQEEIOg=\n", 8) + "-----END EC PRIVATE KEY-----\n"))
	for _, before := range []string{"", "a", "ab", "abc", "key ", "printf "} {
		if !HoldsKeyMaterial(before + twice) {
			t.Errorf("a key under two layers of base64 is not seen after %q", before)
		}
	}
}

// A password can be a text with a key among other words, as a registry's
// JSON password is. The machine's configuration is not read when that key
// alone stands in a field Talos does not redact: it would leave the cluster
// with a config import.
func TestAKeyInsideAPasswordIsNotReadFromAnotherField(t *testing.T) {
	const id = "0123456789abcdef0123456789abcdef01234567"
	raw := string(generatedConfig(t, machine.TypeControlPlane)) +
		"---\napiVersion: v1alpha1\nkind: RegistryAuthConfig\nname: r.example.invalid\nusername: _json_key\npassword: '{\"type\": \"service_account\", \"private_key_id\": \"" + id + "\", \"client_id\": \"7\"}'\n"
	if _, _, err := ReadWhole([]byte(raw)); err != nil {
		t.Fatalf("without the copy the configuration is not read, so this test proves nothing: %v", err)
	}
	env := "---\napiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n    P: " + id + "\n"
	if _, _, err := ReadWhole([]byte(raw + env)); !errors.Is(err, ErrWholeSecretElsewhere) {
		t.Errorf("a key inside a registry's password, copied into an environment variable: %v, want ErrWholeSecretElsewhere", err)
	}
}

// What is read of a machine for a config import passes the check of an
// intent's text first, and any refusal stops the read, not only one for a
// private key: else a registry's password in a containerd fragment would
// leave the cluster.
func TestAConfigurationTheCheckRefusesIsNotRead(t *testing.T) {
	raw := string(generatedConfig(t, machine.TypeControlPlane))
	fragment := func(content string) string {
		return raw + "---\napiVersion: v1alpha1\nkind: " + criFragmentKind + "\nname: 20-registry\ncontent: |\n    " + strings.ReplaceAll(content, "\n", "\n    ") + "\n"
	}
	if _, _, err := ReadWhole([]byte(fragment("[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false"))); err != nil {
		t.Fatalf("a fragment without a credential is not read, so this test proves nothing: %v", err)
	}
	const password = "fragment-password-41"
	text, _, err := ReadWhole([]byte(fragment("[plugins.\"io.containerd.cri.v1.images\".registry.configs.\"r.example.invalid\".auth]\n  password = \"" + password + "\"")))
	if err == nil {
		t.Errorf("a registry password in a containerd fragment leaves the cluster: %v", strings.Contains(text, password))
	}
}
