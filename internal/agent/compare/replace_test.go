package compare

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// A list Talos's merge replaces (merge:"replace") is met only by an equal
// list: applying [a] over [a, b] leaves [a], so the machine differs from
// the intent, though it holds every element the intent names. The order
// counts, as the merge keeps the intent's. A list the merge adds to is still
// judged by its elements. On both lines, in the machine configuration and
// in a document of its own.
func TestAReplacedListIsMetOnlyWhole(t *testing.T) {
	const two = "cluster:\n  network:\n    podSubnets:\n      - 10.244.0.0/16\n      - fd00:10:244::/56\n" +
		"    serviceSubnets:\n      - 10.96.0.0/12\n      - fd00:10:96::/112\n"
	rule := "---\napiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: minosd-rule\n" +
		"portSelector:\n  ports:\n    - 50000\n    - 50001\n  protocol: tcp\n" +
		"ingress:\n  - subnet: 10.0.0.0/8\n"
	own := two + "machine:\n  certSANs:\n    - a.example\n    - b.example\n" + rule
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			raw := node(t, line, machine.TypeControlPlane, own)
			cases := []struct {
				text  string
				wants []want
			}{
				{ // one element of each replaced list, which the machine holds
					"cluster:\n  network:\n    podSubnets:\n      - 10.244.0.0/16\n    serviceSubnets:\n      - 10.96.0.0/12\n" +
						"machine:\n  certSANs:\n    - b.example\n" +
						"---\napiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: minosd-rule\nportSelector:\n  ports:\n    - 50000\n",
					[]want{
						{path: "v1alpha1 cluster.network.podSubnets", state: linkclient.Differs},
						{path: "v1alpha1 cluster.network.serviceSubnets", state: linkclient.Differs},
						{path: "v1alpha1 machine.certSANs", state: linkclient.Matches},
						{path: "NetworkRuleConfig/minosd-rule portSelector.ports", state: linkclient.Differs},
					},
				},
				{ // the same lists, whole and in order
					two + "---\napiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: minosd-rule\nportSelector:\n  ports:\n    - 50000\n    - 50001\n" +
						"ingress:\n  - subnet: 10.0.0.0/8\n",
					[]want{
						{path: "v1alpha1 cluster.network.podSubnets", state: linkclient.Matches},
						{path: "v1alpha1 cluster.network.serviceSubnets", state: linkclient.Matches},
						{path: "NetworkRuleConfig/minosd-rule portSelector.ports", state: linkclient.Matches},
						{path: "NetworkRuleConfig/minosd-rule ingress", state: linkclient.Matches},
					},
				},
				{ // the same elements in another order
					"cluster:\n  network:\n    podSubnets:\n      - fd00:10:244::/56\n      - 10.244.0.0/16\n",
					[]want{{path: "v1alpha1 cluster.network.podSubnets", state: linkclient.Differs}},
				},
				{ // one more element than the machine has
					"cluster:\n  network:\n    podSubnets:\n      - 10.244.0.0/16\n      - fd00:10:244::/56\n      - 10.245.0.0/16\n",
					[]want{{path: "v1alpha1 cluster.network.podSubnets", state: linkclient.Differs}},
				},
			}
			for _, c := range cases {
				got, err := Machine(raw, tags[line], leaves(t, c.text))
				if err != nil {
					t.Fatal(err)
				}
				check(t, got, c.wants)
			}
		})
	}
}

// The replaced lists of the stand's end-to-end intent, on machines with
// Talos's default subnets of both lines and both types (in the machine
// configuration on 1.13, in KubeNetworkConfig on 1.14): the service subnet
// matches whole, and the pod subnets differ. On 1.13 the pod subnet is
// named twice: every element is held, applying it would change the list,
// and Talos does not refuse it. Talos 1.14 refuses a subnet named twice and
// pod subnets more than the service subnets, so there another subnet is
// named instead.
func TestTheStandsReplacedLists(t *testing.T) {
	subnets := "serviceSubnets:\n  - 10.96.0.0/12\npodSubnets:\n  - 10.245.0.0/16\n"
	for line, c := range map[string]struct{ text, doc string }{
		"1.13": {"cluster:\n  network:\n    serviceSubnets:\n      - 10.96.0.0/12\n    podSubnets:\n      - 10.244.0.0/16\n      - 10.244.0.0/16\n",
			"v1alpha1 cluster.network."},
		"1.14": {"apiVersion: v1alpha1\nkind: KubeNetworkConfig\n" + subnets, "KubeNetworkConfig "},
	} {
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			got, err := Machine(node(t, line, mt, ""), tags[line], leaves(t, c.text))
			if err != nil {
				t.Fatal(err)
			}
			check(t, got, []want{
				{path: c.doc + "serviceSubnets", state: linkclient.Matches},
				{path: c.doc + "podSubnets", state: linkclient.Differs},
			})
		}
	}
}

