// Package content decides what a chunk of a snapshot may carry.
//
// An agent runs in somebody else's cluster, and the hub does not take its
// word for what is a secret. The agent sends a value in clear only at a
// place its allow-list names, in the form the list names there, and as a
// keyed digest otherwise (docs/design/agent-observe.md). The hub is built
// from the same module and holds the same lists, so it asks the same
// question again of everything it is sent, before it keeps any of it:
//
//   - an object is of a machine named by an address, or of the cluster for
//     the kinds that are the cluster's, and of a kind the hub knows: a
//     document kind of a supported Talos line, one of the things Talos
//     reports about itself, one of the few Kubernetes objects the agent
//     reads, or a kind of setting;
//   - a value is exactly one of clear, digest or withheld;
//   - a value in clear stands at a path where a list allows one, in the
//     form the list names; a path no list knows is refused whatever its
//     value, because the text of a path is the agent's too;
//   - nothing in clear has the form of key material, and nothing in clear
//     stands at a path whose last name is that of a secret, but for the one
//     entry of the lists that is so named and is a number of 16 bits
//     (secretNamed).
//
// The check is of form, not of truth. A value in clear is one the lists
// allow in the form they name, and the hub cannot tell what an agent put
// into that form.
//
// A chunk that fails is refused whole. The refusal names the rule and the
// place by number, never a value and never the text of a path.
package content

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"regexp"
	"strings"
	"sync"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// What one chunk and one snapshot may hold.
const (
	// MaxChunkBytes is the largest chunk on the wire.
	MaxChunkBytes = 1 << 20
	// MaxChunkObjects and MaxChunkFields bound what one chunk decodes into.
	MaxChunkObjects = 4096
	MaxChunkFields  = 65536
	// MaxChunkProblems bounds the problems of one chunk.
	MaxChunkProblems = 4096
	// MaxChunks is the largest chunk count of a snapshot.
	MaxChunks = 256
	// MaxSnapshotBytes is the most all chunks of one snapshot hold on the
	// wire.
	MaxSnapshotBytes = 16 << 20
	// MaxPathBytes is the longest path of a field.
	MaxPathBytes = 512
)

// The kinds of objects that are not documents of the configuration, and the
// prefix of those that are. internal/agent/observe has the same names, and
// a test there holds the two together.
const (
	ConfigKindPrefix  = "config/"
	KindMember        = "talos/member"
	KindVersion       = "talos/version"
	KindMachineStatus = "talos/machine-status"
	KindService       = "talos/service"
	KindEtcdMember    = "talos/etcd-member"
	WhatConfig        = "config"

	// The system components (sent only to a hub whose session says it
	// takes them). The two kinds of kube-system's workloads are of the
	// cluster: their machine is empty.
	KindStaticPod     = "talos/static-pod"
	KindKubeletStatus = "talos/kubelet-status"
	KindEtcdStatus    = "talos/etcd-status"
	KindDeployment    = "kube/deployment"
	KindDaemonSet     = "kube/daemonset"

	// KindDrainHold is a pod that disruption budgets hold now, of the
	// machine its node is, named by the pod's UID (sent only by a manage
	// agent to a hub whose session says it takes them): names and counts.
	KindDrainHold = "kube/drain-hold"
	// KindDrainHoldsRead says that the pass read the budgets: without it,
	// no hold in a snapshot says that nothing holds. It belongs to the
	// cluster, and has no name and no field.
	KindDrainHoldsRead = "kube/drain-holds-read"

	// KindPinnedPod is a pod a drain could not move, of the machine its
	// node is, named by the pod's UID: its claim is bound to a volume whose
	// required node affinity fits only that node (sent only by a manage
	// agent to a hub whose session says it takes them): names only.
	KindPinnedPod = "kube/pinned-pod"
	// KindPinnedPodsRead says that the pass read the volumes: without it,
	// no pinned pod in a snapshot says that none is. It belongs to the
	// cluster, and has no name and no field.
	KindPinnedPodsRead = "kube/pinned-pods-read"
)

