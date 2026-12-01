//go:build stand

package attach

// The scan for the cluster's key material, run by the end-to-end stand
// test on what the run leaves: the hub's store files and log, the agent's
// log, what minosctl printed and what the API answered. The keys are read
// once, at the start, from the owner's side: the machine configuration of a
// control plane machine, read with the stand's own talosconfig. They are
// held in memory only. Nothing here prints, writes or returns a key or a
// part of one: a hit is reported by the kind of key and the form it was
// found in.
//
// Each key is looked for in several forms, so that a copy that was
// re-encoded on its way is found as well:
//
//   - as the configuration holds it (for a key: base64 of the PEM text);
//   - for a key: the PEM text, its body on one line (base64 of the DER),
//     the DER itself, the DER in hex, and windows of 16 characters of the
//     body and of 16 bytes of the DER (32 hex characters) from its second
//     half, each chosen inside one line of the PEM body and never one that
//     the matching certificate also holds;
//   - for a token or a secret: the value, its base64 and hex, the bytes it
//     decodes to when it is base64 (and their hex), and its last 16
//     characters.

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// keyNeedle is one form of one key. kind and form are what a hit reports;
// value is never printed.
type keyNeedle struct {
	kind, form string
	value      []byte
}

// keyWindow is the length of a window of a key's text.
const keyWindow = 16

// keyPlace is where a document of a machine configuration holds a key: the
// document's kind ("" for the v1alpha1 document) and the path in it. A
// path element "*" stands for every element of a list.
type keyPlace struct {
	doc  string
	path []string
}

// clusterKeyPaths are the places in the configuration of a control plane
// machine that hold the cluster's keys: Talos 1.13 keeps them in the
// v1alpha1 document, Talos 1.14 moved most of them to documents of their
// own. required: the scan refuses to run without it, since a scan that
// looks for nothing proves nothing.
var clusterKeyPaths = []struct {
	kind     string
	pem      bool
	required bool
	places   []keyPlace
}{
	{"the Talos API CA key", true, true, []keyPlace{{"", []string{"machine", "ca", "key"}}}},
	{"the Kubernetes CA key", true, true, []keyPlace{
		{"", []string{"cluster", "ca", "key"}},
		{"KubeAPIServerCAConfig", []string{"issuingCA", "key"}}}},
	{"the aggregator CA key", true, false, []keyPlace{
		{"", []string{"cluster", "aggregatorCA", "key"}},
		{"KubeAggregatorCAConfig", []string{"issuingCA", "key"}}}},
	{"the service account key", true, true, []keyPlace{
		{"", []string{"cluster", "serviceAccount", "key"}},
		{"KubeServiceAccountConfig", []string{"issuer", "privateKey"}}}},
	{"the etcd CA key", true, true, []keyPlace{{"", []string{"cluster", "etcd", "ca", "key"}}}},
	{"the cluster secret", false, true, []keyPlace{
		{"", []string{"cluster", "secret"}},
		{"DiscoveryIdentityConfig", []string{"clusterSecret"}}}},
	{"the bootstrap token", false, true, []keyPlace{{"", []string{"cluster", "token"}}}},
	{"the machine token", false, false, []keyPlace{{"", []string{"machine", "token"}}}},
	{"the etcd encryption secret", false, false, []keyPlace{
		{"", []string{"cluster", "secretboxEncryptionSecret"}},
		{"", []string{"cluster", "aescbcEncryptionSecret"}},
		{"KubeEtcdEncryptionConfig", []string{"config", "resources", "*", "providers", "*", "secretbox", "keys", "*", "secret"}},
		{"KubeEtcdEncryptionConfig", []string{"config", "resources", "*", "providers", "*", "aescbc", "keys", "*", "secret"}}}},
}