// Lists of documents that only Talos 1.14 knows, replaced by its merge: the
// pod subnets of KubeNetworkConfig and the search domains of ResolverConfig.
func TestAReplacedListOfA114Document(t *testing.T) {
	own := "apiVersion: v1alpha1\nkind: ResolverConfig\nsearchDomains:\n  domains:\n    - a.example\n    - b.example\n"
	raw := node(t, "1.14", machine.TypeWorker, own)
	got, err := Machine(raw, "v1.14.5", leaves(t, "apiVersion: v1alpha1\nkind: ResolverConfig\nsearchDomains:\n  domains:\n    - b.example\n"))
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []want{{path: "ResolverConfig searchDomains.domains", state: linkclient.Differs}})
	got, err = Machine(raw, "v1.14.5", leaves(t, "apiVersion: v1alpha1\nkind: ResolverConfig\nsearchDomains:\n  domains:\n    - a.example\n    - b.example\n"))
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []want{{path: "ResolverConfig searchDomains.domains", state: linkclient.Matches}})

	l := intent.Leaf{Path: intent.Path{Document: "KubeNetworkConfig", Path: "podSubnets"}, Kind: "KubeNetworkConfig",
		Names: []string{"podSubnets"}, Identity: map[string]string{"apiVersion": "v1alpha1", "kind": "KubeNetworkConfig"}}
	if k, err := replacedAt(l); err != nil || k != 1 {
		t.Errorf("KubeNetworkConfig podSubnets: replacedAt = %d, %v; want 1", k, err)
	}
}

// A field above the leaf that the merge replaces (the audit policy is
// replaced whole) is met only when the machine's value there equals all the
// intent sets there: a leaf the machine holds still differs when applying
// would drop what the intent does not name beside it. The hub accepts such
// paths (the audit policy is not one of the untyped fields it refuses); the
// leaves are built by hand here only to take the machine's own policy as
// the value, field by field.
func TestAFieldUnderAReplacedOneIsJudgedThere(t *testing.T) {
	raw := node(t, "1.13", machine.TypeControlPlane, "")
	var all map[string]any
	if err := yaml.Unmarshal(raw, &all); err != nil {
		t.Fatal(err)
	}
	policy, ok := at(all, []string{"cluster", "apiServer", "auditPolicy"})
	pm, isMap := policy.(map[string]any)
	if !ok || !isMap || len(pm) < 2 {
		t.Fatalf("the generated 1.13 control plane has no audit policy of two fields or more: %v", policy)
	}
	leaf := func(key string, v any) intent.Leaf {
		names := []string{"cluster", "apiServer", "auditPolicy", key}
		return intent.Leaf{Path: intent.Path{Document: "v1alpha1", Path: strings.Join(names, ".")}, Names: names, Value: v,
			Identity: map[string]string{}}
	}
	if _, refused := intent.Check("cluster:\n  apiServer:\n    auditPolicy:\n      apiVersion: audit.k8s.io/v1\n"); len(refused) > 0 {
		t.Fatalf("the hub refuses a path under the audit policy: %v", refused)
	}
	one := []intent.Leaf{leaf("apiVersion", pm["apiVersion"])}
	got, err := Machine(raw, "v1.13.12", one)
	if err != nil {
		t.Fatal(err)
	}
	if got[0].State != linkclient.Differs {
		t.Errorf("one field of the replaced audit policy: %s, want differs", got[0].State)
	}
	var whole []intent.Leaf
	for _, k := range sortedKeys(pm) {
		whole = append(whole, leaf(k, pm[k]))
	}
	got, err = Machine(raw, "v1.13.12", whole)
	if err != nil {
		t.Fatal(err)
	}
	for i, r := range got {
		if r.State != linkclient.Matches {
			t.Errorf("the whole audit policy, %s: %s, want matches", whole[i].Path.Path, r.State)
		}
	}
}