// ofTheCluster are the kinds whose objects and problems belong to the
// cluster as a whole: their machine is empty, never an address.
var ofTheCluster = map[string]bool{KindDeployment: true, KindDaemonSet: true, KindDrainHoldsRead: true, KindPinnedPodsRead: true}

// controlPlanePods are the names a static pod object may have.
var controlPlanePods = map[string]bool{"kube-apiserver": true, "kube-controller-manager": true, "kube-scheduler": true}

// ErrRefused is wrapped by every refusal of a chunk's content.
var ErrRefused = errors.New("the chunk carries what a snapshot may not")

// ErrTooLarge is wrapped by the refusal of a snapshot that holds more than
// the hub takes of one: nothing is wrong with what it carries.
var ErrTooLarge = errors.New("the snapshot is larger than the hub takes")

// HeldBytes is how much memory the hub counts for a decoded chunk while it
// is held: more than its bytes on the wire, because every object, field and
// value is a structure of its own (a chunk of small fields takes about six
// and a half times its wire size). The figure is an upper estimate; a test
// holds it against what decoding allocates.
func HeldBytes(m *linkv1alpha1.SnapshotChunkRequest) int64 {
	const perMessage, perObject, perField, perProblem = 512, 320, 288, 192
	n := int64(perMessage)
	for _, o := range m.GetObjects() {
		n += perObject + int64(len(o.GetMachine())+len(o.GetKind())+len(o.GetName().GetClear())+len(o.GetName().GetDigest()))
		for _, f := range o.GetFields() {
			n += perField + int64(len(f.GetPath())+len(f.GetValue().GetClear())+len(f.GetValue().GetDigest()))
		}
	}
	for _, p := range m.GetProblems() {
		n += perProblem + int64(len(p.GetMachine())+len(p.GetWhat())+len(p.GetCode()))
	}
	return n
}

func refused(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{ErrRefused}, args...)...)
}

// problemCodes are the codes of a Problem (internal/agent/observe).
var problemCodes = map[string]bool{
	"read-failed": true, "permission-denied": true, "config-not-understood": true, "no-usable-address": true,
	"too-many": true, "too-large": true, "talos-line-not-supported": true, "no-api-server-addresses": true,
	"members-partial": true,
}

// form is what a value in clear must be at a path of what Talos reports
// about itself.
type form int

const (
	digestOnly   form = iota // never in clear
	flag                     // "true" or "false"
	word                     // one short word (allowlist.Word)
	version                  // allowlist.FormatVersion
	address                  // an address without a zone
	image                    // allowlist.FormatImage
	count                    // a whole number of at most six digits
	hostname                 // allowlist.FormatHostname: a member's host name
	memberID                 // an etcd member id: lowercase hexadecimal, at most 16 digits
	kernel                   // allowlist.FormatKernel: a kernel release
	unixSeconds              // a time as whole seconds since 1970, 10 or 11 digits
	dnsLabel                 // a Kubernetes name of the DNS label form: a namespace
	dnsSubdomain             // a Kubernetes name of the DNS subdomain form: a pod, a budget
	kubeKind                 // a Kubernetes kind: a letter, then letters and digits
)

