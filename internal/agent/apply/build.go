package apply

import (
	"bytes"
	"encoding/base64"
	"errors"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config"
	cfgdoc "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/container"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	talabels "github.com/siderolabs/talos/pkg/machinery/labels"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// judge is the comparison of a configuration with the intent; a variable
// only so that a test can show the check of the result going red.
var judge = compare.Machine

// marker is what the machinery's redaction puts in place of a secret.
const marker = constants.Redacted

// Build makes the configuration a machine is to run: the machine's active
// configuration (raw, secrets included, as the machine returned it) with the
// parts of the intent that the machine does not meet yet, patched in with
// Talos's own patcher, in memory. It returns the whole configuration, or a
// reason from the closed list and nothing.
//
// It refuses, in this order: a line the engine does not manage; a
// configuration the machinery cannot read; the redaction marker anywhere in
// the machine's configuration; an intent that is invalid on this machine or
// that the comparison cannot judge; an intent the machine meets already
// (no change); a result that holds the redaction marker anywhere, in text or
// inside an encoded value; a result that changes a field the line's
// classification refuses, or with a warning the request did not
// acknowledge; a result that changes, adds or removes a secret; a result in
// which the comparison does not find every path of the intent met.
//
// Neither the configuration nor anything the machinery says about it leaves
// this function: an error of the machinery may quote it.
func Build(raw []byte, tag string, leaves []intent.Leaf, ack []livelist.Word) (out []byte, why Reason) {
	defer func() {
		if recover() != nil {
			out, why = nil, ReasonUnexpected
		}
	}()
	l, ok := liveFor(tag)
	if !ok {
		return nil, ReasonLine
	}
	classes, _ := livelist.For(tag)
	if len(leaves) == 0 {
		return nil, ReasonNoChange
	}
	if holdsMarker(raw) {
		return nil, ReasonRedaction
	}
	before, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return nil, ReasonUnreadable
	}
	if leafHoldsMarker(before) {
		return nil, ReasonRedaction
	}

	// What the machine meets already is not patched again: Talos's merge
	// of a list adds its elements a second time.
	now, err := judge(raw, tag, leaves)
	if err != nil || len(now) != len(leaves) {
		return nil, ReasonNotJudged
	}
	var todo []intent.Leaf
	for i, r := range now {
		switch r.State {
		case linkclient.Matches:
		case linkclient.Differs, linkclient.Absent:
			todo = append(todo, leaves[i])
		default:
			return nil, ReasonInvalid
		}
	}
	if len(todo) == 0 {
		return nil, ReasonNoChange
	}
	patch, err := compare.Patch(todo)
	if err != nil {
		return nil, ReasonNotJudged
	}
	// As talosctl patch does it: the bytes in, the bytes out.
	o, err := configpatcher.Apply(configpatcher.WithBytes(raw), []configpatcher.Patch{patch})
	if err != nil {
		return nil, ReasonInvalid
	}
	out, err = o.Bytes()
	if err != nil {
		return nil, ReasonInvalid
	}
	if holdsMarker(out) {
		return nil, ReasonRedaction
	}
	after, err := configloader.NewFromBytes(out, configloader.WithNoValidation())
	if err != nil {
		return nil, ReasonInvalid
	}
	if leafHoldsMarker(after) {
		return nil, ReasonRedaction
	}

	if why := checkChanges(l, classes, before, after, ack); why != "" {
		return nil, why
	}

	result, err := judge(out, tag, leaves)
	if err != nil || len(result) != len(leaves) {
		return nil, ReasonNotMatched
	}
	for _, r := range result {
		if r.State != linkclient.Matches {
			return nil, ReasonNotMatched
		}
	}
	return out, ""
}