func sortedKeys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Every field of every document kind the machinery registers is found by
// replacedAt, and it names exactly the fields that carry merge:"replace":
// the walk below enumerates the tags on its own, from the struct types, so a
// field the walk of replacedAt misses (an inline field, a pointer, a map
// value) goes red. No list of the tagged fields is kept: the test fails when
// the machinery tags no field at all, or tags none of the lists named here
// from the release notes of both lines.
func TestReplacedAtReadsEveryTagOfTheMachinery(t *testing.T) {
	kinds := intent.Kinds()
	if len(kinds) < 50 {
		t.Fatalf("only %d kinds", len(kinds))
	}
	var tagged []string
	for _, kind := range kinds {
		l := intent.Leaf{Kind: kind, Identity: map[string]string{"apiVersion": "v1alpha1", "kind": kind}}
		if kind == "v1alpha1" {
			l = intent.Leaf{Identity: map[string]string{}}
		}
		typ, err := documentType(l)
		if err != nil {
			l.Identity["name"] = "probe"
			if typ, err = documentType(l); err != nil {
				t.Errorf("%s: no type: %v", kind, err)
				continue
			}
		}
		walkFields(typ, nil, false, nil, func(names []string, replaced int) {
			l.Names = names
			k, err := replacedAt(l)
			if err != nil {
				t.Errorf("%s %s: %v", kind, strings.Join(names, "."), err)
				return
			}
			if k != replaced {
				t.Errorf("%s %s: replacedAt = %d, the tags say %d", kind, strings.Join(names, "."), k, replaced)
			}
			if replaced == len(names) {
				tagged = append(tagged, kind+" "+strings.Join(names, "."))
			}
		})
	}
	for _, must := range []string{"v1alpha1 cluster.network.podSubnets", "v1alpha1 cluster.network.serviceSubnets",
		"NetworkRuleConfig portSelector.ports", "NetworkRuleConfig ingress", "KubeNetworkConfig podSubnets",
		"ResolverConfig searchDomains.domains", "v1alpha1 machine.kubelet.extraArgs.k", "v1alpha1 cluster.apiServer.extraArgs.k",
		"KubeletConfig extraArgs.k", "KubeAPIServerConfig extraArgs.k"} {
		if !slices.Contains(tagged, must) {
			t.Errorf("%s is not found replaced; tagged: %v", must, tagged)
		}
	}
}

// walkFields calls f for every YAML path of a type's fields (a key of a
// map, an inline one included, is one step, "k"), with how many steps lead
// to the first field Talos's merge takes whole, 0 for none: a field tagged
// merge:"replace", an inline field so tagged, or a key of a map that merges
// itself (the machinery's Args). It follows the merge's rules independently
// of replacedAt.
func walkFields(typ reflect.Type, path []string, inlineReplaced bool, seen []reflect.Type, f func([]string, int)) {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	if typ.Kind() != reflect.Struct || slices.Contains(seen, typ) {
		return
	}
	seen = append(seen, typ)
	for i := range typ.NumField() {
		fd := typ.Field(i)
		tag := strings.Split(fd.Tag.Get("yaml"), ",")
		rep := slices.Contains(strings.Split(fd.Tag.Get("merge"), ","), "replace")
		if slices.Contains(tag[1:], "inline") {
			ft := derefType(fd.Type)
			if ft.Kind() == reflect.Map {
				walkValue(ft, path, inlineReplaced || rep, seen, f)
				continue
			}
			walkFields(fd.Type, path, inlineReplaced || rep, seen, f)
			continue
		}
		if !fd.IsExported() || tag[0] == "-" {
			continue
		}
		name := tag[0]
		if name == "" {
			name = strings.ToLower(fd.Name)
		}
		p := append(slices.Clone(path), name)
		if inlineReplaced || rep {
			f(p, len(p))
			continue
		}
		f(p, 0)
		walkValue(fd.Type, p, false, seen, f)
	}
}

var selfMerging = reflect.TypeFor[interface{ Merge(any) error }]()

// walkValue goes on below the value at path: into a map's keys, or into a
// struct's fields.
func walkValue(typ reflect.Type, path []string, whole bool, seen []reflect.Type, f func([]string, int)) {
	typ = derefType(typ)
	if typ.Kind() != reflect.Map {
		walkFields(typ, path, false, seen, f)
		return
	}
	kp := append(slices.Clone(path), "k")
	if whole || reflect.PointerTo(typ).Implements(selfMerging) {
		f(kp, len(kp))
		return
	}
	f(kp, 0)
	walkValue(typ.Elem(), kp, false, seen, f)
}