// reported is, for each kind of what Talos reports about itself, every path
// an object may have and the form of a clear value there: the paths and
// forms of the agent's collector (internal/agent/observe/collect.go), and
// no other.
var reported = map[string][]struct {
	path *regexp.Regexp
	form form
}{
	KindMember: {
		{regexp.MustCompile(`^hostname$`), hostname},
		{regexp.MustCompile(`^id$`), digestOnly},
		{regexp.MustCompile(`^machineType$`), word},
		{regexp.MustCompile(`^controlPlane$`), flag},
		{regexp.MustCompile(`^addresses\[[0-9]{1,3}\]$`), address},
	},
	KindVersion: {
		{regexp.MustCompile(`^tag$`), version},
		{regexp.MustCompile(`^(os|arch)$`), word},
		{regexp.MustCompile(`^kernel$`), kernel},
	},
	KindMachineStatus: {
		{regexp.MustCompile(`^stage$`), word},
		{regexp.MustCompile(`^ready$`), flag},
		{regexp.MustCompile(`^bootTime$`), unixSeconds},
		{regexp.MustCompile(`^unmetConditions\[[0-9]{1,3}\]\.name$`), word},
		{regexp.MustCompile(`^unmetConditions\[[0-9]{1,3}\]\.reason$`), digestOnly},
	},
	KindService: {
		{regexp.MustCompile(`^state$`), word},
		{regexp.MustCompile(`^health\.(unknown|healthy)$`), flag},
		{regexp.MustCompile(`^health\.lastMessage$`), digestOnly},
	},
	KindEtcdMember: {
		{regexp.MustCompile(`^hostname$`), hostname},
		{regexp.MustCompile(`^learner$`), flag},
	},
	KindStaticPod: {
		{regexp.MustCompile(`^(ready|imagesCut)$`), flag},
		{regexp.MustCompile(`^images\[[0-9]{1,2}\]$`), image},
	},
	KindKubeletStatus: {
		{regexp.MustCompile(`^image$`), image},
	},
	KindEtcdStatus: {
		{regexp.MustCompile(`^version$`), version},
		{regexp.MustCompile(`^memberId$`), memberID},
		{regexp.MustCompile(`^errors$`), count},
		{regexp.MustCompile(`^hasLeader$`), flag},
	},
	KindDeployment:     workloadPaths,
	KindDaemonSet:      workloadPaths,
	KindDrainHoldsRead: {},
	KindDrainHold: {
		{regexp.MustCompile(`^namespace$`), dnsLabel},
		{regexp.MustCompile(`^(pod|controllerName)$`), dnsSubdomain},
		{regexp.MustCompile(`^budgets\[[0-7]\]$`), dnsSubdomain},
		{regexp.MustCompile(`^(disruptionsAllowed|currentHealthy|desiredHealthy|expectedPods)$`), count},
		{regexp.MustCompile(`^always$`), flag},
		{regexp.MustCompile(`^controllerKind$`), kubeKind},
	},
	KindPinnedPodsRead: {},
	KindPinnedPod: {
		{regexp.MustCompile(`^namespace$`), dnsLabel},
		{regexp.MustCompile(`^(pod|claim|controllerName)$`), dnsSubdomain},
		{regexp.MustCompile(`^controllerKind$`), kubeKind},
	},
}

// workloadPaths are the paths of a Deployment's or a DaemonSet's object:
// counts and images, the printed columns of a Table.
var workloadPaths = []struct {
	path *regexp.Regexp
	form form
}{
	{regexp.MustCompile(`^(desired|ready)$`), count},
	{regexp.MustCompile(`^imagesCut$`), flag},
	{regexp.MustCompile(`^images\[[0-9]{1,2}\]$`), image},
}

var reCount = regexp.MustCompile(`^(0|[1-9][0-9]{0,5})$`)

// reUnixSeconds is a time between 2001 and 5138 in whole seconds.
var reUnixSeconds = regexp.MustCompile(`^[1-9][0-9]{9,10}$`)

// The forms of Kubernetes' names (k8s.io/apimachinery validation), and
// of a UID as the API server makes it.
var (
	reDNSLabel     = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?$`)
	reDNSSubdomain = regexp.MustCompile(`^[a-z0-9]([-a-z0-9.]{0,251}[a-z0-9])?$`)
	reKubeKind     = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9]{0,62}$`)
	reUID          = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// reMemberID is an etcd member id as strconv.FormatUint(id, 16) writes it.