// readClusterKeys reads the keys of the stand's cluster from the
// configuration of its first control plane machine and returns the forms to
// look for. It fails the test, without a value in its message, when the
// configuration cannot be read or a required key is not in it.
func readClusterKeys(t *testing.T, a *Access, facts *Facts) []keyNeedle {
	t.Helper()
	node := facts.controlPlanes()[0]
	out, err := a.talosctl(context.Background(), []string{node}, "get", "machineconfig", "v1alpha1", "-o", "json")
	if err != nil {
		t.Fatalf("the key scan: the configuration of %s cannot be read, so the scan cannot be built", node)
	}
	var answer machineConfigAnswer
	if json.Unmarshal(out, &answer) != nil {
		t.Fatalf("the key scan: the configuration of %s is not the answer talosctl gives", node)
	}
	needles, missing, err := keyNeedles(answer.Spec)
	if err != nil {
		t.Fatalf("the key scan: the configuration of %s: %v", node, err)
	}
	if len(missing) > 0 {
		t.Fatalf("the key scan: the configuration of %s has no %s: a scan without them proves nothing", node, strings.Join(missing, ", "))
	}
	kinds := map[string]bool{}
	for _, n := range needles {
		kinds[n.kind] = true
	}
	t.Logf("the key scan looks for %d forms of %d kinds of the cluster's key material", len(needles), len(kinds))
	return needles
}

// keyNeedles finds the keys in a machine configuration and returns their
// forms, and the required kinds it did not find. Its errors hold no value.
func keyNeedles(spec string) (needles []keyNeedle, missing []string, err error) {
	docs := map[string][]map[string]any{}
	dec := yaml.NewDecoder(strings.NewReader(spec))
	for {
		var d map[string]any
		if err := dec.Decode(&d); err == io.EOF {
			break
		} else if err != nil {
			return nil, nil, errSnapshotConfig
		}
		// The v1alpha1 document has no kind; every other one has.
		kind, _ := d["kind"].(string)
		docs[kind] = append(docs[kind], d)
	}
	if len(docs[""]) == 0 {
		return nil, nil, errNoV1Alpha1
	}
	for _, p := range clusterKeyPaths {
		found := false
		for _, place := range p.places {
			for _, doc := range docs[place.doc] {
				for _, v := range stringsAt(doc, place.path) {
					found = true
					if !p.pem {
						needles = append(needles, secretForms(p.kind, v)...)
						continue
					}
					forms, ok := pemForms(p.kind, v)
					if !ok {
						return nil, nil, &keyFormError{p.kind}
					}
					needles = append(needles, forms...)
				}
			}
		}
		if !found && p.required {
			missing = append(missing, p.kind)
		}
	}
	// The whole configuration, as a client would encode it to send or
	// store it.
	needles = append(needles,
		keyNeedle{"the machine configuration", "as talosctl gives it", []byte(spec)},
		keyNeedle{"the machine configuration", "in base64", []byte(strings.TrimRight(base64.StdEncoding.EncodeToString([]byte(spec)), "="))},
		keyNeedle{"the machine configuration", "in base64url", []byte(base64.RawURLEncoding.EncodeToString([]byte(spec)))})
	return needles, missing, nil
}

type keyFormError struct{ kind string }

func (e *keyFormError) Error() string {
	return e.kind + " is neither PEM nor base64 of PEM, so its forms cannot be built"
}

var errNoV1Alpha1 = &keyFormError{"the v1alpha1 document"}

// stringsAt returns the non-empty strings at path in doc; "*" in the path
// stands for every element of a list.
func stringsAt(doc map[string]any, path []string) []string {
	var walk func(cur any, path []string) []string
	walk = func(cur any, path []string) []string {
		if len(path) == 0 {
			if s, _ := cur.(string); strings.TrimSpace(s) != "" {
				return []string{strings.TrimSpace(s)}
			}
			return nil
		}
		if path[0] == "*" {
			list, _ := cur.([]any)
			var out []string
			for _, e := range list {
				out = append(out, walk(e, path[1:])...)
			}
			return out
		}
		m, _ := cur.(map[string]any)
		return walk(m[path[0]], path[1:])
	}
	return walk(doc, path)
}