func derefType(typ reflect.Type) reflect.Type {
	for typ.Kind() == reflect.Pointer {
		typ = typ.Elem()
	}
	return typ
}

// The rules of a merge that changes nothing, and of a document the machine
// lacks, each pinned on a field of its own: a null over a field the machine
// has, and a zero number over one it sets, change nothing and match; false
// over true is merged (Talos merges every boolean) and differs; a document
// the machine lacks, added with an empty value, is absent.
func TestTheEdgesOfAMerge(t *testing.T) {
	own := "machine:\n  install:\n    disk: /dev/sda\ncluster:\n  controlPlane:\n    localAPIServerPort: 7445\n  discovery:\n    enabled: true\n"
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			raw := node(t, line, machine.TypeControlPlane, own)
			// What each case stands on: the machine has the fields, with
			// the values set above, and lacks the document added below.
			var all map[string]any
			if err := yaml.Unmarshal(raw, &all); err != nil {
				t.Fatal(err)
			}
			for path, v := range map[string]any{"machine.install.disk": "/dev/sda",
				"cluster.controlPlane.localAPIServerPort": 7445, "cluster.discovery.enabled": true} {
				if got, _ := at(all, strings.Split(path, ".")); got != v {
					t.Fatalf("the machine has %s = %v, want %v", path, got, v)
				}
			}
			if strings.Contains(string(raw), "kind: KubeSpanEndpointsConfig") {
				t.Fatal("the machine has a KubeSpanEndpointsConfig already")
			}
			for _, c := range []struct {
				text string
				want want
			}{
				{"machine:\n  install:\n    disk: null\n", want{path: "v1alpha1 machine.install.disk", state: linkclient.Matches}},
				{"cluster:\n  controlPlane:\n    localAPIServerPort: 0\n", want{path: "v1alpha1 cluster.controlPlane.localAPIServerPort", state: linkclient.Matches}},
				{"cluster:\n  discovery:\n    enabled: false\n", want{path: "v1alpha1 cluster.discovery.enabled", state: linkclient.Differs}},
				{"apiVersion: v1alpha1\nkind: KubeSpanEndpointsConfig\nextraAnnouncedEndpoints: []\n",
					want{path: "KubeSpanEndpointsConfig extraAnnouncedEndpoints", state: linkclient.Absent}},
			} {
				got, err := Machine(raw, tags[line], leaves(t, c.text))
				if err != nil {
					t.Fatal(err)
				}
				check(t, got, []want{c.want})
			}
		})
	}
}

// A value under a key of the machinery's Args (extraArgs) is taken whole by
// Talos's merge, which copies each key over the old one: a list of an
// argument the intent names in part differs, though the machine holds its
// elements; the whole list matches. In the machine configuration on 1.13, in
// KubeletConfig on 1.14.
func TestAnArgumentIsTakenWhole(t *testing.T) {
	for line, c := range map[string]struct{ own, doc, path string }{
		"1.13": {"machine:\n  kubelet:\n    extraArgs:\n      feature-gates:\n        - A=true\n        - B=true\n",
			"machine:\n  kubelet:\n    extraArgs:\n      feature-gates:\n", "v1alpha1 machine.kubelet.extraArgs.feature-gates"},
		"1.14": {"apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  feature-gates:\n    - A=true\n    - B=true\n",
			"apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  feature-gates:\n", "KubeletConfig extraArgs.feature-gates"},
	} {
		t.Run(line, func(t *testing.T) {
			raw := node(t, line, machine.TypeWorker, c.own)
			indent := "        "
			if line == "1.14" {
				indent = "    "
			}
			for _, w := range []struct {
				list  []string
				state linkclient.PathState
			}{
				{[]string{"A=true"}, linkclient.Differs},
				{[]string{"A=true", "B=true"}, linkclient.Matches},
				{[]string{"B=true", "A=true"}, linkclient.Differs},
			} {
				text := c.doc
				for _, e := range w.list {
					text += indent + "- " + e + "\n"
				}
				got, err := Machine(raw, tags[line], leaves(t, text))
				if err != nil {
					t.Fatal(err)
				}
				check(t, got, []want{{path: c.path, state: w.state}})
			}
		})
	}
}

