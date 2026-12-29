package allowlist

import (
	"encoding"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	yaml "go.yaml.in/yaml/v4"
)

// Format names the form a clear value must have. A value that does not have
// the form of its list entry is not sent in clear.
type Format string

const (
	FormatBool      Format = "bool"
	FormatInt       Format = "int"
	FormatUint      Format = "uint"
	FormatFloat     Format = "float"
	FormatDuration  Format = "duration"
	FormatEnum      Format = "enum"
	FormatAddr      Format = "addr"
	FormatPrefix    Format = "prefix"
	FormatAddrPort  Format = "addrport"
	FormatMAC       Format = "mac"
	FormatPortRange Format = "portrange"
	FormatSize      Format = "size"

	// The forms of strings. Only a reviewed path can have one of them.

	// FormatKind is the kind of a document: one of the kinds in the committed
	// lists, which are the kinds the Talos machinery registers. Any other
	// text in a "kind" field is not sent in clear.
	FormatKind Format = "kind"
	// FormatAPIVersion is the API version of a document, and the "version"
	// of the legacy document: the one text the Talos machinery knows,
	// "v1alpha1". Talos does not check the legacy field, so it can hold
	// anything; anything else is not sent in clear.
	FormatAPIVersion Format = "apiversion"
	// FormatName is a short name of lower-case letters, digits, "-", "." and
	// "_": the form of Kubernetes and DNS names, and of device and module
	// names.
	FormatName Format = "name"
	// FormatKeyword is one of the words in keywords: the values that Talos
	// itself defines for a machine type, a mode or a backend. Any other word
	// in such a field is not sent in clear.
	FormatKeyword Format = "keyword"
	// FormatVersion is a version number as Talos prints its own: with or
	// without a leading "v", with an alpha, beta or rc part, and with the
	// commit count and hash of a build between releases. It has no part
	// that takes free text. It is not a form of the reviewed list.
	FormatVersion Format = "version"
	// FormatKernel is a Linux kernel release as uname -r prints it: two or
	// three numbers and an optional suffix of letters, digits and ".", "_",
	// "+", "-" ("6.18.5-talos"). It leaves no room for a sentence. It is
	// what the agent reads of a machine's running kernel, not a form of the
	// reviewed list.
	FormatKernel Format = "kernel"
	// FormatHostname is a host name as a DNS name in its strict form:
	// labels of lower-case letters, digits and inner "-", each of 1 to 63
	// characters, joined by dots, at most 253 characters in all, with no
	// trailing dot. It leaves no room for a sentence, a key=value pair, a
	// URL or a PEM block. It is the form of the host name Talos reports of a
	// member, and not a form of the reviewed list: in a configuration a host
	// name stays a digest.
	FormatHostname Format = "hostname"
	// FormatImage is a container image reference with a registry host.
	FormatImage Format = "image"
	// FormatKernelParam is the name of a kernel parameter as Talos takes
	// it, a path under /proc/sys or /sys: parts of lower-case letters,
	// digits, "_", "-" and ":", joined by "." or "/", at most 253
	// characters, no empty part. It is the form of the keys of the sysctl
	// and sysfs maps only, never of a value. It cannot hold a space, upper
	// case, "=", "@" or "//", so no sentence, URL, key=value pair, PEM block
	// or its base64; it can hold owner text such as "user:12345" or a
	// lower-case hex string, which then leaves in clear.
	FormatKernelParam Format = "kernelparam"
	// FormatRegistryHost is the name of a registry as Talos takes it: the
	// first part of an image reference, a host name of FormatHostname with
	// an optional port, or "*" for every registry. It is the form of the
	// name of a registry mirror only. Like FormatHostname it cannot hold
	// upper case, "=", "@", "/" or a space; a lower-case label of hex
	// digits fits, and then leaves in clear.
	FormatRegistryHost Format = "registryhost"
	// FormatIP is an IP address written as a string.
	FormatIP Format = "ip"
	// FormatCIDR is a subnet, or an address with its prefix length, written
	// as a string.
	FormatCIDR Format = "cidr"
)

// APIVersion is the one API version of the documents of a machine
// configuration, and the version of the legacy document.
const APIVersion = "v1alpha1"