// pemForms returns the forms of a key that the configuration holds as base64
// of PEM, or as PEM text. The whole key is looked for in each of its
// encodings; parts of it only where they are private: the key is parsed,
// and windows are taken over its private values (the seed of an Ed25519
// key, the scalar of an ECDSA key, the private exponent and primes of an
// RSA key), never over the public point or modulus that a certificate
// also holds. A key that does not parse is refused.
func pemForms(kind, value string) ([]keyNeedle, bool) {
	raw, ok := pemText(value)
	if !ok {
		return nil, false
	}
	block, _ := pem.Decode(raw)
	if block == nil {
		return nil, false
	}
	der := block.Bytes
	private, ok := privateValues(der)
	if !ok {
		return nil, false
	}
	body := base64.StdEncoding.EncodeToString(der)
	out := []keyNeedle{
		{kind, "as in the configuration", []byte(value)},
		{kind, "PEM", bytes.TrimSpace(raw)},
		{kind, "PEM body", []byte(body)},
	}
	out = append(out, byteForms(kind, "the DER", der)...)
	for _, p := range private {
		if len(p) < keyWindow {
			return nil, false
		}
		out = append(out, byteForms(kind, "its private value", p)...)
		for _, w := range [][]byte{p[:keyWindow], p[len(p)-keyWindow:]} {
			out = append(out, byteForms(kind, "16 bytes of its private value", w)...)
		}
		// Every 16 characters of the PEM body that encode private bytes
		// only: a piece of the key as a log would print it.
		at := bytes.Index(der, p)
		if at < 0 {
			continue
		}
		first := (at*8 + 5) / 6       // the first character all of whose bits are private
		last := ((at+len(p))*8)/6 - 1 // the last one
		for c := first; c+keyWindow-1 <= last; c++ {
			out = append(out, keyNeedle{kind, "16 characters of the PEM body over its private value", []byte(body[c : c+keyWindow])})
		}
	}
	return out, true
}

// privateValues parses a private key in the forms Talos writes (PKCS #8,
// SEC 1, PKCS #1) and returns its private values.
func privateValues(der []byte) ([][]byte, bool) {
	var key any
	var err error
	if key, err = x509.ParsePKCS8PrivateKey(der); err != nil {
		if key, err = x509.ParseECPrivateKey(der); err != nil {
			if key, err = x509.ParsePKCS1PrivateKey(der); err != nil {
				return nil, false
			}
		}
	}
	switch k := key.(type) {
	case ed25519.PrivateKey:
		return [][]byte{k.Seed()}, true
	case *ecdsa.PrivateKey:
		d, err := k.Bytes()
		if err != nil {
			return nil, false
		}
		return [][]byte{d}, true
	case *rsa.PrivateKey:
		out := [][]byte{k.D.Bytes()}
		for _, p := range k.Primes {
			out = append(out, p.Bytes())
		}
		return out, true
	}
	return nil, false
}

// byteForms returns the encodings of a run of bytes that a log or a store
// may hold: the bytes, hex in both cases, base64 standard and URL (with
// and without padding), and the decimal list Go's %v prints.
func byteForms(kind, what string, b []byte) []keyNeedle {
	return []keyNeedle{
		{kind, what, b},
		{kind, what + " in hex", []byte(hex.EncodeToString(b))},
		{kind, what + " in upper-case hex", []byte(strings.ToUpper(hex.EncodeToString(b)))},
		{kind, what + " in base64", []byte(strings.TrimRight(base64.StdEncoding.EncodeToString(b), "="))},
		{kind, what + " in base64url", []byte(base64.RawURLEncoding.EncodeToString(b))},
		{kind, what + " as a decimal list", []byte(fmt.Sprintf("%v", b))},
	}
}

// pemText returns the PEM text of a value that is either PEM text (the
// documents of Talos 1.14) or base64 of it (the v1alpha1 document).
func pemText(value string) ([]byte, bool) {
	if strings.HasPrefix(value, "-----BEGIN ") {
		return []byte(value), true
	}
	raw, err := base64.StdEncoding.DecodeString(value)
	return raw, err == nil
}

// secretForms returns the forms of a token or a secret.
func secretForms(kind, value string) []keyNeedle {
	out := byteForms(kind, "the value", []byte(value))
	if len(value) > keyWindow {
		out = append(out, keyNeedle{kind, "its last 16 characters", []byte(value[len(value)-keyWindow:])})
	}
	if raw, err := base64.StdEncoding.DecodeString(value); err == nil && len(raw) >= keyWindow {
		out = append(out, byteForms(kind, "the bytes it decodes to", raw)...)
	}
	return out
}