var reMemberID = regexp.MustCompile(`^[1-9a-f][0-9a-f]{0,15}$`)

func (f form) has(s string) bool {
	switch f {
	case flag:
		return s == "true" || s == "false"
	case word:
		return allowlist.Word(s)
	case version:
		return allowlist.HasForm(allowlist.FormatVersion, s)
	case address:
		return IsAddress(s)
	case image:
		return allowlist.HasForm(allowlist.FormatImage, s)
	case count:
		return reCount.MatchString(s)
	case hostname:
		return allowlist.HasForm(allowlist.FormatHostname, s)
	case memberID:
		return reMemberID.MatchString(s)
	case kernel:
		return allowlist.HasForm(allowlist.FormatKernel, s)
	case unixSeconds:
		return reUnixSeconds.MatchString(s)
	case dnsLabel:
		return reDNSLabel.MatchString(s)
	case dnsSubdomain:
		return reDNSSubdomain.MatchString(s)
	case kubeKind:
		return reKubeKind.MatchString(s)
	}
	return false
}

// IsVersion says whether s has the form of a version as Talos prints its
// own, the form a snapshot's versions are held to: the agent's version in
// a Hello is held to it too.
func IsVersion(s string) bool { return version.has(s) }

// IsAddress says whether s names a machine: an address without a zone, in
// the form it is printed in.
func IsAddress(s string) bool {
	a, err := netip.ParseAddr(s)
	return err == nil && a.Zone() == "" && a.String() == s
}

var (
	listsOnce sync.Once
	lists     []*allowlist.List
)

// supported returns the lists of the supported Talos lines. A list that
// does not load is left out: nothing is then allowed by it.
func supported() []*allowlist.List {
	listsOnce.Do(func() {
		for _, line := range allowlist.Lines {
			if l, err := allowlist.Load(line); err == nil {
				lists = append(lists, l)
			}
		}
	})
	return lists
}

// lookup asks every list for a template path of a document kind. known says
// that a list has the path; clear, that a list allows a value of the given
// shapes in clear there and the text has the form it names.
func lookup(docKind, template, text string, isKey bool) (known, clear bool) {
	for _, l := range supported() {
		e, ok := l.Lookup(docKind, template)
		if !ok {
			continue
		}
		known = true
		if e.Class == allowlist.Clear && (e.Shape == allowlist.ShapeMapKey) == isKey && allowlist.HasForm(e.Format, text) {
			clear = true
		}
	}
	return known, clear
}

var reKeyDigest = regexp.MustCompile(`^#[0-9a-f]{32}$`)

// template turns the path of a field of a configuration document, as it is
// sent, into the path of the lists: "[3]" becomes "[]" and the key of a map
// "{}". A key is a digest ("{#...}") or, where a list allows the keys of
// that map in clear, its text ("{=...}"). ok is false for a path that is
// not in that form, or whose clear key no list allows.
func template(docKind, path string) (string, bool) {
	var t strings.Builder
	for i := 0; i < len(path); i++ {
		switch c := path[i]; {
		case c == '[':
			j := strings.IndexByte(path[i:], ']')
			if j < 2 || j > 7 {
				return "", false
			}
			for _, d := range []byte(path[i+1 : i+j]) {
				if d < '0' || d > '9' {
					return "", false
				}
			}
			t.WriteString("[]")
			i += j
		case c == '{':
			j := strings.IndexByte(path[i:], '}')
			if j < 2 {
				return "", false
			}
			key := path[i+1 : i+j]
			if !reKeyDigest.MatchString(key) {
				if key[0] != '=' || strings.ContainsAny(key, "{[]") {
					return "", false
				}
				if _, clear := lookup(docKind, t.String()+"{}"+allowlist.KeySuffix, key[1:], true); !clear {
					return "", false
				}
			}
			t.WriteString("{}")
			i += j
		case c == '.' || c == '_' || c == '-' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z':
			t.WriteByte(c)
		default:
			return "", false
		}
	}
	return t.String(), true
}

