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
	"strconv"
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

// isConfigDiff says whether a difference of two snapshots is in a
// machine's configuration or its Talos manifests and static pods.
func isConfigDiff(u string) bool {
	return strings.HasPrefix(u, "the configuration of ") || strings.HasPrefix(u, "the Talos manifests or static pods of ") || u == "the number of nodes differs"
}

// ownerUpgradeCause names the cause of a difference between pre and post,
// the snapshots just before and just after the owner's upgrade of every
// machine, one reboot each: what a reboot remakes, or what Talos's new line
// changes. "" when no known cause explains it, a machine's configuration
// or Talos manifests included: this upgrade changes none of them. The list
// was written from the differences of a real upgrade from 1.14.5 to 1.15.0
// and from Talos's own code of the two versions.
func ownerUpgradeCause(u string, pre, post *snapshot) string {
	switch {
	case isConfigDiff(u):
		return ""
	case rebootChurn(u):
		return "a reboot makes the pods of kube-system again, with their endpoints, and the mirrors of the static pods"
	case endpointStamps(u):
		return "an endpoint is written again when its pods come back"
	case strings.HasPrefix(u, "added: certificatesigningrequests.certificates.k8s.io /csr-"):
		return "a rebooted kubelet asks again for its serving certificate"
	case csrCleaned(u):
		return "Kubernetes's cleaner removes a certificate request an hour after it was issued"
	case strings.HasPrefix(u, "added: pods "+Namespace+"/"), strings.HasPrefix(u, "removed: pods "+Namespace+"/"):
		return "the agent's pods are made again when their machine reboots"
	case strings.HasPrefix(u, "changed: leases.coordination.k8s.io "+Namespace+"/"):
		return "the agent's Lease is renewed, and changes hands as its pods are made again"
	}
	return newLineStaticPod(u, pre, post)
}

// mirrorAnnotations are the paths of a static pod's mirror that a reboot
// writes again (rebootChurn).
var mirrorAnnotations = []string{".metadata.annotations.kubernetes.io/config.hash", ".metadata.annotations.kubernetes.io/config.mirror",
	".metadata.annotations.kubernetes.io/config.seen", ".metadata.uid", ".metadata.creationTimestamp"}

// newLineStaticPod is the cause of a change of a control plane static
// pod's mirror that Talos 1.15 renders differently from 1.14, besides what
// a reboot writes again: the API server's pod carries the etcd CA's
// fingerprint (talos.dev/etcd-ca-fingerprint), so that it restarts when the
// etcd CAs change; the controller manager's --root-ca-file is ca-bundle.crt
// where it was ca.crt. Talos's control_plane_static_pod.go, the template
// apiserver.go and control_plane_final.go of v1.15.0 against v1.14.5.
func newLineStaticPod(u string, pre, post *snapshot) string {
	rest, ok := strings.CutPrefix(u, "changed: pods kube-system/")
	if !ok {
		return ""
	}
	name, at, ok := strings.Cut(rest, " at ")
	if !ok || strings.Contains(name, " ") {
		return ""
	}
	key := "pods kube-system/" + name
	var cause string
	for _, f := range strings.Split(at, ", ") {
		switch {
		case slices.Contains(mirrorAnnotations, f):
		case strings.HasPrefix(name, "kube-apiserver-") && f == ".metadata.annotations.talos.dev/etcd-ca-fingerprint":
			cause = "Talos 1.15 gives the API server's static pod the etcd CA's fingerprint, so that it restarts when etcd's CAs change"
		case strings.HasPrefix(name, "kube-controller-manager-") && strings.HasPrefix(f, ".spec.containers[0].command[") &&
			podArg(pre, key, f) == "--root-ca-file=/system/secrets/kubernetes/kube-controller-manager/ca.crt" &&
			podArg(post, key, f) == "--root-ca-file=/system/secrets/kubernetes/kube-controller-manager/ca-bundle.crt":
			cause = "Talos 1.15 gives the controller manager the CA bundle as its --root-ca-file, ca-bundle.crt for ca.crt"
		default:
			return ""
		}
	}
	return cause
}