// checkChanges judges what a result changes on a machine, from the
// configuration before to the one after: nothing changed is no change;
// every changed leaf is judged by its class on the machine's line (a field
// refused there refuses, a word the request did not acknowledge refuses,
// and a document whose identity is gone needs removesDocument too); a
// taint put on a machine not proven a control plane, and a secret changed,
// added or removed, refuse. Build and BuildWhole hold their results to it
// alike.
func checkChanges(l live, classes livelist.Line, before, after config.Provider, ack []livelist.Word) Reason {
	fb, err := flatten(before)
	if err != nil {
		return ReasonUnreadable
	}
	fa, err := flatten(after)
	if err != nil {
		return ReasonInvalid
	}
	changed := changes(fb, fa)
	if len(changed) == 0 {
		return ReasonNoChange
	}
	// Every changed leaf is judged by its class (livelist.Classify): the
	// refused set refuses the machine, with the finer word where there is
	// one; a word the request did not acknowledge refuses it too. The
	// identity of a document the change adds is the class of its kind.
	for _, k := range changed {
		e := fb[k]
		if _, ok := fa[k]; ok {
			e = fa[k]
		}
		path := classPath(e.path)
		if identityLeaf(e) {
			path = nil
		}
		c := classes.Classify(e.kind, path)
		if c.Refused {
			switch {
			case l.deniedBy(e.kind, e.path) || deniedAsLegacy(l, e.kind, path):
				return ReasonDeniedByTalos
			case locksOut(e.kind, e.path) || locksOutAsLegacy(e.kind, path):
				return ReasonLocksOut
			}
			return ReasonNotLive
		}
		// A control plane renamed leaves a second Node at its address,
		// which the gates read as no API server there: never tried on a
		// stand, so refused until it is.
		if slices.Contains(c.Words, livelist.RenamesNode) && controlPlane(fb) {
			return ReasonNotLive
		}
		words := c.Words
		if _, kept := fa[k]; !kept && identityLeaf(e) {
			// A document's identity gone from the result: the whole
			// document goes, whatever its class.
			words = append(slices.Clone(words), livelist.RemovesDocument)
		}
		for _, w := range words {
			if !slices.Contains(ack, w) {
				return ReasonNotAcknowledged
			}
		}
	}
	if !provenControlPlane(fb) && workerTaint(fb, fa) {
		return ReasonWorkerTaint
	}
	if same, err := sameSecrets(before, after, fb, fa); err != nil || !same {
		return ReasonSecret
	}
	return ""
}

// holdsMarker says whether text holds the redaction marker, as it is or
// encoded as a value of bytes is encoded in a configuration.
func holdsMarker(text []byte) bool {
	if bytes.Contains(text, []byte(marker)) {
		return true
	}
	for _, form := range markerForms() {
		if bytes.Contains(text, []byte(form)) {
			return true
		}
	}
	return false
}

// markerForms are the base64 forms of the marker at each of the three
// alignments it can have inside a longer value, without the characters
// that depend on its neighbours.
func markerForms() []string {
	var out []string
	for pad := range 3 {
		enc := base64.StdEncoding.EncodeToString(append(bytes.Repeat([]byte{0}, pad), marker...))
		enc = strings.TrimRight(enc, "=")
		// The first characters carry the padding bytes, the last one may
		// carry bits of what follows.
		start := (pad*8 + 5) / 6
		if pad == 0 {
			start = 0
		}
		enc = enc[start : len(enc)-1]
		out = append(out, enc)
	}
	return out
}

// leafHoldsMarker says whether a value of the configuration, decoded, holds
// the marker: a text that is base64 of something that holds it.
func leafHoldsMarker(cfg config.Provider) bool {
	fl, err := flatten(cfg)
	if err != nil {
		return true
	}
	for _, e := range fl {
		if strings.Contains(e.value, marker) {
			return true
		}
		s := strings.Join(strings.Fields(e.text), "")
		for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
			if d, err := enc.DecodeString(s); err == nil && bytes.Contains(d, []byte(marker)) {
				return true
			}
		}
	}
	return false
}

// controlPlane says whether a flattened configuration is a control
// plane's (machine.type init or controlplane).
func controlPlane(f map[string]entry) bool {
	for _, e := range f {
		if e.kind == legacy && slices.Equal(e.path, []string{"machine", "type"}) {
			return e.text != "worker"
		}
	}
	// A configuration whose role cannot be read is taken for a control
	// plane's: a rename is refused.
	return true
}

// provenControlPlane says whether the configuration's machine type is one
// Talos takes for a control plane's (machine.ParseType): "init" or
// "controlplane". A type Talos takes for a worker's ("worker", the old
// "join", empty), one it cannot parse, or none read is not.
func provenControlPlane(f map[string]entry) bool {
	for _, e := range f {
		if e.kind == legacy && slices.Equal(e.path, []string{"machine", "type"}) {
			t, err := machine.ParseType(e.text)
			return err == nil && t.IsControlPlane()
		}
	}
	return false
}