// keyMaterial are the forms of key material the hub recognises in a text: a
// PEM block, and the base64 text of one.
var keyMaterial = [][]byte{[]byte("-----BEGIN"), []byte("LS0tLS1CRUdJTi")}

// HasKeyMaterial reports whether a text has the form of key material. It is
// the hub's rule for that form in what an agent sends. An owner's intent
// is held to its own, narrower rule of private keys (package intent).
func HasKeyMaterial(s string) bool { return hasKeyMaterial(s) }

func hasKeyMaterial(s string) bool {
	for _, form := range keyMaterial {
		if bytes.Contains([]byte(s), form) {
			return true
		}
	}
	return false
}

// secretName are the endings of the name of a field that holds a secret.
var secretName = []string{"key", "token", "secret", "password", "passphrase"}

// secretNamed are the entries of the lists that hold a value in clear
// although their name ends like that of a secret: by document kind and
// path of the lists. The bond setting adUserPortKey is a number of 16 bits
// of the link aggregation protocol, not a key. A test holds this list
// against the lists themselves.
var secretNamed = map[[2]string]bool{
	{"BondConfig", "adUserPortKey"}:                                           true,
	{allowlist.LegacyKind, "machine.network.interfaces[].bond.adUserPortKey"}: true,
}

func namesSecret(path string) bool {
	last := path[strings.LastIndexByte(path, '.')+1:]
	if i := strings.IndexAny(last, "[{"); i >= 0 {
		last = last[:i]
	}
	last = strings.ToLower(last)
	for _, ending := range secretName {
		if strings.HasSuffix(last, ending) {
			return true
		}
	}
	return false
}

var reEtcdID = regexp.MustCompile(`^[0-9a-f]{1,16}$`)

// value holds one value against the rule of its place. allowed says whether
// the text of a clear value is allowed there.
func value(where string, v *linkv1alpha1.ObservedValue, path string, exempt bool, allowed func(text string) bool) error {
	switch f := v.GetForm().(type) {
	case *linkv1alpha1.ObservedValue_Clear:
		switch {
		case len(f.Clear) > allowlist.MaxClear:
			return refused("%s: a value in clear of more than %d bytes", where, allowlist.MaxClear)
		case hasKeyMaterial(f.Clear):
			return refused("%s: a value in clear that has the form of key material", where)
		case namesSecret(path) && !exempt:
			return refused("%s: a value in clear at a path that names a secret", where)
		case !allowed(f.Clear):
			return refused("%s: a value in clear where no list allows one, or not in the form the list names there", where)
		}
	case *linkv1alpha1.ObservedValue_Digest:
		if len(f.Digest) != 32 {
			return refused("%s: a digest that is not 32 bytes", where)
		}
	case *linkv1alpha1.ObservedValue_Withheld:
		if f.Withheld != linkv1alpha1.Withheld_WITHHELD_SECRET && f.Withheld != linkv1alpha1.Withheld_WITHHELD_UNREADABLE {
			return refused("%s: a withheld value without a known reason", where)
		}
	default:
		return refused("%s: a value that is neither clear, a digest nor withheld", where)
	}
	return nil
}

