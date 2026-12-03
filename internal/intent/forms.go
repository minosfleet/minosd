package intent

import (
	"encoding/base64"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/siderolabs/talos/pkg/machinery/config/types/cri"
	"github.com/siderolabs/talos/pkg/machinery/config/types/runtime"
	"github.com/siderolabs/talos/pkg/machinery/config/types/runtime/extensions"

	"github.com/minosfleet/minosd/internal/link/content"
)

// What the hub recognises as a secret in an intent's text. It refuses these
// forms; it cannot prove that free text holds no secret, so the owner keeps
// secrets out of the intent and sets them with talosctl.

// pemStart is the start of every PEM block.
const pemStart = "-----BEGIN"

// pemBase64 are the parts of the base64 text of pemStart that do not
// depend on what comes before it: one for each of the three alignments a
// text can start at.
var pemBase64 = func() []string {
	var out []string
	for k := range 3 {
		buf := append(make([]byte, k), pemStart...)
		enc := base64.StdEncoding.EncodeToString(buf)
		// Character i holds bits [6i, 6i+6) of buf; keep those that lie
		// wholly inside pemStart.
		var b strings.Builder
		for i := 0; i < len(enc); i++ {
			if 6*i >= 8*k && 6*i+6 <= 8*len(buf) {
				b.WriteByte(enc[i])
			}
		}
		out = append(out, b.String())
	}
	return out
}()

// hasKeyForm reports whether a text has the form of key material: the
// hub's rule for what agents send (content.HasKeyMaterial), a PEM block's
// base64 in any alignment, or either with the whitespace taken out.
func hasKeyForm(s string) bool {
	if content.HasKeyMaterial(s) {
		return true
	}
	squeezed := strings.Map(func(r rune) rune {
		if unicode.IsSpace(r) {
			return -1
		}
		return r
	}, s)
	if strings.Contains(squeezed, pemStart) {
		return true
	}
	for _, form := range pemBase64 {
		if strings.Contains(squeezed, form) {
			return true
		}
	}
	return false
}

// urlWithUser is a URL that carries user information: a scheme, "://",
// then anything up to an "@" before the first "/", whitespace or the end.
// It is read loosely on purpose: a strict reading of the characters allowed
// there lets through what a client would still send.
var urlWithUser = regexp.MustCompile(`[A-Za-z][A-Za-z0-9+.-]*://[^/\s]*@`)

// bootstrapToken is the form of a Kubernetes bootstrap token.
var bootstrapToken = regexp.MustCompile(`(^|[^a-z0-9])[a-z0-9]{6}\.[a-z0-9]{16}($|[^a-z0-9])`)

// nameValue is a NAME=value word (an environment entry, an argument); the
// NAME decides.
var nameValue = regexp.MustCompile(`^\s*["']?-{0,2}([A-Za-z_][A-Za-z0-9_.-]*)\s*=`)

// paramName is the name of a query or fragment parameter, read without a
// URL parser (which refuses or drops what a client would still send):
// "?", "&", ";" or "#", a name, then "=".
var paramName = regexp.MustCompile(`[?&;#]([^=?&;#\s'"]+)=`)

// secretForm reports whether a text has the form of key material, a URL
// with user information or a bootstrap token.
func secretForm(s string) bool {
	return hasKeyForm(s) || urlWithUser.MatchString(s) || bootstrapToken.MatchString(s)
}

// credentialIn reports whether a text holds a credential the hub
// recognises: a secret form, a NAME=value word whose NAME is that of a
// secret, or a query or fragment parameter so named. It is the rule for a
// value and for everything that could be echoed: a map key, a kind, a name.
func credentialIn(v string) bool {
	// Format characters (a zero-width space) are taken out first: a reader
	// of the text does not see them, and the rules below read ASCII names.
	v = withoutFormat(v)
	if secretForm(v) {
		return true
	}
	// Each word or comma-separated item ("username=u,password=p"), with the
	// items after it that hold no "=" as part of its value
	// ("password=true hunter2").
	words := wordSpans(v)
	for i, w := range words {
		m := nameValue.FindStringSubmatchIndex(v[w[0]:w[1]])
		if m == nil || !secretName(v[w[0]+m[2]:w[0]+m[3]]) {
			continue
		}
		end := len(v)
		for _, next := range words[i+1:] {
			if strings.Contains(v[next[0]:next[1]], "=") {
				end = next[0]
				break
			}
		}
		if !harmlessValue(strings.TrimRight(v[w[0]+m[1]:end], ", \t")) {
			return true
		}
	}
	// The whole text too ("password = hunter 2" has spaces in it).
	if secretAssignment(v) {
		return true
	}
	for _, m := range paramName.FindAllStringSubmatch(v, -1) {
		if secretName(m[1]) {
			return true
		}
	}
	return false
}

