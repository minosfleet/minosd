package allowlist

import (
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"strings"
)

// Class is the decision for a path.
type Class string

const (
	// Clear: the value may leave as text, when it has the entry's form.
	Clear Class = "clear"
	// Digest: only a keyed digest of the value may leave.
	Digest Class = "digest"
)

// The rule that decided an entry.
const (
	RuleType     = "type"     // the Go type alone decides
	RuleReviewed = "reviewed" // a string path on the reviewed list
	RuleDefault  = "default"  // nothing allows it: digest
)

// LegacyKind names the one document without a kind: the v1alpha1 document
// with the "machine" and "cluster" sections.
const LegacyKind = "v1alpha1"

// Entry is one line of an allow-list.
type Entry struct {
	Kind   string
	Path   string
	Shape  Shape
	GoType string
	Class  Class
	Format Format // set when Class is Clear
	Rule   string
}

// customTypes classifies the types that write themselves and are not of an
// integer kind, by the name reflection prints. A type that is missing here
// stops the generator: its wire form is unknown until someone has read it.
//
// Clear only where the text is parsed again as an address, a subnet, a
// hardware address, a port range or a size. Everything that can carry free
// text (a URL with credentials, an expression, an argument, a certificate)
// is a digest.
var customTypes = map[string]Format{
	"netip.Addr":              FormatAddr,
	"netip.Prefix":            FormatPrefix,
	"netip.AddrPort":          FormatAddrPort,
	"meta.Addr":               FormatAddr,
	"meta.Prefix":             FormatPrefix,
	"meta.AddrPort":           FormatAddrPort,
	"network.Addr":            FormatAddr,   // v1.13 name of meta.Addr
	"network.Prefix":          FormatPrefix, // v1.13 name of meta.Prefix
	"network.AddrPort":        FormatAddrPort,
	"nethelpers.HardwareAddr": FormatMAC,
	"network.PortRange":       FormatPortRange,
	"block.ByteSize":          FormatSize,
	"block.Size":              FormatSize,

	"meta.ArgValue":                    "",
	"v1alpha1.ArgValue":                "", // v1.13 name of meta.ArgValue
	"meta.URL":                         "",
	"cel.Expression":                   "",
	"x509.PEMEncodedCertificateAndKey": "",
	"x509.PEMEncodedCertificate":       "",
	"x509.PEMEncodedKey":               "",
	"v1alpha1.Endpoint":                "",
	"v1alpha1.InstallDiskSizeMatcher":  "",
	"v1alpha1.Base64Bytes":             "",
}

// neverWords name what never leaves in clear, whatever the reviewed list
// says: arguments, environment, files and their contents, manifests, URLs
// and endpoints, host names, certificates and keys, credentials, labels and
// annotations. A path is cut into its words ("extraArgs" is "extra" and
// "args"); one of these words in it, or its plural, forbids the path. A path
// that holds such a word by accident needs a change here, which is a change
// to the rule and is seen as one.
var neverWords = map[string]bool{
	"hostname": true, "env": true, "arg": true, "command": true, "file": true, "content": true,
	"manifest": true, "patch": true, "patches": true, "url": true, "endpoint": true, "token": true,
	"secret": true, "password": true, "passphrase": true, "cert": true, "certificate": true,
	"crt": true, "pem": true, "ca": true, "key": true, "auth": true, "user": true, "username": true,
	"label": true, "annotation": true, "taint": true,
}

var reWords = regexp.MustCompile(`[A-Z]+[a-z0-9]*|[a-z0-9]+`)

// pathWords cuts a path into lower-case words.
func pathWords(path string) []string {
	ws := reWords.FindAllString(path, -1)
	for i, w := range ws {
		ws[i] = strings.ToLower(w)
	}
	return ws
}

// neverRows are single paths that never leave in clear although no word
// above is in them. The name of a registry's credentials and of its TLS
// settings stays here: those documents exist to carry a secret.
var neverRows = map[[2]string]string{
	{LegacyKind, "cluster.id"}:          "it is the cluster's identifier",
	{LegacyKind, "cluster.clusterName"}: "it is the cluster's name",
	{"EtcFileConfig", "name"}:           "it is the name of a file",
	{"RegistryAuthConfig", "name"}:      "it is the host name of a registry whose credentials the document holds",
	{"RegistryTLSConfig", "name"}:       "it is the host name of a registry whose client key the document may hold",
}