// A path into an untyped place that is not refused (the requests of a
// control plane pod's resources, the machinery's Unstructured) is judged as
// before, never "not compared": an equal value matches, another differs. In
// the machine configuration on 1.13, in KubeAPIServerConfig on 1.14.
func TestAPathIntoResourcesIsCompared(t *testing.T) {
	for line, c := range map[string]struct{ own, doc, path string }{
		"1.13": {"cluster:\n  apiServer:\n    resources:\n      requests:\n        cpu: 500m\n",
			"cluster:\n  apiServer:\n    resources:\n      requests:\n        cpu: ", "v1alpha1 cluster.apiServer.resources.requests.cpu"},
		"1.14": {"apiVersion: v1alpha1\nkind: KubeAPIServerConfig\nresources:\n  requests:\n    cpu: 500m\n",
			"apiVersion: v1alpha1\nkind: KubeAPIServerConfig\nresources:\n  requests:\n    cpu: ", "KubeAPIServerConfig resources.requests.cpu"},
	} {
		t.Run(line, func(t *testing.T) {
			raw := node(t, line, machine.TypeControlPlane, c.own)
			if line == "1.14" && !strings.Contains(string(raw), "kind: KubeAPIServerConfig") {
				t.Fatal("the generated 1.14 control plane has no KubeAPIServerConfig")
			}
			for value, state := range map[string]linkclient.PathState{"500m": linkclient.Matches, "\"1\"": linkclient.Differs} {
				got, err := Machine(raw, tags[line], leaves(t, c.doc+value+"\n"))
				if err != nil {
					t.Fatalf("%s: %v", value, err)
				}
				check(t, got, []want{{path: c.path, state: state}})
			}
		})
	}
}

// Shapes the machinery does not have today, so that each branch of
// replacedIn can go red: a tagged field below a map's key, an inline field
// tagged replace, an inline map (as in Unstructured), and a map that merges
// itself (as Args does), also inline.
type synthDoc struct {
	Inline synthInline              `yaml:",inline" merge:"replace"`
	Map    map[string]synthTagged   `yaml:"map"`
	Untyp  synthUnstructured        `yaml:"untyped"`
	Args   synthArgs                `yaml:"args"`
	Plain  map[string]synthUntagged `yaml:"plain"`
	Self   synthSelfInline          `yaml:"self"`
}

type synthSelfInline struct {
	Object synthArgs `yaml:",inline"`
}

type synthInline struct {
	X string `yaml:"x"`
}

type synthTagged struct {
	L []string `yaml:"l" merge:"replace"`
}

type synthUntagged struct {
	L []string `yaml:"l"`
}

type synthUnstructured struct {
	Object map[string]any `yaml:",inline"`
}

type synthArgs map[string]any

func (a *synthArgs) Merge(any) error { return nil }

func TestReplacedInFollowsEveryShape(t *testing.T) {
	typ := reflect.TypeFor[synthDoc]()
	for _, c := range []struct {
		path string
		want int
	}{
		{"x", 1},
		{"map.k.l", 3},
		{"untyped.cpu", 0},
		{"untyped.a.b", 0},
		{"args.k", 2},
		{"plain.k.l", 0},
		{"self.k", 2},
	} {
		got, err := replacedIn(typ, strings.Split(c.path, "."))
		if err != nil || got != c.want {
			t.Errorf("%s: replacedIn = %d, %v; want %d", c.path, got, err, c.want)
		}
	}
	if _, err := replacedIn(typ, []string{"nothing"}); err == nil {
		t.Error("a name no field takes was found")
	}
	var seen []string
	walkFields(typ, nil, false, nil, func(names []string, k int) {
		seen = append(seen, fmt.Sprintf("%s=%d", strings.Join(names, "."), k))
		if got, err := replacedIn(typ, names); err != nil || got != k {
			t.Errorf("%s: replacedIn = %d, %v; the walk says %d", strings.Join(names, "."), got, err, k)
		}
	})
	for _, must := range []string{"x=1", "map.k.l=3", "untyped.k=0", "args.k=2", "plain.k.l=0", "self.k=2"} {
		if !slices.Contains(seen, must) {
			t.Errorf("the walk does not give %s: %v", must, seen)
		}
	}
}
