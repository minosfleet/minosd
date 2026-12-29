package intent

import (
	"encoding/base64"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/siderolabs/talos/pkg/machinery/config/types/cri"
)

// What the hub recognises as a secret in an intent's text, besides the
// fields Talos itself redacts (intent.go): a private key. Everything else
// the owner writes, free-form fields included, is the owner's text and is
// kept as written; only operators and admins of the cluster read it back.

// pemStart is the start of every PEM block.
const pemStart = "-----BEGIN"

// pemEnd closes a PEM block's header line.
const pemEnd = "-----"

// publicPEM are the PEM block types, written without spaces, that carry
// nothing secret: certificates, requests, revocation lists, public keys and
// signatures. Every other type, a private key of any form among them
// ("PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY", "OPENSSH PRIVATE
// KEY", "ENCRYPTED PRIVATE KEY", "PGP PRIVATE KEY BLOCK"), and a header the
// hub cannot read to its end, is refused: what the hub cannot decide it
// takes for a key.
var publicPEM = map[string]bool{
	"CERTIFICATE":           true,
	"TRUSTEDCERTIFICATE":    true,
	"X509CRL":               true,
	"CERTIFICATEREQUEST":    true,
	"NEWCERTIFICATEREQUEST": true,
	"PUBLICKEY":             true,
	"RSAPUBLICKEY":          true,
	"PKCS7":                 true,
	"CMS":                   true,
	"PGPPUBLICKEYBLOCK":     true,
	"PGPSIGNATURE":          true,
}

// maxPEMType bounds how far after pemStart the end of a header is looked
// for; the longest public type is well inside it.
const maxPEMType = 64

// pemBase64 are the parts of the base64 text of pemStart that do not
// depend on what comes before it: one for each of the three alignments a
// text can start at, with the number of base64 characters between the
// start of the encoded quantum and the part.
var pemBase64 = func() []struct {
	form string
	back int
} {
	var out []struct {
		form string
		back int
	}
	for k := range 3 {
		buf := append(make([]byte, k), pemStart...)
		enc := base64.StdEncoding.EncodeToString(buf)
		// Character i holds bits [6i, 6i+6) of buf; keep those that lie
		// wholly inside pemStart.
		var b strings.Builder
		first := -1
		for i := 0; i < len(enc); i++ {
			if 6*i >= 8*k && 6*i+6 <= 8*len(buf) {
				if first < 0 {
					first = i
				}
				b.WriteByte(enc[i])
			}
		}
		out = append(out, struct {
			form string
			back int
		}{b.String(), first})
	}
	return out
}()

// squeeze is a text without whitespace and format characters (a zero-width
// space): a reader of the text does not see them, and a key broken over
// lines or by them is still a key. A byte that is not UTF-8 is kept as
// it is (strings.Map would make every such byte one rune, and two
// unrelated binaries equal).
func squeeze(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		if r == utf8.RuneError && n == 1 {
			b.WriteByte(s[i])
		} else if !unicode.IsSpace(r) && !unicode.Is(unicode.Cf, r) {
			b.WriteString(s[i : i+n])
		}
		i += n
	}
	return b.String()
}

// privateKeyAt returns the offsets in a squeezed text where a private key
// starts: a PEM block whose type is not public (publicPEM), or the base64 of
// one in any alignment, or a base64 run whose decoding holds either (a
// kubeconfig's client-key-data in a Secret's data). A base64 run that has
// the form of pemStart and that the hub cannot decode to a public header
// counts as a key.
func privateKeyAt(q string) []int {
	out := privateKeyAtOnce(q)
	for start := 0; start < len(q); {
		if !base64Char(q[start]) {
			start++
			continue
		}
		end := start
		for end < len(q) && base64Char(q[end]) {
			end++
		}
		for end < len(q) && q[end] == '=' {
			end++
		}
		if end-start >= minNestedRun {
			for a := range 4 {
				run := q[start+a : end]
				run = run[:len(run)/4*4]
				// What decodes before an error counts: a run may end in more
				// "=" than its padding (a line of them under the value).
				b, _ := base64.StdEncoding.DecodeString(run)
				if len(privateKeyAtOnce(squeeze(string(b)))) > 0 {
					out = append(out, start)
					break
				}
			}
		}
		start = end
	}
	return out
}

// minNestedRun is the shortest base64 run decoded once more: shorter runs
// cannot hold the base64 of the base64 of pemStart (16 characters, 24
// encoded again).
const minNestedRun = 24

// privateKeyAtOnce is privateKeyAt without decoding base64 runs.
func privateKeyAtOnce(q string) []int {
	var out []int
	for from := 0; ; {
		i := strings.Index(q[from:], pemStart)
		if i < 0 {
			break
		}
		at := from + i
		if !publicHeader(q[at+len(pemStart):]) {
			out = append(out, at)
		}
		from = at + len(pemStart)
	}
	for _, f := range pemBase64 {
		for from := 0; ; {
			i := strings.Index(q[from:], f.form)
			if i < 0 {
				break
			}
			at := from + i
			if !publicBase64(q, at-f.back) {
				out = append(out, at)
			}
			from = at + len(f.form)
		}
	}
	return out
}