// Check decides whether the hub takes the content of a chunk. It returns
// nil, or an error that wraps ErrRefused and names the rule and the place.
func Check(objects []*linkv1alpha1.ObservedObject, problems []*linkv1alpha1.Problem) error {
	if len(objects) > MaxChunkObjects {
		return refused("more than %d objects", MaxChunkObjects)
	}
	if len(problems) > MaxChunkProblems {
		return refused("more than %d problems", MaxChunkProblems)
	}
	fields := 0
	for i, o := range objects {
		where := fmt.Sprintf("object %d", i)
		switch {
		case o == nil:
			return refused("%s: its machine is not named by an address", where)
		case ofTheCluster[o.GetKind()]:
			if o.GetMachine() != "" {
				return refused("%s: an object of the cluster named by a machine", where)
			}
		case !IsAddress(o.GetMachine()):
			return refused("%s: its machine is not named by an address", where)
		}
		if fields += len(o.GetFields()); fields > MaxChunkFields {
			return refused("more than %d fields", MaxChunkFields)
		}
		kind := o.GetKind()
		if strings.HasPrefix(kind, SettingsKindPrefix) {
			if err := checkSettings(where, o); err != nil {
				return err
			}
			continue
		}
		docKind, isConfig := strings.CutPrefix(kind, ConfigKindPrefix)
		rules, isReported := reported[kind]
		switch {
		case isConfig && allowlist.DocumentKind(docKind):
		case isReported:
		default:
			return refused("%s: a kind the hub does not know", where)
		}
		// allowedAt answers for a path of this object: whether an object of
		// its kind may have the path at all, and which clear text may stand
		// there.
		allowedAt := func(path string) (known, exempt bool, allowed func(string) bool) {
			if isConfig {
				t, ok := template(docKind, path)
				if !ok {
					return false, false, nil
				}
				if known, _ := lookup(docKind, t, "", false); !known {
					return false, false, nil
				}
				return true, secretNamed[[2]string{docKind, t}], func(text string) bool { _, clear := lookup(docKind, t, text, false); return clear }
			}
			for _, r := range rules {
				if r.path.MatchString(path) {
					return true, false, r.form.has
				}
			}
			return false, false, nil
		}
		if kind == KindDrainHold && o.GetName() == nil {
			return refused("%s: a held pod without its UID", where)
		}
		if kind == KindPinnedPod && o.GetName() == nil {
			return refused("%s: a pinned pod without its UID", where)
		}
		if o.GetName() != nil {
			var allowed func(string) bool
			switch {
			case isConfig && docKind != allowlist.LegacyKind:
				_, _, allowed = allowedAt("name")
			case kind == KindService:
				allowed = func(s string) bool { return allowlist.HasForm(allowlist.FormatName, s) }
			case kind == KindEtcdMember:
				allowed = reEtcdID.MatchString
			case kind == KindStaticPod:
				allowed = func(s string) bool { return controlPlanePods[s] }
			case kind == KindDrainHold, kind == KindPinnedPod:
				allowed = reUID.MatchString
			case ofTheCluster[kind] && kind != KindDrainHoldsRead && kind != KindPinnedPodsRead:
				allowed = func(s string) bool { return allowlist.HasForm(allowlist.FormatName, s) }
			}
			if allowed == nil {
				return refused("%s: a name on a kind that has none", where)
			}
			if err := value(where+", name", o.GetName(), "name", false, allowed); err != nil {
				return err
			}
		}
		last := ""
		for j, f := range o.GetFields() {
			where := fmt.Sprintf("object %d, field %d", i, j)
			path := f.GetPath()
			if f == nil || path == "" || len(path) > MaxPathBytes {
				return refused("%s: a path that is empty or longer than %d bytes", where, MaxPathBytes)
			}
			if j > 0 && path <= last {
				return refused("%s: the fields of an object are not sorted by path, or a path stands twice", where)
			}
			last = path
			if f.GetSetting() != "" {
				return refused("%s: a kind of setting outside the settings", where)
			}
			known, exempt, allowed := allowedAt(path)
			if !known {
				return refused("%s: a path that an object of its kind does not have in any list of the hub", where)
			}
			if err := value(where, f.GetValue(), path, exempt, allowed); err != nil {
				return err
			}
		}
	}
	for i, p := range problems {
		where := fmt.Sprintf("problem %d", i)
		_, isReported := reported[p.GetWhat()]
		switch {
		case p == nil || (p.GetMachine() != "" && !IsAddress(p.GetMachine())):
			return refused("%s: its machine is not named by an address", where)
		case ofTheCluster[p.GetWhat()] && p.GetMachine() != "":
			return refused("%s: a problem of the cluster named by a machine", where)
		case !isReported && p.GetWhat() != WhatConfig && p.GetWhat() != WhatSettings:
			return refused("%s: it names something the hub does not know", where)
		case !problemCodes[p.GetCode()]:
			return refused("%s: a code the hub does not know", where)
		}
	}
	return nil
}