// scanKeys returns the kinds and forms of key material that data holds,
// one line each, sorted. It never returns a value.
func scanKeys(data []byte, needles []keyNeedle) []string {
	seen := map[string]bool{}
	for _, n := range needles {
		if len(n.value) > 0 && bytes.Contains(data, n.value) {
			seen[n.kind+" ("+n.form+")"] = true
		}
	}
	hits := make([]string, 0, len(seen))
	for h := range seen {
		hits = append(hits, h)
	}
	sort.Strings(hits)
	return hits
}

// plantedKey returns what the plant "keys" puts into the agent's log: 16
// characters of the PEM body of the Kubernetes CA key over its private
// scalar. It is held in memory
// only and never printed.
func plantedKey(t *testing.T, needles []keyNeedle) []byte {
	for _, n := range needles {
		if n.kind == "the Kubernetes CA key" && n.form == "16 characters of the PEM body over its private value" {
			return n.value
		}
	}
	t.Fatal("PLANT keys: the scan has no window of the Kubernetes CA key to plant")
	return nil
}

// TestKeyScan holds the scan to cases where the answer is known; it needs
// no stand. The keys are made in the test and are of no cluster.
func TestKeyScan(t *testing.T) {
	b64 := func(b []byte) string { return base64.StdEncoding.EncodeToString(b) }
	indent := func(b []byte) string { return strings.ReplaceAll(strings.TrimSpace(string(b)), "\n", "\n    ") }

	// An Ed25519 key in PKCS #8, as Talos writes its API CA key.
	_, edKey, _ := ed25519.GenerateKey(rand.Reader)
	edDER, _ := x509.MarshalPKCS8PrivateKey(edKey)
	edPEM := pem.EncodeToMemory(&pem.Block{Type: "ED25519 PRIVATE KEY", Bytes: edDER})
	// A P-256 key in SEC 1 with its own certificate, as the Kubernetes and
	// etcd CAs of Talos 1.14.
	ecKey, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	ecDER, _ := x509.MarshalECPrivateKey(ecKey)
	ecPEM := pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: ecDER})
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kubernetes"}, NotBefore: time.Now(), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true}
	certDER, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &ecKey.PublicKey, ecKey)
	if err != nil {
		t.Fatal(err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: certDER})
	ecPub, _ := x509.MarshalPKIXPublicKey(&ecKey.PublicKey)
	// An RSA key in PKCS #1, as a service account key.
	rsaKey, _ := rsa.GenerateKey(rand.Reader, 2048)
	rsaPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(rsaKey)})
	rsaPub, _ := x509.MarshalPKIXPublicKey(&rsaKey.PublicKey)
	secret := bytes.Repeat([]byte{0x11, 0x22, 0x33, 0x44}, 8)

	// The form of Talos 1.13: everything in the v1alpha1 document, keys as
	// base64 of PEM.
	spec113 := "version: v1alpha1\nmachine:\n  token: abcdef.0123456789abcdef\n  ca:\n    crt: " + b64(certPEM) + "\n    key: " + b64(edPEM) +
		"\ncluster:\n  secret: " + b64(secret) + "\n  token: ghijkl.fedcba9876543210" +
		"\n  ca:\n    crt: " + b64(certPEM) + "\n    key: " + b64(ecPEM) +
		"\n  serviceAccount:\n    key: " + b64(rsaPEM) + "\n  etcd:\n    ca:\n      key: " + b64(ecPEM) + "\n"
	// The form of Talos 1.14: most keys in documents of their own, as PEM.
	spec114 := "version: v1alpha1\nmachine:\n  token: abcdef.0123456789abcdef\n  ca:\n    key: " + b64(edPEM) +
		"\ncluster:\n  token: ghijkl.fedcba9876543210\n  etcd:\n    ca:\n      key: " + b64(ecPEM) +
		"\n---\napiVersion: v1alpha1\nkind: KubeAPIServerCAConfig\nissuingCA:\n  cert: |\n    " + indent(certPEM) + "\n  key: |\n    " + indent(ecPEM) +
		"\n---\napiVersion: v1alpha1\nkind: KubeServiceAccountConfig\nissuer:\n  privateKey: |\n    " + indent(rsaPEM) +
		"\n---\napiVersion: v1alpha1\nkind: DiscoveryIdentityConfig\nclusterSecret: " + b64(secret) +
		"\n---\napiVersion: v1alpha1\nkind: KubeEtcdEncryptionConfig\nconfig:\n  resources:\n    - providers:\n        - secretbox:\n            keys:\n              - name: k\n                secret: " + b64(bytes.Repeat([]byte{0x99, 0x88, 0x77, 0x66}, 8)) + "\n"

	for form, spec := range map[string]string{"1.13": spec113, "1.14": spec114} {
		needles, missing, err := keyNeedles(spec)
		if err != nil || len(missing) > 0 {
			t.Fatalf("%s: keyNeedles: %v, missing %v", form, err, missing)
		}
		ecScalar, _ := ecKey.Bytes()
		ecBody := b64(ecDER)
		for name, c := range map[string]struct {
			data string
			want string // a part of a hit, or "" for none
		}{
			"nothing":                    {"a log with nothing in it\n", ""},
			"the certificate, every way": {string(certPEM) + b64(certPEM) + string(certDER) + hex.EncodeToString(certDER) + b64(certDER) + strings.ToUpper(hex.EncodeToString(certDER)), ""},
			"the public keys":            {string(ecPub) + b64(ecPub) + hex.EncodeToString(ecPub) + string(rsaPub) + b64(rsaPub) + hex.EncodeToString(rsaPub) + string(edKey.Public().(ed25519.PublicKey)), ""},
			"the PEM":                    {"x" + string(ecPEM) + "y", "the etcd CA key (PEM)"},
			"the bare scalar":            {string(ecScalar), "the etcd CA key (its private value)"},
			"the scalar in hex":          {"d=" + hex.EncodeToString(ecScalar), "the etcd CA key (its private value in hex)"},
			"the scalar in base64":       {b64(ecScalar), "the etcd CA key (its private value in base64)"},
			"the scalar as a list":       {fmt.Sprintf("%v", ecScalar), "the etcd CA key (its private value as a decimal list)"},
			"the Ed25519 seed in hex":    {hex.EncodeToString(edKey.Seed()), "the Talos API CA key (its private value in hex)"},
			"an RSA prime in base64url":  {base64.RawURLEncoding.EncodeToString(rsaKey.Primes[0].Bytes()), "the service account key (its private value in base64url)"},
			"16 characters of the PEM":   {"msg=" + string(plantedKey(t, needles)) + "\n", "the Kubernetes CA key (16 characters of the PEM body over its private value)"},
			"16 characters, the scalar":  {ecBody[12:28], "(16 characters of the PEM body over its private value)"},
			"the token's secret part":    {`"token":"x.fedcba9876543210"`, "the bootstrap token (its last 16 characters)"},
			"the secret in upper hex":    {strings.ToUpper(hex.EncodeToString(secret)), "the cluster secret (the bytes it decodes to in upper-case hex)"},
			"the whole configuration":    {base64.StdEncoding.EncodeToString([]byte(spec)), "the machine configuration (in base64)"},
		} {
			hits := scanKeys([]byte(c.data), needles)
			switch {
			case c.want == "" && len(hits) > 0:
				t.Errorf("%s, %s: %v, want none", form, name, hits)
			case c.want != "" && !containsPart(hits, c.want):
				t.Errorf("%s, %s: %v, want one with %q", form, name, hits, c.want)
			}
		}
	}
	if _, missing, _ := keyNeedles(strings.Replace(spec113, "  token: ghijkl.fedcba9876543210", "", 1)); len(missing) != 1 || missing[0] != "the bootstrap token" {
		t.Errorf("a configuration without the bootstrap token: missing %v", missing)
	}
	if _, _, err := keyNeedles(strings.Replace(spec113, "    key: "+b64(edPEM), "    key: not-base64", 1)); err == nil {
		t.Error("a key that is not PEM or base64 of PEM was taken")
	}
	if _, _, err := keyNeedles(strings.Replace(spec113, "    key: "+b64(edPEM), "    key: "+b64(certPEM), 1)); err == nil {
		t.Error("a certificate in the place of a key was taken: its private values cannot be found")
	}
}

func containsPart(list []string, part string) bool {
	for _, s := range list {
		if strings.Contains(s, part) {
			return true
		}
	}
	return false
}