// hasPrivateKey reports whether a text holds a private key by the forms of
// privateKeyAt.
func hasPrivateKey(s string) bool { return len(privateKeyAt(squeeze(s))) > 0 }

// publicHeader reports whether the rest of a PEM header, after pemStart and
// without whitespace, ends within maxPEMType in a public type.
func publicHeader(rest string) bool {
	end := strings.Index(rest[:min(len(rest), maxPEMType+len(pemEnd))], pemEnd)
	if end < 0 {
		return false
	}
	return publicPEM[rest[:end]]
}

// publicBase64 decodes the base64 run that starts at start (the start of the
// quantum that holds pemStart) and reports whether it shows a PEM header of
// a public type. A start outside the text, a run that does not decode, or a
// header cut short is not public.
func publicBase64(q string, start int) bool {
	if start < 0 {
		return false
	}
	end, padded := start, false
	for end < len(q) && end-start < 4*((len(pemStart)+maxPEMType+len(pemEnd)+2)/3+2) {
		c := q[end]
		if c == '=' {
			padded = true
		} else if padded || !base64Char(c) {
			break
		}
		end++
	}
	run := q[start:end]
	run = run[:len(run)/4*4]
	b, err := base64.StdEncoding.DecodeString(run)
	if err != nil {
		return false
	}
	i := strings.Index(string(b), pemStart)
	if i < 0 || i > 2 {
		return false
	}
	return publicHeader(squeeze(string(b[i+len(pemStart):])))
}

func base64Char(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '+' || c == '/'
}

// echoable reports whether a map key, a kind or a name may be repeated in a
// refusal or a path: it holds no private key.
func echoable(s string) bool { return !hasPrivateKey(s) }

// secretDocuments are document kinds refused whole: they exist to carry a
// secret (a registry's credentials). A registry's TLS is not one: its
// authority and its settings are no secret, and its client's key is refused
// as the field Talos redacts.
var secretDocuments = map[string]bool{
	cri.RegistryAuthConfig: true,
}

// redactedFields are the fields, per document kind, that Talos's own
// redaction changes, as field names from the document's top ("*": any map
// key; list elements are not counted), and the untyped fields Talos redacts
// inside. Check does not read this list: it refuses what the machinery's
// redaction changes in the text itself. A removal reads it, because a
// removal has no value to redact: it is refused at such a field and above
// one. TestRedactedFieldsAreTheMachinerys holds it against the machinery.
var redactedFields = map[string][][]string{
	"v1alpha1": {
		{"cluster", "aescbcEncryptionSecret"},
		{"cluster", "aggregatorCA", "key"},
		{"cluster", "ca", "key"},
		{"cluster", "etcd", "ca", "key"},
		{"cluster", "secret"},
		{"cluster", "secretboxEncryptionSecret"},
		{"cluster", "serviceAccount", "key"},
		{"cluster", "token"},
		{"machine", "ca", "key"},
		{"machine", "network", "interfaces", "vip", "equinixMetal", "apiToken"},
		{"machine", "network", "interfaces", "vip", "hcloud", "apiToken"},
		{"machine", "network", "interfaces", "vlans", "vip", "equinixMetal", "apiToken"},
		{"machine", "network", "interfaces", "vlans", "vip", "hcloud", "apiToken"},
		{"machine", "network", "interfaces", "wireguard", "privateKey"},
		{"machine", "registries", "config", "*", "auth", "auth"},
		{"machine", "registries", "config", "*", "auth", "identityToken"},
		{"machine", "registries", "config", "*", "auth", "password"},
		{"machine", "registries", "config", "*", "tls", "clientIdentity", "key"},
		{"machine", "systemDiskEncryption", "ephemeral", "keys", "static", "passphrase"},
		{"machine", "systemDiskEncryption", "state", "keys", "static", "passphrase"},
		{"machine", "token"},
	},
	"DiscoveryIdentityConfig":         {{"clusterSecret"}},
	"BGPInstanceConfig":               {{"neighbors", "authPassword"}},
	"EtcdCAConfig":                    {{"issuingCA", "key"}},
	"InlineDataVolumeConfig":          {{"files", "*", "contents"}, {"files", "*", "mode"}},
	"KubeAuthenticationWebhookConfig": {{"kubeconfig"}},
	"KubeAuthorizerConfig":            {{"kubeconfig"}},
	"KubeCredentialProviderConfig":    {{"configFiles", "content"}},
	"VirtualMachineConfig":            {{"guest", "cloudInit", "userData"}},
	"HCloudVIPConfig":                 {{"apiToken"}},
	"KubeAPIServerCAConfig":           {{"issuingCA", "key"}},
	"KubeAggregatorCAConfig":          {{"issuingCA", "key"}},
	"KubeServiceAccountConfig":        {{"issuer", "privateKey"}},
	"RegistryAuthConfig":              {{"auth"}, {"identityToken"}, {"password"}},
	"RegistryTLSConfig":               {{"clientIdentity", "key"}},
	"RawVolumeConfig":                 {{"encryption", "keys", "static", "passphrase"}},
	"SideroLinkConfig":                {{"apiUrl"}, {"uniqueToken"}},
	"SwapVolumeConfig":                {{"encryption", "keys", "static", "passphrase"}},
	"UserVolumeConfig":                {{"encryption", "keys", "static", "passphrase"}},
	"VolumeConfig":                    {{"encryption", "keys", "static", "passphrase"}},
	"WireguardConfig":                 {{"peers", "presharedKey"}, {"privateKey"}},
	// Untyped: Talos redacts the keys of the encryption configuration inside.
	"KubeEtcdEncryptionConfig": {{"config"}},
}

