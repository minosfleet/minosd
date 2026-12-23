package intent

import (
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func pp(layer, path string) PartPath {
	return PartPath{Layer: layer, Path: Path{Document: "v1alpha1", Path: path}}
}

const (
	earlierText  = "machine:\n  nodeLabels:\n    a: \"1\"\n"
	revertedText = "machine:\n  nodeLabels:\n    a: \"2\"\n    b: \"x\"\n    c: \"y\"\n"
	layerTarget  = `{"kind":"role","role":"worker"}`
)

func entriesOf(p RevertPlan) map[PartPath]RevertAction {
	out := map[PartPath]RevertAction{}
	for _, e := range p.Entries {
		out[e.PartPath] = e.Action
	}
	return out
}

// An added field no machine had is removed, a changed one restored, one a
// machine had is asked; without a record of the machines every added
// field is asked; a field no machine was held to is no longer named.
func TestPlanRevertSaysEachPath(t *testing.T) {
	earlier := []RevertPart{{Patches: earlierText}}
	reverted := []RevertPart{{Patches: revertedText}}
	before := &Before{Complete: true, Present: map[PartPath]bool{
		pp("", "machine.nodeLabels.a"): true, pp("", "machine.nodeLabels.b"): false, pp("", "machine.nodeLabels.c"): true,
	}}
	plan, err := PlanRevert(earlier, reverted, before, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	want := map[PartPath]RevertAction{
		pp("", "machine.nodeLabels.a"): RevertRestore, pp("", "machine.nodeLabels.b"): RevertRemove, pp("", "machine.nodeLabels.c"): RevertUnknown,
	}
	if got := entriesOf(plan); len(got) != len(want) || got[pp("", "machine.nodeLabels.b")] != RevertRemove ||
		got[pp("", "machine.nodeLabels.a")] != RevertRestore || got[pp("", "machine.nodeLabels.c")] != RevertUnknown {
		t.Errorf("the plan says %v, want %v", got, want)
	}
	if len(plan.Parts) != 1 || plan.Parts[0].Patches != earlierText || len(plan.Parts[0].Removals) != 1 ||
		plan.Parts[0].Removals[0].RemovalPath().Path != "machine.nodeLabels.b" {
		t.Errorf("the new part: %+v", plan.Parts)
	}
	if _, err := PlanRevert(earlier, reverted, before, nil, false); !isReason(err, RevertChoiceMissing) {
		t.Errorf("an unknown path without a choice: %v", err)
	}
	for _, b := range []*Before{nil, {Complete: false, Present: before.Present}} {
		plan, err := PlanRevert(earlier, reverted, b, nil, true)
		if err != nil || entriesOf(plan)[pp("", "machine.nodeLabels.b")] != RevertUnknown {
			t.Errorf("without a complete record, an added field is %v (%v), want unknown", entriesOf(plan), err)
		}
	}
	none := &Before{Complete: true, Present: map[PartPath]bool{}}
	plan, err = PlanRevert(earlier, reverted, none, nil, true)
	if err != nil || entriesOf(plan)[pp("", "machine.nodeLabels.b")] != RevertUnnamed || len(plan.Parts[0].Removals) != 0 {
		t.Errorf("a field no machine was held to: %v %v", entriesOf(plan), err)
	}
}

// A path whose value only the spelling or the quotes tell apart is restored
// too: in a field of text, or in one without a type, the two are two values.
func TestPlanRevertRestoresANumberSpelledAnew(t *testing.T) {
	text := func(v string) []RevertPart {
		return []RevertPart{{Patches: "machine:\n  nodeLabels:\n    release: " + v + "\n"}}
	}
	for _, c := range [][2]string{{"1.1", "1.10"}, {"1.10", `"1.10"`}, {`"True"`, "True"}} {
		plan, err := PlanRevert(text(c[0]), text(c[1]), nil, nil, true)
		if err != nil {
			t.Fatal(err)
		}
		if got := entriesOf(plan); got[pp("", "machine.nodeLabels.release")] != RevertRestore {
			t.Errorf("%s back to %s: the plan says %v", c[1], c[0], got)
		}
	}
}

// The owner's choices: leave writes nothing, remove writes a removal, a
// value is written into the text, and a choice for a path that is not
// unknown is refused.
func TestPlanRevertTakesTheOwnersChoice(t *testing.T) {
	earlier := []RevertPart{{Patches: earlierText}}
	reverted := []RevertPart{{Patches: revertedText}}
	before := &Before{Complete: true, Present: map[PartPath]bool{pp("", "machine.nodeLabels.b"): false, pp("", "machine.nodeLabels.c"): true}}
	for action, check := range map[RevertAction]func(RevertPart) bool{
		ChoiceLeave:  func(p RevertPart) bool { return p.Patches == earlierText && len(p.Removals) == 1 },
		ChoiceRemove: func(p RevertPart) bool { return p.Patches == earlierText && len(p.Removals) == 2 },
		ChoiceValue: func(p RevertPart) bool {
			paths, refused := Check(p.Patches)
			return refused == nil && len(paths) == 2 && paths[1].Path == "machine.nodeLabels.c" && len(p.Removals) == 1
		},
	} {
		c := RevertChoice{Action: action}
		if action == ChoiceValue {
			c.Value = "\"z\""
		}
		plan, err := PlanRevert(earlier, reverted, before, map[PartPath]RevertChoice{pp("", "machine.nodeLabels.c"): c}, false)
		if err != nil || len(plan.Parts) != 1 || !check(plan.Parts[0]) {
			t.Errorf("%s: %+v %v", action, plan.Parts, err)
		}
	}
	_, err := PlanRevert(earlier, reverted, before, map[PartPath]RevertChoice{pp("", "machine.nodeLabels.b"): {Action: ChoiceLeave}}, true)
	if !isReason(err, RevertChoiceNotAsked) {
		t.Errorf("a choice for a path that is not unknown: %v", err)
	}
	_, err = PlanRevert(earlier, reverted, before, map[PartPath]RevertChoice{pp("", "machine.nodeLabels.c"): {Action: ChoiceValue, Value: "a: [b"}}, false)
	if !isReason(err, RevertValueNotWritable) {
		t.Errorf("a value that is not YAML: %v", err)
	}
}

// A layer's path is planned in its layer; a layer the reverted version
// added keeps only its removals; a layer whose target changed refuses; a
// document the reverted version added is left as it is.
func TestPlanRevertOfLayers(t *testing.T) {
	earlier := []RevertPart{{Patches: earlierText}, {Layer: "ly-1", Target: layerTarget, Patches: earlierText}}
	reverted := []RevertPart{{Patches: earlierText}, {Layer: "ly-1", Target: layerTarget, Patches: revertedText},
		{Layer: "ly-2", Target: layerTarget, Patches: "machine:\n  nodeLabels:\n    d: \"1\"\n"},
		{Layer: "ly-3", Target: layerTarget, Patches: "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  e: \"1\"\n"}}
	before := &Before{Complete: true, Present: map[PartPath]bool{
		pp("ly-1", "machine.nodeLabels.b"): false, pp("ly-1", "machine.nodeLabels.c"): false, pp("ly-2", "machine.nodeLabels.d"): false,
		{Layer: "ly-3", Path: Path{Document: "KubeNodeConfig", Path: "labels.e"}}: false,
	}}
	plan, err := PlanRevert(earlier, reverted, before, nil, false)
	if err != nil {
		t.Fatal(err)
	}
	got := entriesOf(plan)
	if got[pp("ly-1", "machine.nodeLabels.b")] != RevertRemove || got[pp("ly-1", "machine.nodeLabels.a")] != RevertRestore ||
		got[pp("ly-2", "machine.nodeLabels.d")] != RevertRemove ||
		got[PartPath{Layer: "ly-3", Path: Path{Document: "KubeNodeConfig", Path: "labels.e"}}] != RevertDocumentAdded {
		t.Errorf("the layers' paths: %v", got)
	}
	parts := map[string]RevertPart{}
	for _, p := range plan.Parts {
		parts[p.Layer] = p
	}
	if p, ok := parts["ly-2"]; !ok || p.Patches != "" || len(p.Removals) != 1 {
		t.Errorf("the added layer: %+v", p)
	}
	if _, ok := parts["ly-3"]; ok {
		t.Error("a layer of an added document stays, with nothing to do")
	}
	if p := parts["ly-1"]; p.Patches != earlierText || len(p.Removals) != 2 {
		t.Errorf("the kept layer: %+v", p)
	}
	changed := []RevertPart{{Patches: earlierText}, {Layer: "ly-1", Target: `{"kind":"role","role":"controlplane"}`, Patches: revertedText}}
	if _, err := PlanRevert(earlier, changed, before, nil, true); !isReason(err, RevertTargetChanged) {
		t.Errorf("a changed target: %v", err)
	}
}

// A removal is only a field of a document: never a document whole, never
// a directive's or an identity's name, never a field Talos redacts, above
// one or under one, never in a document that exists to carry a secret, never
// a CRI fragment's content; and the text of a part still refuses a
// hand-written delete. A field that only the owner's text holds (an
// environment variable, a file list) may be removed.
func TestARemovalIsOnlyAField(t *testing.T) {
	for _, r := range []Removal{
		{},
		{Names: []string{}},
		{APIVersion: "v1alpha1", Kind: "KubeNodeConfig"},
		{Kind: "KubeNodeConfig", Names: []string{"labels"}},
		{APIVersion: "v1alpha1", Names: []string{"machine"}},
		{Names: []string{"version"}},
		{Names: []string{"machine", "$patch"}},
		{Names: []string{"machine", "token"}},
		{Names: []string{"machine", "ca"}},
		{Names: []string{"machine", "ca", "key", "x"}},
		{Names: []string{"cluster"}},
		{Names: []string{"machine", "registries", "config", "r.example", "auth", "password"}},
		{Names: []string{"machine", "network", "interfaces"}},
		{APIVersion: "v1alpha1", Kind: "WireguardConfig", Name: "wg0", Names: []string{"privateKey"}},
		{APIVersion: "v1alpha1", Kind: "KubeEtcdEncryptionConfig", Names: []string{"config", "resources"}},
		{APIVersion: "v1alpha1", Kind: "RegistryAuthConfig", Name: "r.example", Names: []string{"username"}},
		{APIVersion: "v1alpha1", Kind: criFragmentKind, Name: "spegel", Names: []string{"content"}},
		{Names: []string{"machine", ""}},
	} {
		if _, err := RemovalLeaf(r); !errors.Is(err, ErrRemoval) {
			t.Errorf("%+v: taken", r)
		}
	}
	l, err := RemovalLeaf(Removal{Names: []string{"machine", "nodeLabels", "a"}})
	if err != nil || !l.Remove || l.Path.Path != "machine.nodeLabels.a" {
		t.Errorf("a field removal: %+v %v", l, err)
	}
	for _, r := range []Removal{
		{Names: []string{"machine", "env", "DB_PASSWORD"}},
		{Names: []string{"machine", "files"}},
		{Names: []string{"machine", "registries", "config", "r.example", "auth", "username"}},
		{APIVersion: "v1alpha1", Kind: "ExtensionServiceConfig", Name: "tailscale", Names: []string{"environment"}},
		{APIVersion: "v1alpha1", Kind: "EnvironmentConfig", Names: []string{"variables", "DB_PASS"}},
	} {
		if _, err := RemovalLeaf(r); err != nil {
			t.Errorf("%+v: the owner's field refused: %v", r, err)
		}
	}
	if _, err := PartLeaves(earlierText, []Removal{{Names: []string{"machine", "nodeLabels", "a"}}}); !errors.Is(err, ErrRemoval) {
		t.Error("a removal of a path its text sets is taken")
	}
	_, refused := Check("machine:\n  sysctls:\n    a:\n      $patch: delete\n")
	if len(refused) == 0 || refused[0].Reason != ReasonPatchDirective {
		t.Errorf("a hand-written delete of a sysctl: %v", refused)
	}
}

func isReason(err error, reason string) bool {
	var re *RevertError
	return errors.As(err, &re) && re.Reason == reason
}

// A removal deletes only a scalar: a list or a map the reverted version
// added is unknown, and the owner may leave it or write a value, never
// remove it (it would take the machines' own values there besides).
func TestPlanRevertRemovesOnlyScalars(t *testing.T) {
	earlier := []RevertPart{{Patches: earlierText}}
	reverted := []RevertPart{{Patches: earlierText + "  certSANs:\n    - a.example.org\n  sysctls: {}\n"}}
	list, section := pp("", "machine.certSANs"), pp("", "machine.sysctls")
	before := &Before{Complete: true, Present: map[PartPath]bool{list: false, section: false}}
	plan, err := PlanRevert(earlier, reverted, before, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if got := entriesOf(plan); got[list] != RevertUnknown || got[section] != RevertUnknown || len(plan.Parts[0].Removals) != 0 {
		t.Errorf("a list and a section added where no machine had them: %v %+v", got, plan.Parts)
	}
	_, err = PlanRevert(earlier, reverted, before, map[PartPath]RevertChoice{list: {Action: ChoiceRemove}, section: {Action: ChoiceLeave}}, false)
	if !isReason(err, RevertNotRemovable) {
		t.Errorf("the owner's remove of a list: %v", err)
	}
}

// A removal never lies above a secret, nor above or under another path of
// its part.
func TestARemovalIsNoAncestor(t *testing.T) {
	if _, err := RemovalLeaf(Removal{Names: []string{"machine", "registries"}}); !errors.Is(err, ErrRemoval) {
		t.Error("a removal above a registry's auth is taken")
	}
	if _, err := PartLeaves(earlierText, []Removal{{Names: []string{"machine", "nodeLabels"}}}); !errors.Is(err, ErrRemoval) {
		t.Error("a removal above a path the text sets is taken")
	}
	if _, err := PartLeaves(earlierText, []Removal{{Names: []string{"machine", "nodeLabels", "a", "b"}}}); !errors.Is(err, ErrRemoval) {
		t.Error("a removal under a path the text sets is taken")
	}
	if _, err := RemovalLeaves([]Removal{{Names: []string{"machine", "nodeLabels", "b"}}, {Names: []string{"machine", "nodeLabels"}}}); !errors.Is(err, ErrRemoval) {
		t.Error("a removal above another is taken")
	}
}

// A removal beside a CA's key, at an accepted authority, the service-account
// issuer or the cluster's id is refused: they are the cluster's identity.
// The removal of a neighbouring field the owner writes is taken.
func TestARemovalOfTheClustersIdentityIsRefused(t *testing.T) {
	for _, r := range []Removal{
		{Names: []string{"cluster", "clusterName"}},
		{Names: []string{"cluster", "controlPlane", "endpoint"}},
		{Names: []string{"machine", "type"}},
		{APIVersion: "v1alpha1", Kind: "DiscoveryIdentityConfig", Names: []string{"clusterID"}},
		{APIVersion: "v1alpha1", Kind: "KubeClusterConfig", Names: []string{"clusterName"}},
		{APIVersion: "v1alpha1", Kind: "KubeClusterConfig", Names: []string{"endpoint"}},
		{Names: []string{"cluster", "ca", "crt"}},
		{Names: []string{"machine", "ca", "crt"}},
		{Names: []string{"cluster", "etcd", "ca", "crt"}},
		{Names: []string{"cluster", "aggregatorCA", "crt"}},
		{Names: []string{"machine", "acceptedCAs"}},
		{Names: []string{"cluster", "acceptedCAs"}},
		{Names: []string{"cluster", "id"}},
		{Names: []string{"cluster", "etcd"}},
		{APIVersion: "v1alpha1", Kind: "KubeAPIServerCAConfig", Names: []string{"issuingCA", "cert"}},
		{APIVersion: "v1alpha1", Kind: "KubeAggregatorCAConfig", Names: []string{"acceptedCAs"}},
		{APIVersion: "v1alpha1", Kind: "KubeServiceAccountConfig", Names: []string{"accepted"}},
	} {
		if _, err := RemovalLeaf(r); !errors.Is(err, ErrRemoval) {
			t.Errorf("%+v: taken", r)
		}
	}
	for _, r := range []Removal{
		{Names: []string{"cluster", "etcd", "extraArgs", "log-level"}},
		{Names: []string{"machine", "certSANs"}},
	} {
		if _, err := RemovalLeaf(r); err != nil {
			t.Errorf("%+v: refused: %v", r, err)
		}
	}
}

// TestIdentityFieldsExist: every entry of identityFields is a field of the
// pinned machinery's document of its kind.
func TestIdentityFieldsExist(t *testing.T) {
	for kind, fields := range identityFields {
		typ := documentType(kind)
		if typ == nil {
			t.Errorf("%s: the machinery has no such document", kind)
			continue
		}
		for _, f := range fields {
			if !yamlField(typ, f) {
				t.Errorf("%s %v: no field of the machinery", kind, f)
			}
		}
	}
	if yamlField(documentType("v1alpha1"), []string{"cluster", "noSuchField"}) {
		t.Error("the field walk finds a field that does not exist")
	}
}

// yamlField reports whether YAML field names lead to a field of a type.
func yamlField(typ reflect.Type, names []string) bool {
	for _, n := range names {
		next, ok := fieldType(typ, n)
		if !ok {
			return false
		}
		typ = next
	}
	return true
}

// fieldType is the type of the field of a struct with a YAML name, looked
// for also in its inlined structs, through pointers and lists.
func fieldType(typ reflect.Type, n string) (reflect.Type, bool) {
	for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct {
		return nil, false
	}
	for i := range typ.NumField() {
		f := typ.Field(i)
		tag := strings.Split(f.Tag.Get("yaml"), ",")
		if slices.Contains(tag[1:], "inline") {
			if t, ok := fieldType(f.Type, n); ok {
				return t, true
			}
			continue
		}
		if tag[0] == n {
			return f.Type, true
		}
	}
	return nil, false
}

// identityNamed walks a document type and returns the YAML paths of the
// fields the machinery names as the cluster's identity or authority: a field
// that holds a certificate and its key (a CA, an issuer, a client identity),
// accepted authorities, the cluster's id, name and endpoint, a machine's
// type. A map value is "*", a list element is not a step.
func identityNamed(kind string, typ reflect.Type) [][]string {
	var out [][]string
	var walk func(reflect.Type, []string, []reflect.Type)
	walk = func(typ reflect.Type, path []string, seen []reflect.Type) {
		for typ.Kind() == reflect.Pointer || typ.Kind() == reflect.Slice || typ.Kind() == reflect.Array {
			typ = typ.Elem()
		}
		if typ.Kind() == reflect.Map {
			walk(typ.Elem(), append(slices.Clone(path), "*"), seen)
			return
		}
		if typ.Kind() != reflect.Struct || slices.Contains(seen, typ) {
			return
		}
		seen = append(seen, typ)
		for i := range typ.NumField() {
			f := typ.Field(i)
			if !f.IsExported() {
				continue
			}
			tag := strings.Split(f.Tag.Get("yaml"), ",")
			if tag[0] == "-" {
				continue
			}
			if slices.Contains(tag[1:], "inline") {
				walk(f.Type, path, seen)
				continue
			}
			p := append(slices.Clone(path), tag[0])
			ft := f.Type
			for ft.Kind() == reflect.Pointer {
				ft = ft.Elem()
			}
			last, parent := tag[0], ""
			if len(path) > 0 {
				parent = path[len(path)-1]
			}
			switch {
			case strings.Contains(ft.Name(), "CertificateAndKey"),
				last == "acceptedCAs", last == "accepted" && kind == "KubeServiceAccountConfig",
				last == "clusterID", last == "id" && parent == "cluster",
				last == "clusterName",
				last == "endpoint" && (parent == "controlPlane" || kind == "KubeClusterConfig" && len(path) == 0),
				last == "type" && parent == "machine":
				out = append(out, p)
				continue
			}
			walk(f.Type, p, seen)
		}
	}
	walk(typ, nil, nil)
	return out
}

// notIdentity are fields of a certificate and its key that are no identity
// of the cluster, each with the reason.
var notIdentity = map[string]string{
	"v1alpha1 machine.registries.config.*.tls.clientIdentity": "a registry's client certificate: the owner's, not the cluster's",
	"RegistryTLSConfig clientIdentity":                        "a registry's client certificate: the owner's, not the cluster's",
}

// TestEveryIdentityOfTheMachineryIsListed: every field the walk finds named as
// the cluster's identity, in every document kind the pinned machinery
// registers, is refused to a removal (identityFields or redactedFields), or
// listed in notIdentity with its reason.
func TestEveryIdentityOfTheMachineryIsListed(t *testing.T) {
	found := 0
	for _, kind := range append(registeredKinds(t), "v1alpha1") {
		typ := documentType(kind)
		if typ == nil {
			continue
		}
		for _, p := range identityNamed(kind, typ) {
			found++
			key := kind + " " + strings.Join(p, ".")
			if _, ok := notIdentity[key]; ok {
				continue
			}
			names := slices.Clone(p)
			for i := range names {
				if names[i] == "*" {
					names[i] = "x"
				}
			}
			if !nearRedacted(kind, names) {
				t.Errorf("%s: named as the cluster's identity by the machinery, and a removal there is taken", key)
			}
		}
	}
	if found < 12 {
		t.Errorf("the walk found only %d identity fields", found)
	}
}