// workerTaint says whether the change from fb to fa sets a taint key or
// changes its value or effect, in either place of taints. On a worker
// Talos writes the Node with the kubelet's own credentials, which
// Kubernetes (NodeRestriction) never lets change taints: the update is
// refused whole, with the labels and annotations of the same pass, and
// Talos only logs it. Removing a taint is let through: the Node is read
// for the taint it had to be gone (nodemeta.go).
func workerTaint(fb, fa map[string]entry) bool {
	before := taintsOf(fb)
	for t := range taintsOf(fa) {
		if !before[t] {
			return true
		}
	}
	return false
}

// nodeTaint is one taint a configuration sets: its key, and its value and
// effect as Talos parses them.
type nodeTaint struct {
	key string
	Taint
}

// taintsOf are the taints a flattened configuration sets, in either place:
// the machine configuration's nodeTaints and the KubeNodeConfig document's
// taints.
func taintsOf(f map[string]entry) map[nodeTaint]bool {
	out := map[nodeTaint]bool{}
	for _, e := range f {
		var key string
		switch {
		case e.kind == legacy && len(e.path) == 3 && e.path[0] == "machine" && e.path[1] == "nodeTaints":
			key = e.path[2]
		case e.kind == "KubeNodeConfig" && len(e.path) == 2 && e.path[0] == "taints":
			key = e.path[1]
		default:
			continue
		}
		v, eff := talabels.ParseTaint(e.text)
		out[nodeTaint{key, Taint{Value: v, Effect: eff}}] = true
	}
	return out
}

// entry is one leaf of a flattened configuration.
type entry struct {
	kind  string
	path  []string
	value string // the leaf as YAML writes it
	text  string // the leaf's text, for a scalar
	str   bool   // the leaf is a string
}

// flatten is every leaf of every document of a configuration, by a key of
// its document (kind and name) and its path; a list element is a step
// "[i]". An empty map or list is a leaf of its own.
func flatten(cfg config.Provider) (map[string]entry, error) {
	out := map[string]entry{}
	for _, d := range cfg.Documents() {
		kind, name := identity(d)
		c, err := container.New(d)
		if err != nil {
			return nil, err
		}
		b, err := c.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
		if err != nil {
			return nil, err
		}
		var m any
		if err := yaml.Unmarshal(b, &m); err != nil {
			return nil, err
		}
		docKey := kind + "\x01" + name + "\x01"
		if err := walk(m, nil, func(path []string, v any) error {
			y, err := yaml.Marshal(v)
			if err != nil {
				return err
			}
			e := entry{kind: kind, path: path, value: string(y)}
			if s, ok := v.(string); ok {
				e.text, e.str = s, true
			}
			out[docKey+strings.Join(path, "\x00")] = e
			return nil
		}); err != nil {
			return nil, err
		}
	}
	return out, nil
}

func walk(v any, path []string, leaf func([]string, any) error) error {
	switch t := v.(type) {
	case map[string]any:
		if len(t) == 0 {
			return leaf(path, t)
		}
		for k, x := range t {
			if err := walk(x, append(append([]string(nil), path...), k), leaf); err != nil {
				return err
			}
		}
		return nil
	case []any:
		if len(t) == 0 {
			return leaf(path, t)
		}
		for i, x := range t {
			if err := walk(x, append(append([]string(nil), path...), "["+strconv.Itoa(i)+"]"), leaf); err != nil {
				return err
			}
		}
		return nil
	}
	return leaf(path, v)
}

// identity is a document's kind ("v1alpha1" for the machine configuration)
// and its name, if it has one.
func identity(d cfgdoc.Document) (kind, name string) {
	kind = d.Kind()
	if kind == "" || d.APIVersion() == "" {
		kind = legacy
	}
	if nd, ok := d.(cfgdoc.NamedDocument); ok {
		name = nd.Name()
	}
	return kind, name
}

