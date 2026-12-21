package intent

import (
	"encoding/base64"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"go.yaml.in/yaml/v3"
)

// The fuzz targets of what the hub and the agent take from others as text:
// an owner's intent, its settings form, and the configuration a machine
// holds. Their seeds run in every "go test"; "make fuzz" searches beyond
// them. What a target holds is judged by plainKey and redactedByTalos
// below, which share no code with the checks they judge.

// plainPrivateKey is the header of a private key's PEM block, its spaces
// removed.
var plainPrivateKey = regexp.MustCompile(`-----BEGIN[A-Z0-9]*PRIVATEKEY(BLOCK)?-----`)

// plainKey says whether a reader of s would find a private key: its PEM
// header as written, spaces aside, or in the base64 (standard or URL, with
// padding or without) that the whole of s is, two layers deep.
func plainKey(s string) bool { return plainKeyIn(s, 2) }

func plainKeyIn(s string, layers int) bool {
	q := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	if plainPrivateKey.MatchString(q) {
		return true
	}
	if layers == 0 {
		return false
	}
	q = strings.TrimRight(q, "=")
	for _, enc := range []*base64.Encoding{base64.RawStdEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(q); err == nil && plainKeyIn(string(b), layers-1) {
			return true
		}
	}
	return false
}

// eachNode gives every node of a stream of YAML documents to visit; false
// when the stream is not YAML.
func eachNode(text string, visit func(n *yaml.Node)) bool {
	dec := yaml.NewDecoder(strings.NewReader(text))
	var walk func(n *yaml.Node)
	walk = func(n *yaml.Node) {
		visit(n)
		for _, c := range n.Content {
			walk(c)
		}
	}
	for {
		var doc yaml.Node
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return true
		}
		if err != nil {
			return false
		}
		walk(&doc)
	}
}

// keyInYAML is a private key a reader of the YAML text finds in a value, a
// key's name or a comment: its line, or 0.
func keyInYAML(text string) int {
	line := 0
	eachNode(text, func(n *yaml.Node) {
		if plainKey(n.Value) || plainKey(n.HeadComment) || plainKey(n.LineComment) || plainKey(n.FootComment) {
			line = max(n.Line, 1)
		}
	})
	return line
}

// redactedByTalos are the values of a configuration that Talos's own
// redaction changes, by path; ok is false for a text Talos does not load.
func redactedByTalos(text []byte) (values []string, ok bool) {
	loaded, err := configloader.NewFromBytes(text, configloader.WithNoValidation())
	if err != nil {
		return nil, false
	}
	before, err := loaded.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, false
	}
	after, err := loaded.RedactSecrets("Redacted0by0the0test").EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		return nil, false
	}
	b, a := scalarsByPath(string(before)), scalarsByPath(string(after))
	for path, v := range b {
		if now, still := a[path]; still && now != v && v != "" {
			values = append(values, v)
		}
	}
	return values, true
}

func scalarsByPath(text string) map[string]string {
	out := map[string]string{}
	var walk func(n *yaml.Node, at string)
	walk = func(n *yaml.Node, at string) {
		if n.Kind == yaml.ScalarNode {
			out[at] = n.Value
		}
		for i, c := range n.Content {
			walk(c, at+"/"+strconv.Itoa(i))
		}
	}
	dec := yaml.NewDecoder(strings.NewReader(text))
	for i := 0; ; i++ {
		var doc yaml.Node
		if dec.Decode(&doc) != nil {
			return out
		}
		walk(&doc, strconv.Itoa(i))
	}
}

// addCorpus adds the configurations and patches of testdata/corpus.
func addCorpus(f *testing.F, add func(text string)) {
	f.Helper()
	files, err := filepath.Glob(filepath.Join("testdata", "corpus", "*.yaml"))
	if err != nil || len(files) == 0 {
		f.Fatal("no corpus", err)
	}
	for _, name := range files {
		b, err := os.ReadFile(name)
		if err != nil {
			f.Fatal(err)
		}
		add(string(b))
	}
}

// fuzzKeyTypes are the PEM types of private keys the text of the detector
// names.
var fuzzKeyTypes = []string{"PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY", "OPENSSH PRIVATE KEY", "ENCRYPTED PRIVATE KEY", "PGP PRIVATE KEY BLOCK"}