// MaxClear is the longest text sent in clear, in bytes.
const MaxClear = 512

// maxHostname is the longest host name of FormatHostname (RFC 1123).
const maxHostname = 253

// maxKernelParam is the longest name of FormatKernelParam.
const maxKernelParam = 253

func isKernelParam(s string) bool {
	return len(s) <= maxKernelParam && reKernelParam.MatchString(s)
}

// isRegistryHost says whether s names a registry: "*", or a host name with
// an optional port of 1 to 65535 written without leading zeros.
func isRegistryHost(s string) bool {
	if s == "*" {
		return true
	}
	host, port, hasPort := strings.Cut(s, ":")
	if hasPort {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return false
		}
	}
	return isHostname(host)
}

// isHostname says whether s has the form of a host name: and never the
// form of an address, whose last label is all digits (10.0.0.2, 10.1), so
// that a name is never taken for another machine's address.
func isHostname(s string) bool {
	if len(s) > maxHostname || !reHostname.MatchString(s) {
		return false
	}
	last := s[strings.LastIndexByte(s, '.')+1:]
	return strings.Trim(last, "0123456789") != ""
}

var (
	reEnum        = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9 ._:+/-]{0,63}$`)
	rePortRange   = regexp.MustCompile(`^[0-9]{1,5}(-[0-9]{1,5})?$`)
	reSize        = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)? ?([A-Za-z]{1,3}|%)?$`)
	reName        = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,61}[a-z0-9])?$`)
	reHostname    = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)*$`)
	reKernelParam = regexp.MustCompile(`^[a-z0-9_:-]+([./][a-z0-9_:-]+)*$`)
	reKernel      = regexp.MustCompile(`^[0-9]{1,3}\.[0-9]{1,3}(\.[0-9]{1,4})?(-[A-Za-z0-9][A-Za-z0-9._+-]{0,40})?$`)
	reVersion     = regexp.MustCompile(`^v?[0-9]{1,5}\.[0-9]{1,5}(\.[0-9]{1,5})?(-(alpha|beta|rc)\.[0-9]{1,3})?(-[0-9]{1,5}-g[0-9a-f]{7,40})?(-dirty)?$`)
	// host[:port]/path[:tag][@sha256:digest]. The host needs a dot, a port
	// or to be "localhost", so that one bare word is never an image.
	reImage = regexp.MustCompile(`^([a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+(:[0-9]{1,5})?|localhost(:[0-9]{1,5})?|[a-z0-9]([a-z0-9-]*[a-z0-9])?:[0-9]{1,5})` +
		`(/[a-z0-9]+([._-]+[a-z0-9]+)*)+` +
		`(:[A-Za-z0-9_][A-Za-z0-9._-]{0,127})?(@sha256:[a-f0-9]{64})?$`)
)

// keywords is the closed vocabulary of FormatKeyword: words that the Talos
// machinery defines as the values of the reviewed keyword fields. A word of
// this public list tells nothing about the owner beyond the choice itself.
var keywords = map[string]bool{
	// machine.type
	"controlplane": true, "worker": true, "init": true,
	// the CNI
	"flannel": true, "custom": true, "none": true,
	// the kube-proxy mode
	"nftables": true, "iptables": true, "ipvs": true,
	// authorizer types
	"Node": true, "RBAC": true, "Webhook": true,
	// Flannel backends
	"vxlan": true, "host-gw": true, "wireguard": true, "udp": true,
	// the network mode and the security profile of a container
	"host": true, "restricted": true, "privileged": true,
}