// changes are the keys of leaves that are in one of two flattened
// configurations and not in the other, or there with another value.
func changes(a, b map[string]entry) []string {
	var out []string
	for k, x := range a {
		if y, ok := b[k]; !ok || x.value != y.value {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

// sameSecrets says whether every leaf that the machinery's redaction
// changes, in either configuration, is the same in both: no secret was
// changed, added or removed.
func sameSecrets(before, after config.Provider, fb, fa map[string]entry) (bool, error) {
	rb, err := flatten(before.RedactSecrets(marker))
	if err != nil {
		return false, err
	}
	ra, err := flatten(after.RedactSecrets(marker))
	if err != nil {
		return false, err
	}
	secret := map[string]bool{}
	for _, pair := range [][2]map[string]entry{{fb, rb}, {fa, ra}} {
		for _, k := range changes(pair[0], pair[1]) {
			secret[k] = true
		}
	}
	for k := range secret {
		x, inB := fb[k]
		y, inA := fa[k]
		if inB != inA || x.value != y.value {
			return false, nil
		}
	}
	return true, nil
}

// loadQuiet decodes a configuration without validating it. Nothing the
// machinery says about it is kept.
func loadQuiet(raw []byte) (p config.Provider, err error) {
	defer func() {
		if recover() != nil {
			p, err = nil, errors.New("apply: the configuration cannot be read")
		}
	}()
	p, err = configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		return nil, errors.New("apply: the configuration cannot be read")
	}
	return p, nil
}

// restartedByDocument names the control-plane component, as restartedBy
// keys it, whose static pod a change of a Talos 1.14 document restarts.
var restartedByDocument = map[string]string{
	"KubeAPIServerConfig":         "apiServer",
	"KubeAdmissionControlConfig":  "apiServer",
	"KubeAuditPolicyConfig":       "apiServer",
	"KubeAuthenticationConfig":    "apiServer",
	"KubeAuthorizerConfig":        "apiServer",
	"KubeControllerManagerConfig": "controllerManager",
	"KubeSchedulerConfig":         "scheduler",
}

// restarts are the static pods (by the start of their ids) that a change
// from before to sent restarts on a control plane: a change of the API
// server's, the controller manager's or the scheduler's section of the
// machine configuration, or of a Talos 1.14 document of one of them.
func restarts(before, sent []byte) (out []string) {
	// A change that cannot be read restarts all three: the gates then wait
	// for each.
	all := func() []string {
		return []string{restartedBy["apiServer"], restartedBy["controllerManager"], restartedBy["scheduler"]}
	}
	defer func() {
		if recover() != nil {
			out = all()
		}
	}()
	pb, err := loadQuiet(before)
	if err != nil {
		return all()
	}
	ps, err := loadQuiet(sent)
	if err != nil {
		return all()
	}
	fb, err := flatten(pb)
	if err != nil {
		return all()
	}
	fs, err := flatten(ps)
	if err != nil {
		return all()
	}
	seen := map[string]bool{}
	for _, k := range changes(fb, fs) {
		x, ok := fs[k]
		if !ok {
			x = fb[k]
		}
		part := ""
		switch {
		case x.kind == legacy && len(x.path) >= 2 && x.path[0] == "cluster":
			part = x.path[1]
		default:
			part = restartedByDocument[x.kind]
		}
		if p, ok := restartedBy[part]; ok && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// identityLeaf says whether a leaf is the apiVersion, kind or name of a
// document other than the machine configuration: the key of the document,
// which a patch never changes in place.
func identityLeaf(e entry) bool {
	return e.kind != legacy && len(e.path) == 1 && (e.path[0] == "apiVersion" || e.path[0] == "kind" || e.path[0] == "name")
}

// classPath is a leaf's path as the classes name it: up to its first list
// element, as no class goes into a list.
func classPath(path []string) []string {
	for i, x := range path {
		if strings.HasPrefix(x, "[") {
			return path[:i]
		}
	}
	return path
}

// argsOf114 are the 1.14 documents whose extraArgs are a v1alpha1
// component's (livelist), for the finer refusal word.
var argsOf114 = map[string][]string{
	"KubeAPIServerConfig":         {"cluster", "apiServer"},
	"KubeControllerManagerConfig": {"cluster", "controllerManager"},
	"KubeSchedulerConfig":         {"cluster", "scheduler"},
	"KubeletConfig":               {"machine", "kubelet"},
}

func asLegacy(kind string, path []string) []string {
	base, ok := argsOf114[kind]
	if !ok || len(path) < 1 || path[0] != "extraArgs" {
		return nil
	}
	return append(slices.Clone(base), path...)
}

func deniedAsLegacy(l live, kind string, path []string) bool {
	lp := asLegacy(kind, path)
	return lp != nil && l.deniedBy(legacy, lp)
}

func locksOutAsLegacy(kind string, path []string) bool {
	lp := asLegacy(kind, path)
	return lp != nil && locksOut(legacy, lp)
}