// wordSpans are the start and end of each word or comma-separated item of
// a text.
func wordSpans(v string) [][2]int {
	var out [][2]int
	start := -1
	for i, r := range v {
		sep := r == ',' || unicode.IsSpace(r)
		switch {
		case sep && start >= 0:
			out = append(out, [2]int{start, i})
			start = -1
		case !sep && start < 0:
			start = i
		}
	}
	if start >= 0 {
		out = append(out, [2]int{start, len(v)})
	}
	return out
}

// withoutFormat is a text without its format characters (Unicode Cf).
func withoutFormat(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, s)
}

// secretAssignment reports whether a text is a NAME=value whose NAME is that
// of a secret and whose value is not harmless ("--anonymous-auth=false" is
// not; "password=hunter2" is).
func secretAssignment(word string) bool {
	m := nameValue.FindStringSubmatchIndex(word)
	if m == nil || !secretName(word[m[2]:m[3]]) {
		return false
	}
	return !harmlessValue(word[m[1]:])
}

// commentCredential reports whether a line's comment holds a credential:
// a field or NAME=value named like a secret anywhere in it, or a credential
// by the rule for values.
func commentCredential(line string) bool {
	// Where a comment starts is YAML's business ("a: 1# x" is one for some
	// readers): the text after every "#" is judged, inside quotes too.
	for i := 0; i < len(line); i++ {
		if line[i] != '#' {
			continue
		}
		comment := line[i+1:]
		if namedLikeASecret(comment) || credentialIn(comment) {
			return true
		}
	}
	return false
}

// urlScheme is a text that ends in the scheme http or https, as a word.
var urlScheme = regexp.MustCompile(`(^|[^A-Za-z0-9+.-])(?i:https?)$`)

// plainName is a name that carries no value: letters, digits and . _ - /,
// with a leading "$" for the fixed words of a directive.
var plainName = regexp.MustCompile(`^\$?[A-Za-z0-9_./-]*$`)

// echoable reports whether a map key, a kind or a name may be repeated in a
// refusal: not a credential by the rule for values, and not secret-named
// unless it is a plain name ("password:hunter2" and "a=1,token=x" are not).
func echoable(s string) bool {
	return !credentialIn(s) && (plainName.MatchString(s) || !secretName(s))
}

// namedLikeASecret reports whether a comment's text names a field like a
// secret: for every ":" or "=", the whole text between it and the previous
// ":", "=" or the start, trimmed, is judged as the body judges a key.
//
// The ":" of "http://" or "https://" is a URL's, not a field's, and is
// passed over (the URL is judged by the rule for values); any other
// "://" counts ("# token://abc"). A separator followed by a
// harmless value to the end of the comment ("# anonymous-auth: false") does
// not count.
func namedLikeASecret(comment string) bool {
	start := 0
	for i := 0; i < len(comment); i++ {
		if comment[i] == ':' && strings.HasPrefix(comment[i:], "://") && urlScheme.MatchString(comment[:i]) {
			continue
		}
		if comment[i] == ':' || comment[i] == '=' {
			if secretName(comment[start:i]) && !harmlessValue(comment[i+1:]) {
				return true
			}
			start = i + 1
		}
	}
	return false
}

// secretWords are the words in the name of a field that holds a secret.
var secretWords = []string{"key", "token", "secret", "password", "passphrase", "credential", "auth"}

// notSecretNames are the ordinary Kubernetes settings whose names hold
// "auth" only as the start of authorization, authorize, authorized or
// authentication followed by one of a few words, measured on real
// configuration: authorization-mode, authorizationConfig, the
// authentication-config flag, authorization-always-allow-paths,
// authorization-webhook-..., the feature gate AuthorizeNodeWithSelectors.
// Such a part of a plain name, with the start or a separator before it and
// the end or a separator after it ("authorization-webhookey" and
// "oauthorization-mode" are not), is taken out before the name is searched;
// whatever else the name holds is still searched ("authorization-header",
// "authorization-mode-token" refuse).
var notSecretNames = regexp.MustCompile(`(^|[^a-z0-9])(authorization|authorize|authorized|authentication)[-_.]?(mode|config|webhook|policy|kubeconfig|always|node)($|[^a-z0-9])`)

// secretName reports whether a name is that of a secret: the name, in
// lower case and without format characters (a zero-width space), holds a
// secret word anywhere, as one word or across a change of case
// ("passWord", "API_KEYs", "jointoken"). In a plain name the parts of
// notSecretNames are taken out first; a name that is not plain
// ("Authorization: Bearer abc") may carry its own value and is searched
// whole.
func secretName(name string) bool {
	n := withoutFormat(strings.TrimSpace(name))
	plain := plainName.MatchString(n)
	n = strings.ToLower(n)
	if plain {
		n = notSecretNames.ReplaceAllString(n, "${1} ${4}")
	}
	for _, w := range secretWords {
		if strings.Contains(n, w) {
			return true
		}
	}
	return false
}