// identityFields are the fields, per document kind, that make a cluster's
// identity and authority without being secret: its certificate authorities
// (their certificates beside their keys), the authorities it accepts, the
// service-account issuer, its id, its name and its endpoint, and a
// machine's type. A removal is refused there, above
// one and under one, as at a field Talos redacts: deleting one would break
// the cluster's trust, and minosd never takes over a cluster's authorities.
// TestIdentityFieldsExist holds them to the machinery.
var identityFields = map[string][][]string{
	"v1alpha1": {
		{"machine", "ca"},
		{"machine", "acceptedCAs"},
		{"cluster", "id"},
		{"cluster", "ca"},
		{"cluster", "acceptedCAs"},
		{"cluster", "aggregatorCA"},
		{"cluster", "serviceAccount"},
		{"cluster", "etcd", "ca"},
		{"cluster", "clusterName"},
		{"cluster", "controlPlane", "endpoint"},
		{"machine", "type"},
	},
	"KubeAPIServerCAConfig":    {{"issuingCA"}, {"acceptedCAs"}},
	"KubeAggregatorCAConfig":   {{"issuingCA"}, {"acceptedCAs"}},
	"EtcdCAConfig":             {{"issuingCA"}, {"acceptedCAs"}},
	"KubeServiceAccountConfig": {{"issuer"}, {"accepted"}},
	"DiscoveryIdentityConfig":  {{"clusterID"}},
	"KubeClusterConfig":        {{"clusterName"}, {"endpoint"}},
}

// nearRedacted reports whether field names from a document's top are one of
// redactedFields or identityFields of its kind, lie above one, or lie under
// one.
func nearRedacted(kind string, names []string) bool {
	for _, want := range append(slices.Clone(redactedFields[kind]), identityFields[kind]...) {
		n := min(len(want), len(names))
		match := true
		for i := range n {
			if want[i] != "*" && want[i] != names[i] {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// scanRaw refuses the text at its line for what YAML would read otherwise
// than this scan, and every private key of the whole text, comments and what
// follows "..." included, at the line where it starts, also when it is
// broken over lines.
func (c *checker) scanRaw(text string) {
	// The text is valid UTF-8, without a byte-order mark, and only "\n"
	// and "\r\n" end a line. Any other line break (a lone "\r", U+0085,
	// U+2028, U+2029), a byte-order mark, a control character or a byte that
	// is not UTF-8 refuses the text at its line: YAML would read text or
	// lines this scan does not see.
	line := 1
	for i := 0; i < len(text); {
		r, size := utf8.DecodeRuneInString(text[i:])
		switch {
		case r == utf8.RuneError && size <= 1,
			r == '\r' && (i+1 >= len(text) || text[i+1] != '\n'),
			r == '\u0085', r == '\u2028', r == '\u2029', r == '\uFEFF',
			r < 0x20 && r != '\t' && r != '\n' && r != '\r',
			r >= 0x7f && r <= 0x9f:
			c.refuse(line, "", ReasonNotYaml)
			return
		case r == '\n':
			line++
		}
		i += size
	}
	// The text squeezed, with the line of each byte kept.
	var squeezed strings.Builder
	var lineOfByte []int
	line = 1
	for _, r := range text {
		switch {
		case r == '\n':
			line++
			continue
		case unicode.IsSpace(r) || unicode.Is(unicode.Cf, r):
			continue
		}
		n, _ := squeezed.WriteRune(r)
		for range n {
			lineOfByte = append(lineOfByte, line)
		}
	}
	seen := map[int]bool{}
	for _, at := range privateKeyAt(squeezed.String()) {
		if l := lineOfByte[at]; !seen[l] {
			seen[l] = true
			c.refuse(l, "", ReasonKeyMaterial)
		}
	}
}

// ScanRaw refuses a text as every check does before it reads the text as
// YAML: a character YAML would read and the scan not, and key material
// anywhere, in any form the scan knows. It is the whole check for text that
// is not Talos configuration (the file of a cluster description), in the
// order of the text and at most MaxRefused parts.
func ScanRaw(text string) []Part {
	c := checker{redact: TalosRedaction}
	c.scanRaw(text)
	parts := make([]Part, 0, len(c.refused))
	for _, r := range c.refused {
		parts = append(parts, r.Part)
	}
	if len(parts) > MaxRefused {
		parts = parts[:MaxRefused]
	}
	return parts
}

// HoldsKeyMaterial says whether a decoded value holds a private key: a PEM
// block of a private key or its base64, as the intent refuses it.
func HoldsKeyMaterial(s string) bool { return hasPrivateKey(s) }