// CheckWhole holds what only the whole snapshot shows: no object stands in
// it twice. Two objects are the same when they are of one machine, of one
// kind and have the same name; which of the two the view would be made of
// is nobody's to choose.
func CheckWhole(objects []*linkv1alpha1.ObservedObject) error {
	type key struct{ machine, kind, name string }
	seen := make(map[key]struct{}, len(objects))
	for i, o := range objects {
		k := key{machine: o.GetMachine(), kind: o.GetKind()}
		switch n := o.GetName().GetForm().(type) {
		case *linkv1alpha1.ObservedValue_Clear:
			k.name = "c" + n.Clear
		case *linkv1alpha1.ObservedValue_Digest:
			k.name = "d" + string(n.Digest)
		case *linkv1alpha1.ObservedValue_Withheld:
			k.name = "w"
		}
		if _, twice := seen[k]; twice {
			return refused("object %d of the snapshot: the same object of the same machine stands in the snapshot twice", i)
		}
		seen[k] = struct{}{}
	}
	return nil
}

// The numbers of the fields of link.proto that Count reads.
const (
	chunkObjects  = 9
	chunkProblems = 10
	objectFields  = 4
)

// Count walks the bytes of an encoded SnapshotChunkRequest before anything
// is decoded, and refuses a message with more objects, fields or problems
// than a chunk may hold. Decoding builds a structure for each of them, so a
// message of the largest size that is nothing but empty objects would cost
// many times its size before Check could count them. It allocates nothing
// per element.
func Count(b []byte) error {
	if len(b) > MaxChunkBytes {
		return refused("a chunk of more than %d bytes", MaxChunkBytes)
	}
	objects, fields, problems := 0, 0, 0
	each := func(b []byte, visit func(num protowire.Number, v []byte) bool) bool {
		for len(b) > 0 {
			num, typ, n := protowire.ConsumeTag(b)
			if n < 0 {
				return false
			}
			b = b[n:]
			var v []byte
			if typ == protowire.BytesType {
				v, n = protowire.ConsumeBytes(b)
			} else {
				n = protowire.ConsumeFieldValue(num, typ, b)
			}
			if n < 0 {
				return false
			}
			b = b[n:]
			if typ == protowire.BytesType && !visit(num, v) {
				return false
			}
		}
		return true
	}
	ok := each(b, func(num protowire.Number, v []byte) bool {
		switch num {
		case chunkObjects:
			if objects++; objects > MaxChunkObjects {
				return false
			}
			return each(v, func(num protowire.Number, _ []byte) bool {
				if num == objectFields {
					fields++
				}
				return fields <= MaxChunkFields
			})
		case chunkProblems:
			problems++
			return problems <= MaxChunkProblems
		}
		return true
	})
	if !ok {
		return refused("a chunk that is not well formed, or holds more than %d objects, %d fields or %d problems", MaxChunkObjects, MaxChunkFields, MaxChunkProblems)
	}
	return nil
}

// Decode reads an encoded SnapshotChunkRequest into m after Count has
// passed it. A field this build does not know is dropped and never kept.
func Decode(b []byte, m *linkv1alpha1.SnapshotChunkRequest) error {
	if err := Count(b); err != nil {
		return err
	}
	if err := (proto.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(b, m); err != nil {
		// The library's text may describe the bytes; the answer does not.
		return refused("a chunk that cannot be read")
	}
	return nil
}