// writtenKey is a private key of type typ in one of the forms the detector
// claims to know: as it is, its base64 of either alphabet with and without
// padding, and the base64 of that base64; broken into lines of width
// characters (0: not broken), the lines ended by a zero-width space too
// when unseen.
func writtenKey(typ, form, width uint8, unseen bool) string {
	name := fuzzKeyTypes[int(typ)%len(fuzzKeyTypes)]
	s := "-----BEGIN " + name + "-----\nMHcCAQEEIBkg4LVWM9nuwNSk3yBxLzTLmVdW\n-----END " + name + "-----\n"
	switch form % 7 {
	case 1:
		s = base64.StdEncoding.EncodeToString([]byte(s))
	case 2:
		s = base64.RawStdEncoding.EncodeToString([]byte(s))
	case 3:
		s = base64.URLEncoding.EncodeToString([]byte(s))
	case 4:
		s = base64.StdEncoding.EncodeToString([]byte(base64.StdEncoding.EncodeToString([]byte(s))))
	case 5:
		s = base64.RawStdEncoding.EncodeToString([]byte(base64.RawStdEncoding.EncodeToString([]byte(s))))
	case 6:
		// A Secret's data: a kubeconfig whose client-key-data is base64.
		s = base64.StdEncoding.EncodeToString([]byte("client-key-data: " + base64.StdEncoding.EncodeToString([]byte(s)) + "\n"))
	}
	if width == 0 {
		return s
	}
	end := "\n"
	if unseen {
		end = "\u200b\n"
	}
	var b strings.Builder
	for i := 0; i < len(s); i += int(width) {
		b.WriteString(s[i:min(i+int(width), len(s))] + end)
	}
	return b.String()
}

// FuzzPrivateKeyInText plants a private key between two texts and holds
// that the detector finds it, whatever stands around it.
func FuzzPrivateKeyInText(f *testing.F) {
	for form := range uint8(7) {
		f.Add("", "", uint8(0), form, uint8(0), false)
		f.Add("    ", "\n", uint8(1), form, uint8(64), false)
		f.Add("abc/", "xyz", uint8(2), form, uint8(7), true)
		f.Add("-----BEGIN CERTIFICATE-----\nMIIB\n-----END CERTIFICATE-----\n", "", uint8(3), form, uint8(0), false)
		// A line of "=" under a value, as a heading is underlined.
		f.Add("data: ", "\n====\n", uint8(4), form, uint8(0), false)
		f.Add("data: ", "\n=\n", uint8(5), form, uint8(0), false)
	}
	f.Fuzz(func(t *testing.T, before, after string, typ, form, width uint8, unseen bool) {
		text := before + writtenKey(typ, form, width, unseen) + after
		if !HoldsKeyMaterial(text) {
			t.Fatalf("a private key is not found: type %d, form %d, width %d, between %q and %q", typ%6, form%7, width, before, after)
		}
	})
}

// FuzzCheck holds what the hub promises of a text it keeps: no private key
// in any value, key name or comment, and nothing Talos would redact; and of
// a refusal: at most MaxRefused parts, none quoting a key.
func FuzzCheck(f *testing.F) {
	addCorpus(f, func(text string) {
		for form := range uint8(3) {
			f.Add(text, form)
		}
	})
	for _, text := range []string{
		"machine:\n  sysctls:\n    vm.x: \"1\"\n",
		"machine:\n  token: abcdef.0123456789abcdef\n",
		"machine:\n  env:\n    K: \"\\x2d----BEGIN PRIVATE KEY-----\"\n",
		"machine:\n  files:\n    - path: /k\n      content: !!binary LS0tLS1CRUdJTiBQUklWQVRFIEtFWS0tLS0t\n",
		"apiVersion: v1alpha1\nkind: WireguardConfig\nname: wg0\nprivateKey: \"\"\n",
		"machine: &a\n  nodeLabels:\n    a: b\ncluster: *a\n",
		"machine:\n  nodeLabels:\n    a:\n      $patch: delete\n",
		"# -----BEGIN PRIVATE KEY-----\nmachine:\n  sysctls:\n    vm.x: \"1\"\n",
		"machine:\n  sysctls:\n    vm.x: \"1\"\n...\n# -----BEGIN PRIVATE KEY-----\n",
		"# a comment alone\n", "---\n---\n", "- op: add\n  path: /machine/token\n  value: x\n",
		secretDocs,
	} {
		for form := range uint8(3) {
			f.Add(text, form)
		}
	}
	f.Fuzz(func(t *testing.T, text string, form uint8) {
		check := []func(string, Redaction) ([]Path, []Refusal){CheckDetailedWith, CheckWholeDetailedWith, CheckWholeLayerDetailedWith}[form%3]
		paths, refused := check(text, TalosRedaction)
		if len(paths) > 0 && len(refused) > 0 {
			t.Fatal("paths and refusals at once")
		}
		if len(paths) > MaxPaths || len(refused) > MaxRefused {
			t.Fatalf("%d paths, %d refusals", len(paths), len(refused))
		}
		for _, r := range refused {
			if r.Part.Line < 1 {
				t.Fatalf("line %d", r.Part.Line)
			}
			if (r.Part.Path != nil && plainKey(*r.Part.Path)) || plainKey(r.Document) {
				t.Fatal("a refusal quotes a private key")
			}
		}
		if len(refused) > 0 {
			return
		}
		if line := keyInYAML(text); line > 0 || plainKey(text) {
			t.Fatalf("a kept text holds a private key (line %d)", line)
		}
		if form%3 == 0 {
			if values, _ := redactedByTalos([]byte(text)); len(values) > 0 {
				t.Fatalf("a kept text holds %d values Talos redacts", len(values))
			}
		}
	})
}

