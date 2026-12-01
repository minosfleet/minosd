package intent

import (
	"strings"
	"testing"
)

// TestReviewProbesOfTheNameRule: the probes of the review of the narrowed
// name rule. Each either refuses (for any reason) or passes; a probe that
// passes holds no credential by any form the hub claims to refuse (a
// number at a kernel parameter, a non-secret field of the machinery's
// typed structures, a duration).
func TestReviewProbesOfTheNameRule(t *testing.T) {
	ea := func(kv string) string { return "machine:\n  kubelet:\n    extraArgs:\n      " + kv + "\n" }
	an := func(kv string) string { return "machine:\n  nodeAnnotations:\n    " + kv + "\n" }
	ka := func(v string) string { return "machine:\n  install:\n    extraKernelArgs: [\"" + v + "\"]\n" }
	cm := func(c string) string { return "# " + c + "\nmachine:\n  kubelet:\n    image: a\n" }
	refuse := map[string]string{
		// A secret word across a change of case, or in upper case.
		"camel passWord":       an("passWord: hunter2"),
		"camel passPhrase":     an("passPhrase: hunter2"),
		"camel luksPassPhrase": an("luksPassPhrase: hunter2"),
		"PassWord":             an("PassWord: hunter2"),
		"TOKENs":               an("TOKENs: hunter2"),
		"KEYs":                 an("API_KEYs: hunter2"),
		"PASSWORDfile":         an("PASSWORDfile: hunter2"),
		"sEcret":               an("sEcret: hunter2"),
		"toKen":                an("toKen: hunter2"),
		"AUTHdata":             an("AUTHdata: hunter2"),
		"env PassWord=":        ka("PassWord=hunter2"),
		"env DB_PASSWORDs=":    ka("DB_PASSWORDs=hunter2"),
		"comment passWord":     cm("passWord: hunter2"),
		"query passWord":       an("u: https://h/p?passWord=hunter2"),
		"kelvin sign":          an("toKen: hunter2"),
		"zero width space":     an("pass​word: hunter2"),
		"flow quoted camel":    "machine: {nodeAnnotations: {\"pass\\u0057ord\": hunter2}}\n",
		"escaped key":          "machine:\n  nodeAnnotations:\n    \"pass\\x77ord\": hunter2\n",
		// authorization and its kin followed by a word the corpus does not need.
		"authorization-header":           an("authorization-header: Bearer abc123"),
		"x-authorization-header-value":   ea("x-authorization-header-value: abc123"),
		"authorizationHeader":            an("authorizationHeader: abc123"),
		"authorization-0":                an("authorization-0: abc123"),
		"authentication-string":          an("authentication-string: hunter2"),
		"authorized-x":                   an("authorized-x: hunter2"),
		"env authorization-bearer=":      ka("--authorization-bearer=abc123"),
		"comment authorization-header":   cm("authorization-header: Bearer abc123"),
		"comment Authorization-X":        cm("Authorization-X: Bearer abc123"),
		"query authorization_x":          an("u: https://h/p?authorization_x=abc123"),
		"authorization-mode and a token": an("authorization-mode-token: abc123"),
		"authorization-webhookey":        an("authorization-webhookey: abc"),
		"authorization-alwaysecret":      an("authorization-alwaysecret: abc"),
		"oauthorization-mode":            an("oauthorization-mode: abc"),
		"webauthorization-config":        an("webauthorization-config: abc"),
		"a zero-width space in a NAME":   ka("pass\u200bword=hunter2"),
		"a zero-width joiner in a NAME":  ka("to\u200dken=hunter2"),
		"a zero-width space in a query":  an("u: https://h/p?pass\u200bword=hunter2"),
		// A harmless value followed by items without "=", anywhere.
		"true then a word, not first":    ka("a=b password=true hunter2"),
		"a duration then an item":        ka("a=b,password=1h,unter2"),
		"a path then an item":            ka("a=b password=/etc/a,hunter2"),
		"a quoted true then an item":     ka("a=b password='true',hunter2"),
		"a duration then an item, first": ka("password=1h,unter2"),
		// Values that are not harmless.
		"duration of six digits":           an("pin-token: 123456s"),
		"duration of many terms":           an("password: 3h1m4s1ms5us9ns2s6h"),
		"duration of five terms":           an("password: 1h1m1s1ms1us"),
		"a header with its value as a key": an("\"authorization-mode: Bearer abc\": x"),
		"duration with units going up":     an("password: 1s1h"),
		"folded duration":                  an("password: >-\n      1h\n      2m"),
		"path outside the system":          an("password: /s3cr3t/value"),
		"path of hex":                      an("api-token: /deadbeefcafebabe0123456789abcdef/x"),
		"path as a NAME=value":             ka("password=/hunter2/x"),
		"path in a comment":                cm("password: /hunter2/x"),
		"path on two lines":                an("password: |\n      /etc/b\n      hunter2\n"),
		"a quoted True":                    an("password: 'True'"),
		"a quoted FALSE":                   an("password: \"FALSE\""),
		"true then more":                   ka("password=true,hunter2"),
		"a quoted true then more":          ka("password='true' hunter2"),
		"a tag bool on text":               an("password: !!bool hunter2"),
		"a tag null on text":               an("password: !!null hunter2"),
		"a tag bool on an image":           "machine:\n  kubelet:\n    image: !!bool hunter2\n",
		// Names, shapes and places.
		"a key under a secret name":    "machine:\n  nodeAnnotations:\n    password: {hunter2: true}\n",
		"a hex number at a sysctl":     "machine:\n  sysctls:\n    a.token: 0x1234\n",
		"a map at a sysctl":            "machine:\n  sysctls:\n    a.token:\n      x: 1234\n",
		"text at the machinery's keys": "machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys: hunter2\n",
		"text at a key size":           "machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keySize: hunter2\n",
		"text at a bond's port key":    "apiVersion: v1alpha1\nkind: BondConfig\nname: bond0\nadUserPortKey: hunter2\n",
		"an unknown field under tpm":   "machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys:\n        - slot: 0\n          tpm:\n            hunter2: x\n",
		"a user volume's passphrase":   "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: v\nencryption:\n  provider: luks2\n  keys:\n    - slot: 0\n      static:\n        passphrase: abc\n",
		"comment token://":             cm("token://abc"),
		"comment password://":          cm("password://hunter2"),
		"comment password ://":         cm("my password ://hunter2"),
		"comment token: after a URL":   cm("https://x token: abc"),
		"comment password://x=":        cm("password://x=hunter2"),
		"an anchor":                    "machine:\n  nodeAnnotations:\n    a: &x hunter2\n    password: *x\n",
		"a flow quoted key":            "machine: {nodeAnnotations: {\"password\": hunter2}}\n",
		"the second document":          "machine:\n  kubelet:\n    image: a\n---\nmachine:\n  nodeAnnotations:\n    password: hunter2\n",
		"a complex key":                "machine:\n  nodeAnnotations:\n    ? password\n    : hunter2\n",
		"a key with a space":           an("\"password \": hunter2"),
	}
	pass := map[string]string{
		"a duration":                       an("password: 1h2m3s"),
		"a duration in a literal":          an("password: |\n      1h\n"),
		"a number at a sysctl":             "machine:\n  sysctls:\n    my.password: 123456\n",
		"numbers at a sysctl":              "machine:\n  sysctls:\n    a.token: \"12 34 56\"\n",
		"a number at a sysfs":              "machine:\n  sysfs:\n    a.token: 123456\n",
		"a node id key":                    "machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys:\n        - slot: 0\n          nodeID: {}\n",
		"a KMS endpoint":                   "machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys:\n        - slot: 0\n          kms:\n            endpoint: hunter2\n",
		"a public key rule's certificate":  "apiVersion: v1alpha1\nkind: ImageVerificationConfig\nrules:\n  - image: x\n    publicKey:\n      certificate: hunter2\n",
		"a keyless rule":                   "apiVersion: v1alpha1\nkind: ImageVerificationConfig\nrules:\n  - image: x\n    keyless:\n      issuer: hunter2\n      subject: hunter3\n",
		"a scheme in a value not a secret": an("u: token://abc"),
		"a YAML boolean True":              an("password: True"),
		"a system path":                    an("password: /etc/kubernetes/x.yaml"),
		"a harmless NAME=value":            ka("--anonymous-auth=false"),
		"an exempt name with a separator":  an("authorization-mode.x: abc"),
		"the feature gate form":            ka("AuthorizeNodeWithSelectors=true"),
	}
	for name, text := range refuse {
		if paths, refused := Check(text); refused == nil {
			t.Errorf("%s: accepted with %d paths", name, len(paths))
		}
	}
	for name, text := range pass {
		if _, refused := Check(text); refused != nil {
			t.Errorf("%s: refused %s", name, strings.Join(parts(refused), "; "))
		}
	}
}