// harmlessValue reports whether a text value under a secret-named field
// is not the form of a credential: the word true or false, a duration of
// at most four terms with its units in descending order and at most five
// digits each ("48h", "1m30s"), or an absolute path in lower case under a
// root of the system's own (/etc, /var, /usr, /run, /system, /opt, /lib,
// /proc, /sys). These are the values that the Kubernetes flags and Talos
// settings named like a secret take (anonymous-auth: "false",
// service-account-max-token-expiration: 48h, tls-private-key-file:
// /etc/...). A number is not harmless: a PIN is one.
func harmlessValue(v string) bool {
	v = strings.TrimSpace(v)
	if len(v) >= 2 && (v[0] == '"' || v[0] == '\'') && v[len(v)-1] == v[0] {
		v = v[1 : len(v)-1]
	}
	return v == "true" || v == "false" || isDuration(v) || systemPath.MatchString(v)
}

// durationTerm is one term of a duration: up to five digits, an optional
// fraction of up to five, and a unit.
var durationTerm = regexp.MustCompile(`^([0-9]{1,5})(\.[0-9]{1,5})?(h|ms|us|µs|ns|m|s)`)

// durationUnits are the units from the largest down.
var durationUnits = map[string]int{"h": 6, "m": 5, "s": 4, "ms": 3, "us": 2, "µs": 2, "ns": 1}

// isDuration reports whether v is a duration of at most four terms whose
// units go down.
func isDuration(v string) bool {
	last := 7
	for terms := 0; v != ""; terms++ {
		m := durationTerm.FindStringSubmatch(v)
		if m == nil || terms == 4 || durationUnits[m[3]] >= last {
			return false
		}
		last = durationUnits[m[3]]
		v = v[len(m[0]):]
	}
	return last < 7
}

// systemPath is an absolute path in lower case under a root of the system.
var systemPath = regexp.MustCompile(`^/(etc|var|usr|run|system|opt|lib|proc|sys)(/[a-z0-9._-]+)+/?$`)

// kernelParams are the fields whose map keys are kernel parameters, per
// document kind: a number there is a kernel setting, whatever words its
// name holds ("kernel.keys.maxkeys" is a limit of the kernel's keyrings).
var kernelParams = map[string][][]string{
	"v1alpha1":               {{"machine", "sysctls"}, {"machine", "sysfs"}},
	runtime.SysctlConfigKind: {{"params"}},
	runtime.SysfsConfigKind:  {{"params"}},
}

// kernelNumber is a number as a kernel parameter takes it, possibly a list
// of them separated by spaces ("4096 87380 6291456").
var kernelNumber = regexp.MustCompile(`^-?[0-9]+( +-?[0-9]+)*$`)

// kernelName is the name of a kernel parameter: lower-case parts joined by
// "." or "/" ("kernel.keys.maxkeys", "net/ipv4/ip_forward"). A name of
// another form ("api-token") is judged as any other.
var kernelName = regexp.MustCompile(`^[a-z0-9_-]+([./][a-z0-9_-]+)+$`)

// kernelParam reports whether a path is a parameter of kernelParams with
// the name of a kernel parameter.
func kernelParam(kind string, segs []seg) bool {
	for _, want := range kernelParams[kind] {
		if len(segs) != len(want)+1 {
			continue
		}
		match := true
		for i := range want {
			if segs[i].list || segs[i].name != want[i] {
				match = false
				break
			}
		}
		if match && !segs[len(want)].list && kernelName.MatchString(segs[len(want)].name) {
			return true
		}
	}
	return false
}

// machineryNames are the machinery's own fields, per document kind, whose
// names hold a secret word and that hold a structure or a number, never a
// credential: a structure's fields are each judged by their own names (and
// the machinery redacts the secret ones, such as a static passphrase), and
// a number is a size or a port. A path is as in secretFields. The
// reflection test lists every such field of the pinned machinery and fails
// when this list and the machinery differ.
var machineryNames = map[string][][]string{
	"v1alpha1": {
		{"machine", "systemDiskEncryption", "state", "keys"},
		{"machine", "systemDiskEncryption", "state", "keySize"},
		{"machine", "systemDiskEncryption", "ephemeral", "keys"},
		{"machine", "systemDiskEncryption", "ephemeral", "keySize"},
		{"machine", "network", "interfaces", "bond", "adUserPortKey"},
	},
	"BondConfig":              {{"adUserPortKey"}},
	"ImageVerificationConfig": {{"rules", "keyless"}, {"rules", "publicKey"}},
	"RawVolumeConfig":         {{"encryption", "keys"}, {"encryption", "keySize"}},
	"SwapVolumeConfig":        {{"encryption", "keys"}, {"encryption", "keySize"}},
	"UserVolumeConfig":        {{"encryption", "keys"}, {"encryption", "keySize"}},
	"VolumeConfig":            {{"encryption", "keys"}, {"encryption", "keySize"}},
}