// FuzzCheckSettings holds what the agent sends and the hub keeps of the
// settings form: the judged text is judged the same again, and holds no
// private key.
func FuzzCheckSettings(f *testing.F) {
	addCorpus(f, func(text string) { f.Add(text) })
	for _, text := range []string{
		"machine:\n  certSANs: !replace [a.example]\n  sysctls:\n    vm.x: !remove\n",
		"apiVersion: v1alpha1\nkind: DiscoveryServiceConfig\nname: default\n$patch: delete\n",
		"machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: pull\n          password: !kept\n",
		"cluster:\n  secret: c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0MTI=\n",
		"cluster: !remove\n",
		"# -----BEGIN PRIVATE KEY-----\nmachine:\n  sysctls:\n    vm.x: \"1\"\n",
		"machine:\n  env:\n    K: \"\\x2d----BEGIN PRIVATE KEY-----\"\n",
	} {
		f.Add(text)
	}
	f.Fuzz(func(t *testing.T, text string) {
		judged, why := CheckSettings(text, TalosRedaction)
		if why != "" {
			if judged != "" {
				t.Fatal("a refused text comes back")
			}
			return
		}
		if line := keyInYAML(judged); line > 0 || plainKey(judged) {
			t.Fatalf("kept settings hold a private key (line %d)", line)
		}
		if strings.TrimSpace(judged) == "" {
			return
		}
		again, why := CheckSettings(judged, TalosRedaction)
		if why != "" || again != judged {
			t.Fatalf("judged again: %q\nfirst:\n%s\nsecond:\n%s", why, judged, again)
		}
	})
}

// FuzzReadWhole holds what leaves a cluster in a config import: no value
// Talos redacts in the configuration read stands in any value of the text,
// and no private key.
func FuzzReadWhole(f *testing.F) {
	addCorpus(f, func(text string) { f.Add([]byte(text)) })
	f.Add([]byte(secretDocs))
	f.Add([]byte("version: v1alpha1\nmachine:\n  type: worker\n  token: abcdef.0123456789abcdef\n  env:\n    T: abcdef.0123456789abcdef\n"))
	f.Add([]byte("version: v1alpha1\nmachine:\n  type: worker\n  token: abcdef.0123456789abcdef\n  env:\n    T: YWJjZGVmLjAxMjM0NTY3ODlhYmNkZWY=\n"))
	f.Fuzz(func(t *testing.T, raw []byte) {
		text, _, err := ReadWhole(raw)
		if err != nil {
			if text != "" {
				t.Fatal("a refused read comes back")
			}
			return
		}
		if line := keyInYAML(text); line > 0 || plainKey(text) {
			t.Fatalf("the read holds a private key (line %d)", line)
		}
		secrets, _ := redactedByTalos(raw)
		eachNode(text, func(n *yaml.Node) {
			if n.Kind != yaml.ScalarNode {
				return
			}
			decoded, _ := base64.StdEncoding.DecodeString(n.Value)
			for _, s := range secrets {
				// A shorter value (a user name, a flag) would match by
				// chance.
				if len(s) >= minTakenValue && n.Tag != KeptTag && (strings.Contains(n.Value, s) || strings.Contains(string(decoded), s)) && !isMappingKey(text, n) {
					t.Fatalf("line %d of the read holds a value Talos redacts", n.Line)
				}
			}
		})
	})
}

// isMappingKey says whether n is a key's name in the text: ReadWhole judges
// values.
func isMappingKey(text string, n *yaml.Node) bool {
	is := false
	eachNode(text, func(m *yaml.Node) {
		if m.Kind == yaml.MappingNode {
			for i := 0; i < len(m.Content); i += 2 {
				is = is || (m.Content[i].Line == n.Line && m.Content[i].Column == n.Column)
			}
		}
	})
	return is
}