var reWord = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,31}$`)

// Word says whether s is one short word. It is for what Talos reports about
// itself (the state of a service, the stage of a machine), where the words
// come from Talos. It is not a form of the reviewed list: in a configuration
// any short word could be the owner's.
func Word(s string) bool { return reWord.MatchString(s) }

// StringFormats are the forms a reviewed string path may name. Each returns
// the text to send, or false when the string does not have the form.
var StringFormats = map[Format]func(string) (string, bool){
	FormatKind:         func(s string) (string, bool) { return s, documentKinds()[s] },
	FormatAPIVersion:   func(s string) (string, bool) { return s, s == APIVersion },
	FormatName:         matching(reName),
	FormatKeyword:      func(s string) (string, bool) { return s, keywords[s] },
	FormatVersion:      matching(reVersion),
	FormatKernel:       matching(reKernel),
	FormatHostname:     func(s string) (string, bool) { return s, isHostname(s) },
	FormatImage:        matching(reImage),
	FormatKernelParam:  func(s string) (string, bool) { return s, isKernelParam(s) },
	FormatRegistryHost: func(s string) (string, bool) { return s, isRegistryHost(s) },
	FormatIP:           func(s string) (string, bool) { return parsed(FormatAddr, s) },
	FormatCIDR:         func(s string) (string, bool) { return parsed(FormatPrefix, s) },
}

func matching(re *regexp.Regexp) func(string) (string, bool) {
	return func(s string) (string, bool) { return s, re.MatchString(s) }
}

// Render returns the text of v for sending in clear as form f, or false when
// v does not have that form. The text of a typed value is produced from the
// typed value, never copied from owner input.
func Render(f Format, shape Shape, v reflect.Value) (string, bool) {
	s, ok := render(f, shape, v)
	if !ok || len(s) > MaxClear {
		return "", false
	}
	return s, true
}

func render(f Format, shape Shape, v reflect.Value) (string, bool) {
	switch f {
	case FormatBool:
		if shape != ShapeBool || v.Kind() != reflect.Bool {
			return "", false
		}
		return strconv.FormatBool(v.Bool()), true
	case FormatInt:
		if shape != ShapeInt || !v.CanInt() {
			return "", false
		}
		return strconv.FormatInt(v.Int(), 10), true
	case FormatUint:
		if shape != ShapeUint || !v.CanUint() {
			return "", false
		}
		return strconv.FormatUint(v.Uint(), 10), true
	case FormatFloat:
		if shape != ShapeFloat || !v.CanFloat() {
			return "", false
		}
		return strconv.FormatFloat(v.Float(), 'g', -1, 64), true
	case FormatDuration:
		if shape != ShapeDuration || v.Type() != durationType {
			return "", false
		}
		return time.Duration(v.Int()).String(), true
	case FormatEnum:
		// The integer kind is what makes an enum safe: its text comes from
		// code, selected by a number.
		if shape != ShapeEnum || !isIntKind(v.Kind()) {
			return "", false
		}
		s, ok := ownText(v)
		if !ok || !reEnum.MatchString(s) {
			return "", false
		}
		return s, true
	case FormatAddr, FormatPrefix, FormatAddrPort, FormatMAC, FormatPortRange, FormatSize:
		if shape != ShapeCustom {
			return "", false
		}
		s, ok := ownText(v)
		if !ok {
			return "", false
		}
		return parsed(f, s)
	}
	if form, ok := StringFormats[f]; ok {
		if (shape != ShapeString && shape != ShapeMapKey) || v.Kind() != reflect.String {
			return "", false
		}
		return form(v.String())
	}
	return "", false
}

// parsed reads s as form f and prints it again from the parsed value.
func parsed(f Format, s string) (string, bool) {
	switch f {
	case FormatAddr:
		a, err := netip.ParseAddr(s)
		if err != nil || a.Zone() != "" {
			return "", false
		}
		return a.String(), true
	case FormatPrefix:
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return "", false
		}
		return p.String(), true
	case FormatAddrPort:
		p, err := netip.ParseAddrPort(s)
		if err != nil || p.Addr().Zone() != "" {
			return "", false
		}
		return p.String(), true
	case FormatMAC:
		m, err := net.ParseMAC(s)
		if err != nil {
			return "", false
		}
		return m.String(), true
	case FormatPortRange:
		if !rePortRange.MatchString(s) {
			return "", false
		}
		for _, part := range strings.Split(s, "-") {
			if n, err := strconv.Atoi(part); err != nil || n > 65535 {
				return "", false
			}
		}
		return s, true
	case FormatSize:
		if !reSize.MatchString(s) {
			return "", false
		}
		return s, true
	}
	return "", false
}

// own returns v as a value that can be asked for its own methods: v itself
// when it can be taken as an interface, with a pointer to a copy so that
// methods on the pointer are found too.
func own(v reflect.Value) (any, bool) {
	if !v.IsValid() || !v.CanInterface() {
		return nil, false
	}
	p := reflect.New(v.Type())
	p.Elem().Set(v)
	return p.Interface(), true
}

// ownText is the text a self-writing value gives for itself, when that is
// one scalar.
func ownText(v reflect.Value) (string, bool) {
	x, ok := own(v)
	if !ok {
		return "", false
	}
	if tm, ok := x.(encoding.TextMarshaler); ok {
		b, err := tm.MarshalText()
		if err != nil {
			return "", false
		}
		return string(b), true
	}
	if ym, ok := x.(yaml.Marshaler); ok {
		out, err := ym.MarshalYAML()
		if err != nil {
			return "", false
		}
		switch o := out.(type) {
		case string:
			return o, true
		case fmt.Stringer:
			return o.String(), true
		case *yaml.Node:
			if o != nil && o.Kind == yaml.ScalarNode {
				return o.Value, true
			}
		}
		if rv := reflect.ValueOf(out); rv.IsValid() {
			switch {
			case rv.CanInt():
				return strconv.FormatInt(rv.Int(), 10), true
			case rv.CanUint():
				return strconv.FormatUint(rv.Uint(), 10), true
			case rv.Kind() == reflect.String:
				return rv.String(), true
			}
		}
	}
	return "", false
}

// Canonical returns the bytes that stand for the value of a leaf when it is
// digested: equal values give equal bytes. The first byte names the shape,
// so that the number 1 and the text "1" differ.
func Canonical(shape Shape, v reflect.Value) ([]byte, error) {
	switch shape {
	case ShapeBool:
		return []byte("b:" + strconv.FormatBool(v.Bool())), nil
	case ShapeInt:
		return []byte("i:" + strconv.FormatInt(v.Int(), 10)), nil
	case ShapeDuration:
		return []byte("d:" + strconv.FormatInt(v.Int(), 10)), nil
	case ShapeUint:
		return []byte("u:" + strconv.FormatUint(v.Uint(), 10)), nil
	case ShapeFloat:
		return []byte("f:" + strconv.FormatFloat(v.Float(), 'g', -1, 64)), nil
	case ShapeString, ShapeMapKey:
		if v.Kind() != reflect.String {
			return nil, fmt.Errorf("allowlist: a %s leaf of kind %s", shape, v.Kind())
		}
		return []byte("s:" + v.String()), nil
	case ShapeBytes:
		b := make([]byte, 0, v.Len()+2)
		b = append(b, "x:"...)
		for i := range v.Len() {
			b = append(b, byte(v.Index(i).Uint()))
		}
		return b, nil
	case ShapeAny:
		if !v.CanInterface() {
			return nil, fmt.Errorf("allowlist: a free-form value that cannot be read")
		}
		var sb strings.Builder
		sb.WriteString("a:")
		if err := canonAny(&sb, v.Interface()); err != nil {
			return nil, err
		}
		return []byte(sb.String()), nil
	case ShapeEnum, ShapeCustom, ShapeRecursive:
		x, ok := own(v)
		if !ok {
			return nil, fmt.Errorf("allowlist: a %s value that cannot be read", shape)
		}
		b, err := yaml.Marshal(x)
		if err != nil {
			return nil, fmt.Errorf("allowlist: a %s value that cannot be encoded", shape)
		}
		return append([]byte("y:"), b...), nil
	}
	return nil, fmt.Errorf("allowlist: no canonical form for shape %q", shape)
}

// canonAny writes a free-form value in a form that does not depend on map
// order or on a YAML library: every string is written with its length.
func canonAny(sb *strings.Builder, x any) error {
	switch t := x.(type) {
	case nil:
		sb.WriteString("n;")
	case string:
		fmt.Fprintf(sb, "s%d:%s;", len(t), t)
	case bool:
		fmt.Fprintf(sb, "b%t;", t)
	case map[string]any:
		keys := make([]string, 0, len(t))
		for k := range t {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		fmt.Fprintf(sb, "m%d{", len(keys))
		for _, k := range keys {
			fmt.Fprintf(sb, "k%d:%s=", len(k), k)
			if err := canonAny(sb, t[k]); err != nil {
				return err
			}
		}
		sb.WriteString("}")
	case []any:
		fmt.Fprintf(sb, "l%d[", len(t))
		for _, e := range t {
			if err := canonAny(sb, e); err != nil {
				return err
			}
		}
		sb.WriteString("]")
	default:
		rv := reflect.ValueOf(x)
		switch {
		case rv.CanInt():
			fmt.Fprintf(sb, "i%d;", rv.Int())
		case rv.CanUint():
			fmt.Fprintf(sb, "u%d;", rv.Uint())
		case rv.CanFloat():
			fmt.Fprintf(sb, "f%s;", strconv.FormatFloat(rv.Float(), 'g', -1, 64))
		default:
			b, err := yaml.Marshal(x)
			if err != nil {
				return fmt.Errorf("allowlist: a free-form value of type %T that cannot be encoded", x)
			}
			fmt.Fprintf(sb, "y%d:%s;", len(b), b)
		}
	}
	return nil
}

var (
	reInt  = regexp.MustCompile(`^-?[0-9]{1,19}$`)
	reUint = regexp.MustCompile(`^[0-9]{1,20}$`)
)

// HasForm says whether the text s is what Render sends for a value of form
// f: the question of whoever receives a clear value and holds nothing but
// its text. A text that Render would have printed otherwise (an address
// that is not in its canonical form, a number with a sign it does not
// need) does not have the form.
func HasForm(f Format, s string) bool {
	if len(s) > MaxClear {
		return false
	}
	switch f {
	case FormatBool:
		return s == "true" || s == "false"
	case FormatInt:
		n, err := strconv.ParseInt(s, 10, 64)
		return reInt.MatchString(s) && err == nil && strconv.FormatInt(n, 10) == s
	case FormatUint:
		n, err := strconv.ParseUint(s, 10, 64)
		return reUint.MatchString(s) && err == nil && strconv.FormatUint(n, 10) == s
	case FormatFloat:
		x, err := strconv.ParseFloat(s, 64)
		return err == nil && strconv.FormatFloat(x, 'g', -1, 64) == s
	case FormatDuration:
		d, err := time.ParseDuration(s)
		return err == nil && d.String() == s
	case FormatEnum:
		return reEnum.MatchString(s)
	case FormatAddr, FormatPrefix, FormatAddrPort, FormatMAC, FormatPortRange, FormatSize:
		text, ok := parsed(f, s)
		return ok && text == s
	}
	if form, ok := StringFormats[f]; ok {
		text, ok := form(s)
		return ok && text == s
	}
	return false
}

// DocumentKind says whether kind is a kind of document in the committed
// lists, or the legacy document.
func DocumentKind(kind string) bool { return kind == LegacyKind || documentKinds()[kind] }

// ShapesAgree says whether a value the agent walks, of shape walked, is
// one a list entry of shape listed speaks of: the same shape, or an integer
// of either sign where the other is one (Talos 1.15 types a container's user
// and group uint32, 1.14 int32). Rendered by RenderAs, the number is the
// same text.
func ShapesAgree(listed, walked Shape) bool {
	if listed == walked {
		return true
	}
	integer := func(s Shape) bool { return s == ShapeInt || s == ShapeUint }
	return integer(listed) && integer(walked)
}

// RenderAs renders a walked value of shape walked in the format of an entry
// of shape listed, when the two agree: an unsigned value under an int
// format when it fits in one, a signed one under a uint format when it is
// not negative.
func RenderAs(f Format, listed, walked Shape, v reflect.Value) (string, bool) {
	const maxInt64 = 1<<63 - 1 // math.MaxInt64, without a package the agent does not import
	if !ShapesAgree(listed, walked) {
		return "", false
	}
	switch {
	case listed == walked:
		return Render(f, walked, v)
	case f == FormatInt && walked == ShapeUint && v.CanUint() && v.Uint() <= maxInt64:
		return strconv.FormatUint(v.Uint(), 10), true
	case f == FormatUint && walked == ShapeInt && v.CanInt() && v.Int() >= 0:
		return strconv.FormatInt(v.Int(), 10), true
	}
	return "", false
}