// namedRows are the only paths where a map key, or a registry's name, may
// be in clear, each in the one form named. They are fixed here and not on
// the reviewed list, because each passes over a rule above (a map key's
// path holds the word "key"; a registry's name is a host name), and each
// is said with what makes it safe:
//
//   - the keys of the sysctl and sysfs maps name kernel parameters, paths
//     under /proc/sys and /sys that the kernel defines. Talos does not
//     redact them; the secret a parameter may hold (the TCP Fast Open key,
//     for one) is its value, which stays a digest. The form leaves no room
//     for a PEM block, its base64, a URL or a sentence;
//   - the name of a registry mirror, and the key of the legacy mirrors
//     map, is a registry's host: the first part of an image reference.
//     It left before only where an image of that registry stands in a
//     field minosd shows; a private mirror's host now leaves too. Its
//     endpoints, which are URLs, stay digests, keyed on the host.
var namedRows = map[[2]string]Format{
	{LegacyKind, "machine.sysctls{}" + KeySuffix}:            FormatKernelParam,
	{LegacyKind, "machine.sysfs{}" + KeySuffix}:              FormatKernelParam,
	{"SysctlConfig", "params{}" + KeySuffix}:                 FormatKernelParam,
	{"SysfsConfig", "params{}" + KeySuffix}:                  FormatKernelParam,
	{LegacyKind, "machine.registries.mirrors{}" + KeySuffix}: FormatRegistryHost,
	{"RegistryMirrorConfig", "name"}:                         FormatRegistryHost,
}

// NamedRows returns the paths where a map key or a registry's name may be
// in clear, with the form of each.
func NamedRows() map[[2]string]Format {
	out := make(map[[2]string]Format, len(namedRows))
	for k, v := range namedRows {
		out[k] = v
	}
	return out
}

// HubMustTake says whether a value of form f may leave only to a hub that
// said it takes it: a hub of an older release refuses it.
func HubMustTake(f Format) bool { return f == FormatKernelParam || f == FormatRegistryHost }

// NeverClear says why a string at a path must not be in clear with a form,
// or returns "" when nothing forbids it. It is the fixed part of the review:
// the reviewed list cannot grow past it, the committed lists do not load
// when they hold such an entry, and so nothing of it is sent in clear.
//
// The rules: the paths of namedRows only in their form, and those forms
// nowhere else; nothing else under a map, keys included; no path that names one of
// the things in neverWords or neverRows; and each form only where it
// belongs: "kind" at a document's kind, "apiversion" at its API version,
// "name" at the name of a document and nowhere inside one, "image" at a
// field called image, "version" nowhere.
func NeverClear(kind, path string, f Format) string {
	if want, ok := namedRows[[2]string{kind, path}]; ok {
		if f != want {
			return fmt.Sprintf("it may be in clear only in the form %q", want)
		}
		return ""
	}
	if f == FormatKernelParam || f == FormatRegistryHost {
		return fmt.Sprintf("the form %q is only for the paths of namedRows", f)
	}
	if strings.Contains(path, "{}") {
		return "it is under a map: the keys and values of a map are the owner's text"
	}
	if why, ok := neverRows[[2]string{kind, path}]; ok {
		return why
	}
	for _, w := range pathWords(path) {
		if neverWords[w] || neverWords[strings.TrimSuffix(w, "s")] {
			return fmt.Sprintf("its path names %q, which never leaves in clear", w)
		}
	}
	last := path[strings.LastIndex(path, ".")+1:]
	switch f {
	case FormatKind:
		if kind == LegacyKind || path != "kind" {
			return "the form \"kind\" is for the kind of a document only"
		}
	case FormatAPIVersion:
		if (kind == LegacyKind) != (path == "version") || (kind != LegacyKind && path != "apiVersion") {
			return "the form \"apiversion\" is for the API version of a document only"
		}
	case FormatName:
		if kind == LegacyKind || path != "name" {
			return "the form \"name\" is for the name of a document only, not for a field inside one"
		}
	case FormatImage:
		if strings.TrimSuffix(last, "[]") != "image" {
			return "the form \"image\" is for a field called image only"
		}
	case FormatVersion:
		return "the form \"version\" is for what Talos reports about itself, not for the configuration"
	case FormatHostname:
		return "the form \"hostname\" is for the host name Talos reports of a member, not for the configuration"
	case FormatKeyword, FormatIP, FormatCIDR:
	default:
		return "it has no form of strings"
	}
	return ""
}