// podArg is the element of the first container's command a path names,
// ".spec.containers[0].command[N]", in a snapshot's pod; "" when there is
// none.
func podArg(s *snapshot, key, path string) string {
	if s == nil {
		return ""
	}
	n, ok := strings.CutPrefix(path, ".spec.containers[0].command[")
	if !ok || !strings.HasSuffix(n, "]") {
		return ""
	}
	i, err := strconv.Atoi(strings.TrimSuffix(n, "]"))
	if err != nil {
		return ""
	}
	spec, _ := s.objects[key]["spec"].(map[string]any)
	containers, _ := spec["containers"].([]any)
	if len(containers) == 0 {
		return ""
	}
	c, _ := containers[0].(map[string]any)
	command, _ := c["command"].([]any)
	if i < 0 || i >= len(command) {
		return ""
	}
	arg, _ := command[i].(string)
	return arg
}

// plantedOwnerObject is the owner's object the plant owner-upgrade-object
// changes in what is read just after the upgrade.
const plantedOwnerObject = "services default/kubernetes"

// plantOwnerObject puts a label on an owner's object in a snapshot, as a
// write of minosd during the upgrade would. The snapshot's maps are its
// own afterwards: the object is copied, not changed in place.
func plantOwnerObject(s *snapshot) {
	obj, _ := deepCopy(s.objects[plantedOwnerObject]).(map[string]any)
	if obj == nil {
		obj = map[string]any{}
	}
	meta, _ := obj["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		obj["metadata"] = meta
	}
	labels, _ := meta["labels"].(map[string]any)
	if labels == nil {
		labels = map[string]any{}
		meta["labels"] = labels
	}
	labels["planted-by"] = "the-test"
	s.objects[plantedOwnerObject] = obj
}

// shallowSnapshot is a snapshot whose maps can be changed without changing
// s; the values in them are shared.
func shallowSnapshot(s *snapshot) *snapshot {
	out := &snapshot{resources: slices.Clone(s.resources), objects: map[string]map[string]any{}, configs: map[string]any{}, talos: map[string]string{}}
	for k, v := range s.objects {
		out.objects[k] = v
	}
	for k, v := range s.configs {
		out.configs[k] = v
	}
	for k, v := range s.talos {
		out.talos[k] = v
	}
	return out
}

// deepCopy copies the maps and lists of a parsed value.
func deepCopy(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, e := range x {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = deepCopy(e)
		}
		return out
	}
	return v
}

