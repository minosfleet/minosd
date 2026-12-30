package attach

// What a cluster is expected to be after detach when its owner upgraded
// Talos while it was attached (standownerup_test.go): the snapshot from
// before attach, with what the owner's upgrade changed laid over it. It
// needs no cluster, so it lives outside the "stand" tag and its own test
// runs in "make check".

import (
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// expectedAfterUpgrade returns the snapshot before with the changes of an
// upgrade laid over it: what changed between pre and post (taken just before
// the upgrade and just after it) is taken from post, everything else from
// before. An object or a configuration document that was not there before and
// was there just before the upgrade came between the two (attach, a phase of
// the test): it is expected gone, as before, whatever the upgrade did to it.
// So is every object in attach's namespace, the pods the upgrade made there
// again included.
// The comparison of the result with the snapshot after detach is then the
// comparison of before with after, but for the upgrade.
func expectedAfterUpgrade(before, pre, post *snapshot) *snapshot {
	out := &snapshot{objects: map[string]map[string]any{}, configs: map[string]any{}, talos: map[string]string{}}

	for _, r := range before.resources {
		if contains(post.resources, r) || !contains(pre.resources, r) {
			out.resources = append(out.resources, r)
		}
	}
	for _, r := range post.resources {
		if !contains(pre.resources, r) && !contains(out.resources, r) {
			out.resources = append(out.resources, r)
		}
	}
	sort.Strings(out.resources)

	for _, key := range unionKeys(before.objects, pre.objects, post.objects) {
		b, p, q := before.objects[key], pre.objects[key], post.objects[key]
		if b == nil && (p != nil || inAttachNamespace(key)) {
			continue
		}
		if m, _ := mergeUpgrade(asAny(b), asAny(p), asAny(q)).(map[string]any); m != nil {
			out.objects[key] = m
		}
	}

	for _, node := range unionKeys(before.configs, pre.configs, post.configs) {
		b, p, q := docsByKey(before.configs[node]), docsByKey(pre.configs[node]), docsByKey(post.configs[node])
		var docs []any
		for _, key := range unionKeys(b, p, q) {
			if b[key] == nil && p[key] != nil {
				continue
			}
			if d := prune(mergeUpgrade(b[key], p[key], q[key]), ""); d != nil {
				docs = append(docs, d)
			}
		}
		if _, was := before.configs[node]; was || len(docs) > 0 {
			sortDocs(docs)
			out.configs[node] = docs
		}
	}

	for _, node := range unionKeys(before.talos, pre.talos, post.talos) {
		v := before.talos[node]
		if pre.talos[node] != post.talos[node] {
			v = post.talos[node]
		}
		if _, was := before.talos[node]; was || v != "" {
			out.talos[node] = v
		}
	}
	return out
}

// mergeUpgrade is the value of before with the upgrade from pre to post laid
// over it; nil is a value that is not there. Where the upgrade changed a
// value that had changed since before too, the upgrade's value is taken.
func mergeUpgrade(before, pre, post any) any {
	if reflect.DeepEqual(pre, post) {
		return before
	}
	if reflect.DeepEqual(before, pre) {
		return post
	}
	bm, bok := before.(map[string]any)
	pm, pok := pre.(map[string]any)
	qm, qok := post.(map[string]any)
	if bok && pok && qok {
		out := map[string]any{}
		for _, k := range unionKeys(bm, pm, qm) {
			if v := mergeUpgrade(bm[k], pm[k], qm[k]); v != nil {
				out[k] = v
			}
		}
		return out
	}
	bl, bok := before.([]any)
	pl, pok := pre.([]any)
	ql, qok := post.([]any)
	if bok && pok && qok && len(bl) == len(pl) && len(pl) == len(ql) {
		out := make([]any, len(bl))
		for i := range bl {
			out[i] = mergeUpgrade(bl[i], pl[i], ql[i])
		}
		return out
	}
	return post
}

// inAttachNamespace says whether a snapshot's key names attach's namespace
// or an object in it.
func inAttachNamespace(key string) bool {
	_, at, _ := strings.Cut(key, " ")
	return at == "/"+Namespace || strings.HasPrefix(at, Namespace+"/")
}

// asAny is an object as a value that is not there when it is nil.
func asAny(m map[string]any) any {
	if m == nil {
		return nil
	}
	return m
}

// docsByKey keys the parsed documents of a machine's configuration by kind
// and name; the v1alpha1 document has no kind.
func docsByKey(v any) map[string]any {
	docs, _ := v.([]any)
	out := map[string]any{}
	for i, d := range docs {
		m, _ := d.(map[string]any)
		kind, _ := m["kind"].(string)
		if kind == "" {
			kind = "v1alpha1"
		}
		name, _ := m["name"].(string)
		key := kind + "/" + name
		if _, twice := out[key]; twice {
			key = fmt.Sprintf("%s#%d", key, i)
		}
		out[key] = d
	}
	return out
}

func unionKeys[V any](maps ...map[string]V) []string {
	var keys []string
	for _, m := range maps {
		for k := range m {
			if !slices.Contains(keys, k) {
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// TestExpectedAfterUpgrade pins the snapshot expected after detach when the
// owner upgraded Talos while attached. The snapshots are written by hand:
// before attach; just before the upgrade, with attach's document, its
// namespace's object and its kind; just after it, with a new install image, a
// document and a kind the upgrade added, a pod made again in kube-system and
// one in attach's namespace, and a Talos manifest renamed.
func TestExpectedAfterUpgrade(t *testing.T) {
	const node = "10.0.0.2"
	v1 := func(image, sysctl string) map[string]any {
		return map[string]any{"version": "v1alpha1", "machine": map[string]any{
			"install": map[string]any{"image": image}, "sysctls": map[string]any{"a": sysctl}}}
	}
	access := map[string]any{"apiVersion": "v1alpha1", "kind": "KubeTalosAPIAccessConfig", "allowedRoles": []any{"os:admin"}}
	added := map[string]any{"apiVersion": "v1alpha1", "kind": "AddedByUpgrade", "name": "x"}
	pod := func(uid string) map[string]any { return map[string]any{"metadata": map[string]any{"uid": uid}} }
	snap := func(resources []string, objects map[string]map[string]any, talos string, docs ...any) *snapshot {
		sortDocs(docs)
		return &snapshot{resources: resources, objects: objects, configs: map[string]any{node: docs}, talos: map[string]string{node: talos}}
	}
	before := snap([]string{"pods"}, map[string]map[string]any{
		"pods kube-system/a": pod("1"), "configmaps default/owner": pod("o"),
	}, "manifests one", v1("inst:v1.14.5", "1"))
	pre := snap([]string{"pods", "serviceaccounts.talos.dev"}, map[string]map[string]any{
		"pods kube-system/a": pod("1"), "configmaps default/owner": pod("o"), "leases " + Namespace + "/agent": pod("l1"),
	}, "manifests one", v1("inst:v1.14.5", "1"), access)
	post := snap([]string{"added.kinds", "pods", "serviceaccounts.talos.dev"}, map[string]map[string]any{
		"pods kube-system/b": pod("2"), "configmaps default/owner": pod("o"), "leases " + Namespace + "/agent": pod("l2"),
		"pods " + Namespace + "/agent-new": pod("3"),
	}, "manifests two", v1("inst:v1.15.0", "1"), access, added)

	got := expectedAfterUpgrade(before, pre, post)
	want := snap([]string{"added.kinds", "pods"}, map[string]map[string]any{
		"pods kube-system/b": pod("2"), "configmaps default/owner": pod("o"),
	}, "manifests two", v1("inst:v1.15.0", "1"), added)
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("expected after the upgrade:\n%#v\nwant\n%#v", got, want)
	}

	for _, c := range []struct {
		name  string
		after *snapshot
		want  []string
	}{
		{"as expected", want, nil},
		{"attach's document stays",
			snap(want.resources, want.objects, "manifests two", v1("inst:v1.15.0", "1"), added, access),
			[]string{"the configuration of " + node + " differs at "}},
		{"the upgrade's image is not there",
			snap(want.resources, want.objects, "manifests two", v1("inst:v1.14.5", "1"), added),
			[]string{"the configuration of " + node + " differs at [1].machine.install.image"}},
		{"a value the upgrade left alone changed",
			snap(want.resources, want.objects, "manifests two", v1("inst:v1.15.0", "2"), added),
			[]string{"the configuration of " + node + " differs at [1].machine.sysctls.a"}},
		{"the Talos manifests are those of before",
			snap(want.resources, want.objects, "manifests one", v1("inst:v1.15.0", "1"), added),
			[]string{"the Talos manifests or static pods of " + node + " differ"}},
		{"attach's object stays",
			snap(want.resources, map[string]map[string]any{
				"pods kube-system/b": pod("2"), "configmaps default/owner": pod("o"), "leases " + Namespace + "/agent": pod("l2"),
			}, "manifests two", v1("inst:v1.15.0", "1"), added),
			[]string{"added: leases " + Namespace + "/agent"}},
		{"attach's pod the upgrade made again stays",
			snap(want.resources, map[string]map[string]any{
				"pods kube-system/b": pod("2"), "configmaps default/owner": pod("o"), "pods " + Namespace + "/agent-new": pod("3"),
			}, "manifests two", v1("inst:v1.15.0", "1"), added),
			[]string{"added: pods " + Namespace + "/agent-new"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			unexpected, _ := compare(got, c.after)
			if strings.Join(unexpected, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("compare finds %q, want %q", unexpected, c.want)
			}
		})
	}
}