// Reviewed is the reviewed list of string paths that may leave in clear:
// (kind, path) to the form the value must have.
type Reviewed map[[2]string]Format

// ParseReviewed reads the reviewed list: tab-separated kind, path, form and a
// note; "#" starts a comment line.
func ParseReviewed(data []byte) (Reviewed, error) {
	out := Reviewed{}
	sc := bufio.NewScanner(bytes.NewReader(data))
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		f := strings.Split(line, "\t")
		if len(f) != 4 || f[0] == "" || f[1] == "" || f[3] == "" {
			return nil, fmt.Errorf("allowlist: reviewed list line %d: want kind, path, form and a note, separated by tabs", n)
		}
		if _, ok := StringFormats[Format(f[2])]; !ok {
			return nil, fmt.Errorf("allowlist: reviewed list line %d: %q is not a form of strings", n, f[2])
		}
		if why := NeverClear(f[0], f[1], Format(f[2])); why != "" {
			return nil, fmt.Errorf("allowlist: reviewed list line %d: %s %s cannot be in clear: %s", n, f[0], f[1], why)
		}
		key := [2]string{f[0], f[1]}
		if _, dup := out[key]; dup {
			return nil, fmt.Errorf("allowlist: reviewed list line %d: %s %s is listed twice", n, f[0], f[1])
		}
		out[key] = Format(f[2])
	}
	return out, sc.Err()
}

// Classify decides one leaf. It fails when the leaf is of a self-writing type
// nobody has classified, and when the reviewed list names a path that is not
// a string.
func Classify(kind string, leaf TypeLeaf, reviewed Reviewed) (Entry, error) {
	e := Entry{Kind: kind, Path: leaf.Path, Shape: leaf.Shape, GoType: leaf.GoType, Class: Digest, Rule: RuleDefault}
	format, isReviewed := reviewed[[2]string{kind, leaf.Path}]
	if isReviewed && leaf.Shape != ShapeString && leaf.Shape != ShapeMapKey {
		return e, fmt.Errorf("allowlist: %s %s is on the reviewed list of strings but is a %s (%s)", kind, leaf.Path, leaf.Shape, leaf.GoType)
	}
	clear := func(f Format, rule string) (Entry, error) {
		e.Class, e.Format, e.Rule = Clear, f, rule
		return e, nil
	}
	switch leaf.Shape {
	case ShapeBool:
		return clear(FormatBool, RuleType)
	case ShapeInt:
		return clear(FormatInt, RuleType)
	case ShapeUint:
		return clear(FormatUint, RuleType)
	case ShapeFloat:
		return clear(FormatFloat, RuleType)
	case ShapeDuration:
		return clear(FormatDuration, RuleType)
	case ShapeEnum:
		return clear(FormatEnum, RuleType)
	case ShapeCustom:
		f, known := customTypes[leaf.GoType]
		if !known {
			return e, fmt.Errorf("allowlist: %s %s has the self-writing type %s, which is not classified: read how it is written and add it to customTypes", kind, leaf.Path, leaf.GoType)
		}
		e.Rule = RuleType
		if f != "" {
			return clear(f, RuleType)
		}
		return e, nil
	case ShapeString, ShapeMapKey:
		if isReviewed {
			return clear(format, RuleReviewed)
		}
		return e, nil
	case ShapeBytes, ShapeAny, ShapeRecursive:
		e.Rule = RuleType
		return e, nil
	}
	return e, fmt.Errorf("allowlist: %s %s has the shape %q, which has no rule", kind, leaf.Path, leaf.Shape)
}