// Every difference over the owner's upgrade needs its cause; a machine's
// configuration, its Talos manifests and an owner's object have none.
func TestOwnerUpgradeCause(t *testing.T) {
	for u, explained := range map[string]bool{
		"added: pods kube-system/kube-proxy-7xk2p": true,
		"changed: pods kube-system/kube-apiserver-cp-1 at .metadata.annotations.kubernetes.io/config.seen, .metadata.uid":   true,
		"changed: endpoints kube-system/kube-dns at .metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time": true,
		"added: certificatesigningrequests.certificates.k8s.io /csr-8bq4z":                                                  true,
		"removed: certificatesigningrequests.certificates.k8s.io /csr-2qqqc":                                                true,
		"added: pods " + Namespace + "/minosd-agent-65cf474465-8dhvx":                                                       true,
		"changed: leases.coordination.k8s.io " + Namespace + "/minosd-agent at .spec.holderIdentity":                        true,
		"the configuration of 10.0.0.2 differs at [1].machine.install.image":                                                false,
		"the Talos manifests or static pods of 10.0.0.2 differ":                                                             false,
		"the number of nodes differs":                                                false,
		"changed: services default/kubernetes at .metadata.labels.planted-by":        false,
		"changed: configmaps kube-system/coredns at .data.Corefile":                  false,
		"changed: pods kube-system/kube-apiserver-cp-1 at .spec.containers[0].image": false,
		"changed: pods kube-system/kube-apiserver-cp-1 at .metadata.annotations.kubernetes.io/config.seen, .metadata.annotations.talos.dev/etcd-ca-fingerprint, .metadata.uid": true,
		"changed: pods kube-system/kube-scheduler-cp-1 at .metadata.annotations.talos.dev/etcd-ca-fingerprint":                                                                 false,
		"changed: pods kube-system/kube-apiserver-cp-1 at .metadata.annotations.talos.dev/etcd-ca-fingerprint, .spec.containers[0].command[3]":                                 false,
		"added: configmaps " + Namespace + "/minosd-agent":                  false,
		"changed: deployments.apps " + Namespace + "/minosd-agent at .spec": false,
		"added: pods default/web-1":                                         false,
	} {
		if got := ownerUpgradeCause(u, nil, nil); (got != "") != explained {
			t.Errorf("ownerUpgradeCause(%q) = %q, want explained %v", u, got, explained)
		}
	}
	// The plant is a difference that needs a cause and has none.
	before := &snapshot{objects: map[string]map[string]any{plantedOwnerObject: {"metadata": map[string]any{"name": "kubernetes"}}}, configs: map[string]any{}, talos: map[string]string{}}
	after := &snapshot{objects: map[string]map[string]any{plantedOwnerObject: {"metadata": map[string]any{"name": "kubernetes"}}}, configs: map[string]any{}, talos: map[string]string{}}
	planted := shallowSnapshot(after)
	plantOwnerObject(planted)
	if m, _ := after.objects[plantedOwnerObject]["metadata"].(map[string]any); m["labels"] != nil {
		t.Error("the plant changed the snapshot it was given a copy of")
	}
	got := unexpectedOfPlain(before, planted)
	if len(got) != 1 || got[0] != "changed: services default/kubernetes at .metadata.labels" || ownerUpgradeCause(got[0], nil, nil) != "" {
		t.Errorf("the planted label gives %q", got)
	}
}

// unexpectedOfPlain is compare's list of differences, for a test without a
// cluster.
func unexpectedOfPlain(one, other *snapshot) []string {
	u, _ := compare(one, other)
	return u
}

// The controller manager's command changes over the upgrade only in its
// --root-ca-file, from ca.crt to ca-bundle.crt, as Talos 1.15 renders it;
// any other argument changed is no known cause.
func TestNewLineControllerManager(t *testing.T) {
	const key = "pods kube-system/kube-controller-manager-cp-1"
	pod := func(args ...string) *snapshot {
		command := []any{}
		for _, a := range args {
			command = append(command, a)
		}
		return &snapshot{objects: map[string]map[string]any{key: {"spec": map[string]any{"containers": []any{map[string]any{"command": command}}}}}}
	}
	const at = "changed: " + key + " at .metadata.annotations.kubernetes.io/config.seen, .spec.containers[0].command[1]"
	for _, c := range []struct {
		name      string
		pre, post string
		explained bool
	}{
		{"the CA bundle", "--root-ca-file=/system/secrets/kubernetes/kube-controller-manager/ca.crt", "--root-ca-file=/system/secrets/kubernetes/kube-controller-manager/ca-bundle.crt", true},
		{"another flag", "--v=2", "--v=4", false},
		{"the root CA somewhere else", "--root-ca-file=/system/secrets/kubernetes/kube-controller-manager/ca.crt", "--root-ca-file=/etc/other.crt", false},
		{"back to ca.crt", "--root-ca-file=/system/secrets/kubernetes/kube-controller-manager/ca-bundle.crt", "--root-ca-file=/system/secrets/kubernetes/kube-controller-manager/ca.crt", false},
	} {
		got := ownerUpgradeCause(at, pod("kube-controller-manager", c.pre), pod("kube-controller-manager", c.post))
		if (got != "") != c.explained {
			t.Errorf("%s: %q, want explained %v", c.name, got, c.explained)
		}
	}
	if got := ownerUpgradeCause(at, nil, nil); got != "" {
		t.Errorf("without the snapshots: %q", got)
	}
}