// machineryName reports whether field names from a document's top are one
// of machineryNames of its kind.
func machineryName(kind string, names []string) bool {
	return pathIn(machineryNames[kind], names)
}

// pathIn reports whether names are one of the paths ("*": any name).
func pathIn(paths [][]string, names []string) bool {
	for _, want := range paths {
		if len(want) != len(names) {
			continue
		}
		match := true
		for i := range want {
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

// secretFields are the fields, per document kind, that are refused
// whatever they hold, because a secret usually lives there: files and
// manifests carry whatever their author put in them, environments carry
// credentials, registries carry their auth and client keys. A path is the
// field names from the document's top ("*": any name; list elements are not
// counted). The list grows when a new such field is found; each entry has
// a test.
var secretFields = map[string][][]string{
	"v1alpha1": {
		{"machine", "files"},
		{"machine", "env"},
		{"machine", "pods"},
		{"machine", "registries", "config", "*", "auth"},
		{"machine", "registries", "config", "*", "tls"},
		{"machine", "kubelet", "credentialProviderConfig"},
		{"cluster", "inlineManifests"},
		{"cluster", "extraManifestHeaders"},
		{"cluster", "apiServer", "env"},
		{"cluster", "controllerManager", "env"},
		{"cluster", "scheduler", "env"},
		// Untyped: they hold whatever their author puts in them.
		{"machine", "kubelet", "extraConfig"},
		{"machine", "baseRuntimeSpecOverrides"},
		{"cluster", "apiServer", "authorizationConfig", "webhook"},
		{"cluster", "scheduler", "config"},
	},
	extensions.ServiceConfigKind: {
		{"environment"},
		{"configFiles"},
	},
	// The documents of Talos 1.14 that take the place of the fields above.
	"EtcFileConfig":                {{"contents"}},
	// CRICustomizationConfig's content is judged by its keys (crifragment.go, D148).
	"ContainerConfig":              {{"environment"}},
	"KubeAPIServerConfig":          {{"env"}},
	"KubeControllerManagerConfig":  {{"env"}},
	"KubeInlineManifestConfig":     {{"manifest"}},
	"KubeExternalManifestConfig":   {{"headers"}},
	"KubeStaticPodConfig":          {{"pod"}},
	"KubeCredentialProviderConfig": {{"configuration"}},
	// Untyped fields of the documents.
	"CRIBaseRuntimeSpecConfig": {{"overrides"}},
	"KubeAuthorizerConfig":     {{"webhook"}},
	"KubeEtcdEncryptionConfig": {{"config"}},
	"KubeFlannelCNIConfig":     {{"backendExtraConfig"}},
	"KubeProxyConfig":          {{"config"}},
	"KubeSchedulerConfig":      {{"env"}, {"config"}},
	"KubeletConfig":            {{"config"}},
}

// secretDocuments are document kinds refused whole: they exist to carry a
// secret.
var secretDocuments = map[string]bool{
	cri.RegistryAuthConfig: true,
	cri.RegistryTLSConfig:  true,
	// Its only content is environment variables.
	"EnvironmentConfig": true,
}

// secretField reports whether a path is one of secretFields of its kind.
func secretField(kind string, segs []seg) bool {
	var names []string
	for _, s := range segs {
		if !s.list {
			names = append(names, strings.TrimSpace(s.name))
		}
	}
	return pathIn(secretFields[kind], names)
}

// scanRaw refuses every line of the whole text, comments and what follows
// "..." included, that has the form of key material, a URL with user
// information or a bootstrap token. A PEM block or its base64 broken over
// lines is found in the text with its whitespace taken out, and refused at
// the line where it starts.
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
	lines := strings.Split(text, "\n")
	found := false
	for i, line := range lines {
		if secretForm(line) || commentCredential(line) {
			c.refuse(i+1, "", ReasonKeyMaterial)
			found = true
		}
	}
	if found {
		return
	}
	// The text without whitespace, with the line of each byte kept.
	var squeezed strings.Builder
	var lineOfByte []int
	for i, line := range lines {
		for j := 0; j < len(line); j++ {
			if !unicode.IsSpace(rune(line[j])) {
				squeezed.WriteByte(line[j])
				lineOfByte = append(lineOfByte, i+1)
			}
		}
	}
	all := squeezed.String()
	for _, form := range append([]string{pemStart}, pemBase64...) {
		if at := strings.Index(all, form); at >= 0 {
			c.refuse(lineOfByte[at], "", ReasonKeyMaterial)
			return
		}
	}
}
