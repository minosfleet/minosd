package attach

// The comparison behind the stand check (stand_test.go): what a snapshot of
// a cluster holds, and how two snapshots are compared. It needs no cluster,
// so it lives outside the "stand" tag and its own tests run in "make check".

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// snapshot is the state of a cluster that attach followed by detach must
// leave as it was: every Kubernetes object, and every machine's parsed
// configuration. It is kept in memory and never printed.
type snapshot struct {
	resources []string
	objects   map[string]map[string]any // "resource namespace/name"
	configs   map[string]any            // node address: the parsed configuration
	talos     map[string]string         // node address: ids of Talos manifests and static pods
}

// keepEmpty names the places in a parsed configuration document where an
// empty map is kept instead of pruned: the field of the feature. Its empty
// form, "kubernetesTalosAPIAccess: {}", is one of the forms detach has to
// write back, and pruned it would look the same as no field at all.
var keepEmpty = map[string]bool{".machine.features.kubernetesTalosAPIAccess": true}

// prune drops what is empty: Talos writes or omits empty lists and maps as
// it pleases, and the configuration is compared parsed. at is the place of v
// in its document, for keepEmpty.
func prune(v any, at string) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if p := prune(e, at+"."+k); p != nil {
				out[k] = p
			}
		}
		if len(out) == 0 && !keepEmpty[at] {
			return nil
		}
		return out
	case []any:
		var out []any
		for _, e := range x {
			if p := prune(e, at+"[]"); p != nil {
				out = append(out, p)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return v
}

var errSnapshotConfig = errors.New("the configuration cannot be parsed")

// parseConfig parses the documents of one machine's configuration, as
// "talosctl get machineconfig" returns them, pruned and in a fixed order.
// Its error says nothing of the text.
func parseConfig(spec string) ([]any, error) {
	var docs []any
	dec := yaml.NewDecoder(strings.NewReader(spec))
	for {
		var d map[string]any
		if err := dec.Decode(&d); err == io.EOF {
			break
		} else if err != nil {
			return nil, errSnapshotConfig
		}
		if p := prune(d, ""); p != nil {
			docs = append(docs, p)
		}
	}
	sortDocs(docs)
	return docs, nil
}

// sortDocs puts parsed documents in a fixed order: documents have no order
// of their own.
func sortDocs(docs []any) {
	sort.Slice(docs, func(i, j int) bool {
		x, _ := json.Marshal(docs[i])
		y, _ := json.Marshal(docs[j])
		return bytes.Compare(x, y) < 0
	})
}

// paths returns where two parsed values differ, without the values.
func paths(a, b any, at string) []string {
	if reflect.DeepEqual(a, b) {
		return nil
	}
	am, aok := a.(map[string]any)
	bm, bok := b.(map[string]any)
	if aok && bok {
		keys := map[string]bool{}
		for k := range am {
			keys[k] = true
		}
		for k := range bm {
			keys[k] = true
		}
		var out []string
		for k := range keys {
			out = append(out, paths(am[k], bm[k], at+"."+k)...)
		}
		sort.Strings(out)
		return out
	}
	al, aok := a.([]any)
	bl, bok := b.([]any)
	if aok && bok && len(al) == len(bl) {
		var out []string
		for i := range al {
			out = append(out, paths(al[i], bl[i], fmt.Sprintf("%s[%d]", at, i))...)
		}
		return out
	}
	return []string{at}
}

// isRemain reports whether an object that appeared is one of those Talos
// creates for the feature and never removes.
func isRemain(key string, obj map[string]any) bool {
	switch key {
	case "customresourcedefinitions.apiextensions.k8s.io /" + RemainCRD,
		"apiservices.apiregistration.k8s.io /" + RemainAPIService,
		"services " + RemainServiceNS + "/" + RemainService:
		return true
	}
	meta, _ := obj["metadata"].(map[string]any)
	if strings.HasPrefix(key, "endpointslices.discovery.k8s.io "+RemainServiceNS+"/") {
		labels, _ := meta["labels"].(map[string]any)
		return labels["kubernetes.io/service-name"] == RemainService
	}
	// The address is allocated anew on each attach: it is known by its
	// kind and by the Service it belongs to, not by its name.
	if strings.HasPrefix(key, "ipaddresses.networking.k8s.io /") {
		spec, _ := obj["spec"].(map[string]any)
		ref, _ := spec["parentRef"].(map[string]any)
		return ref["resource"] == "services" && ref["namespace"] == RemainServiceNS && ref["name"] == RemainService
	}
	return false
}

// compare returns what differs between two snapshots beyond what Talos
// leaves, and the remains it found.
func compare(before, after *snapshot) (unexpected, remains []string) {
	for _, r := range after.resources {
		if !contains(before.resources, r) {
			if r == "serviceaccounts.talos.dev" {
				remains = append(remains, "kind "+r)
			} else {
				unexpected = append(unexpected, "a new kind of object: "+r)
			}
		}
	}
	for _, r := range before.resources {
		if !contains(after.resources, r) {
			unexpected = append(unexpected, "a kind of object is gone: "+r)
		}
	}
	for key, obj := range after.objects {
		old, was := before.objects[key]
		switch {
		case !was && isRemain(key, obj):
			remains = append(remains, key)
		case !was:
			unexpected = append(unexpected, "added: "+key)
		case reflect.DeepEqual(old, obj):
		case key == "configmaps "+RemainInventoryNS+"/"+RemainInventory:
			// Exactly one key more, and nothing else.
			diff := paths(old, obj, "")
			if len(diff) == 1 && diff[0] == ".data."+RemainInventoryKey {
				if _, had := old["data"].(map[string]any)[RemainInventoryKey]; !had {
					remains = append(remains, key+" key "+RemainInventoryKey)
					continue
				}
			}
			unexpected = append(unexpected, "changed: "+key+" at "+strings.Join(diff, ", "))
		default:
			diff := paths(old, obj, "")
			u := "changed: " + key + " at " + strings.Join(diff, ", ")
			if strings.HasPrefix(key, "nodes /") && taintsDiffer(diff) {
				u += " (taints before: " + taintsOf(old) + "; after: " + taintsOf(obj) + ")"
			}
			unexpected = append(unexpected, u)
		}
	}
	for key := range before.objects {
		if _, is := after.objects[key]; !is {
			unexpected = append(unexpected, "removed: "+key)
		}
	}
	for node, cfg := range before.configs {
		if diff := paths(cfg, after.configs[node], ""); len(diff) > 0 {
			unexpected = append(unexpected, "the configuration of "+node+" differs at "+strings.Join(diff, ", "))
		}
		if before.talos[node] != after.talos[node] {
			unexpected = append(unexpected, "the Talos manifests or static pods of "+node+" differ")
		}
	}
	if len(before.configs) != len(after.configs) {
		unexpected = append(unexpected, "the number of nodes differs")
	}
	sort.Strings(unexpected)
	sort.Strings(remains)
	return unexpected, remains
}

// taintsDiffer says whether a node's difference is in its taints.
func taintsDiffer(diff []string) bool {
	for _, d := range diff {
		if d == ".spec.taints" || strings.HasPrefix(d, ".spec.taints[") {
			return true
		}
	}
	return false
}

// taintsOf names a node's taints by key and effect, sorted, so that a
// difference in them explains itself; values are left out.
func taintsOf(node map[string]any) string {
	spec, _ := node["spec"].(map[string]any)
	list, _ := spec["taints"].([]any)
	var out []string
	for _, t := range list {
		m, _ := t.(map[string]any)
		key, _ := m["key"].(string)
		effect, _ := m["effect"].(string)
		out = append(out, key+":"+effect)
	}
	if len(out) == 0 {
		return "none"
	}
	sort.Strings(out)
	return strings.Join(out, ", ")
}

// nodeControllerTaint says whether a taint's key is one the node
// controller puts on a node while it is not Ready or does not answer, and
// takes off by itself once it is Ready: not-ready and unreachable. Not a
// cordon (unschedulable), nor pressure on disk, memory or process ids, nor
// any other key.
func nodeControllerTaint(key string) bool {
	return key == "node.kubernetes.io/not-ready" || key == "node.kubernetes.io/unreachable"
}

// marks lists what of minosd a snapshot still holds on its objects: an
// object in the namespace of attach, the labels attach puts on its own
// objects, and any label, annotation or finalizer whose key names minosd.
// Names and values of the owner's objects may name the cluster, which is
// called minosd-* on a stand, and are not looked at. It is the part of the
// comparison that still works when an upgrade came between the snapshot
// and detach: the upgrade changes objects and configuration as Talos does,
// and none of that may carry a mark of minosd.
func marks(s *snapshot) []string {
	var out []string
	for key, obj := range s.objects {
		meta, _ := obj["metadata"].(map[string]any)
		if ns, _ := meta["namespace"].(string); ns == Namespace || key == "namespaces /"+Namespace {
			out = append(out, key)
			continue
		}
		labels, _ := meta["labels"].(map[string]any)
		for k, v := range labels {
			if strings.Contains(k, "minosd") || (k == LabelPartOf && v == PartOf) || (k == LabelManagedBy && v == ManagedBy) {
				out = append(out, key+" label "+k)
			}
		}
		annotations, _ := meta["annotations"].(map[string]any)
		for k := range annotations {
			if strings.Contains(k, "minosd") {
				out = append(out, key+" annotation "+k)
			}
		}
		finalizers, _ := meta["finalizers"].([]any)
		for _, f := range finalizers {
			if s, _ := f.(string); strings.Contains(s, "minosd") {
				out = append(out, key+" finalizer "+s)
			}
		}
	}
	sort.Strings(out)
	return out
}

// TestCompareConfig pins the parsed comparison of machine configurations:
// empty values Talos writes or omits are no difference, and the empty field
// of the feature is not the same as no field.
func TestCompareConfig(t *testing.T) {
	const node = "10.0.0.2"
	snap := func(spec string) *snapshot {
		t.Helper()
		docs, err := parseConfig(spec)
		if err != nil {
			t.Fatal(err)
		}
		return &snapshot{objects: map[string]map[string]any{}, configs: map[string]any{node: docs}, talos: map[string]string{}}
	}
	const other = "---\napiVersion: v1alpha1\nkind: HostnameConfig\nhostname: cp-1\n"
	for _, c := range []struct {
		name, before, after string
		want                []string
	}{
		{"the empty field becomes absent",
			"version: v1alpha1\nmachine:\n  type: controlplane\n  features:\n    rbac: true\n    kubernetesTalosAPIAccess: {}\n" + other,
			"version: v1alpha1\nmachine:\n  type: controlplane\n  features:\n    rbac: true\n" + other,
			[]string{"the configuration of " + node + " differs at [1].machine.features.kubernetesTalosAPIAccess"}},
		{"the empty field becomes absent, with nothing else in features",
			"version: v1alpha1\nmachine:\n  features:\n    kubernetesTalosAPIAccess: {}\n",
			"version: v1alpha1\nmachine:\n  features: {}\n",
			[]string{"the configuration of " + node + " differs at [0].machine"}},
		{"the empty field becomes enabled: false",
			"version: v1alpha1\nmachine:\n  features:\n    kubernetesTalosAPIAccess: {}\n",
			"version: v1alpha1\nmachine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n",
			[]string{"the configuration of " + node + " differs at [0].machine.features.kubernetesTalosAPIAccess.enabled"}},
		{"the empty field with empty lists is the empty field",
			"version: v1alpha1\nmachine:\n  features:\n    kubernetesTalosAPIAccess: {}\n",
			"version: v1alpha1\nmachine:\n  features:\n    kubernetesTalosAPIAccess:\n      allowedRoles: []\n      allowedKubernetesNamespaces: []\n",
			nil},
		{"empty lists and maps elsewhere are no difference",
			"version: v1alpha1\nmachine:\n  certSANs: []\n  kubelet:\n    extraArgs: {}\n  features:\n    rbac: true\n" + other,
			other + "---\nversion: v1alpha1\nmachine:\n  features:\n    rbac: true\n  network: {}\n",
			nil},
		{"an empty map elsewhere at a path of the same name is pruned",
			"version: v1alpha1\ncluster:\n  features:\n    kubernetesTalosAPIAccess: {}\nmachine:\n  type: worker\n",
			"version: v1alpha1\nmachine:\n  type: worker\n",
			nil},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _ := compare(snap(c.before), snap(c.after))
			if strings.Join(got, "\n") != strings.Join(c.want, "\n") {
				t.Errorf("compare finds %q, want %q", got, c.want)
			}
		})
	}
}

// TestMarks pins what counts as a mark of minosd left on an object.
func TestMarks(t *testing.T) {
	obj := func(ns, name string, labels, annotations map[string]any, finalizers ...any) map[string]any {
		meta := map[string]any{"name": name, "labels": labels, "annotations": annotations, "finalizers": finalizers}
		if ns != "" {
			meta["namespace"] = ns
		}
		return map[string]any{"metadata": meta}
	}
	s := &snapshot{objects: map[string]map[string]any{}}
	// A stand's own names say minosd, and so may the owner's values: no mark.
	s.objects["nodes /minosd-q13-controlplane-1"] = obj("", "minosd-q13-controlplane-1",
		map[string]any{"kubernetes.io/hostname": "minosd-q13-controlplane-1"}, nil)
	s.objects["pods kube-system/kube-apiserver-minosd-q13-controlplane-1"] = obj("kube-system", "kube-apiserver-minosd-q13-controlplane-1",
		map[string]any{LabelManagedBy: "someone-else", LabelPartOf: "kubernetes"}, map[string]any{"note": "minosd"})
	// Marks.
	s.objects["namespaces /default"] = obj("", "default", map[string]any{"minosd.io/planted": "x"}, nil)
	s.objects["configmaps default/owner"] = obj("default", "owner", nil, map[string]any{"example.minosd.io/seen": "x"}, "minosd.io/cleanup")
	s.objects["clusterroles.rbac.authorization.k8s.io /left"] = obj("", "left", map[string]any{LabelPartOf: PartOf, LabelManagedBy: ManagedBy}, nil)
	s.objects["namespaces /"+Namespace] = obj("", Namespace, nil, nil)
	s.objects["serviceaccounts "+Namespace+"/x"] = obj(Namespace, "x", nil, nil)
	want := []string{
		"clusterroles.rbac.authorization.k8s.io /left label " + LabelManagedBy,
		"clusterroles.rbac.authorization.k8s.io /left label " + LabelPartOf,
		"configmaps default/owner annotation example.minosd.io/seen",
		"configmaps default/owner finalizer minosd.io/cleanup",
		"namespaces /default label minosd.io/planted",
		"namespaces /" + Namespace,
		"serviceaccounts " + Namespace + "/x",
	}
	sort.Strings(want)
	if got := marks(s); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("marks finds\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// rebootChurn says whether a difference of two snapshots is what a reboot
// of the cluster's machines remakes, and nothing more: a pod of
// kube-system made again (added, removed), a static pod's mirror whose
// config annotations, uid and creation time changed, kube-dns's endpoints
// that follow its pods, and the generation of the default/kubernetes
// EndpointSlice, which the API server writes again when it starts. Runs
// that reboot machines (the upgrade phase) log these instead of failing.
func rebootChurn(u string) bool {
	switch {
	case strings.HasPrefix(u, "added: pods kube-system/"), strings.HasPrefix(u, "removed: pods kube-system/"),
		// Cilium keeps an object of its own for each pod, named as the pod.
		strings.HasPrefix(u, "added: ciliumendpoints.cilium.io kube-system/"), strings.HasPrefix(u, "removed: ciliumendpoints.cilium.io kube-system/"),
		strings.HasPrefix(u, "changed: endpoints kube-system/kube-dns at "),
		strings.HasPrefix(u, "changed: endpointslices.discovery.k8s.io kube-system/kube-dns-"),
		u == "changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation":
		return true
	}
	rest, ok := strings.CutPrefix(u, "changed: pods kube-system/")
	if !ok {
		return false
	}
	_, at, ok := strings.Cut(rest, " at ")
	if !ok {
		return false
	}
	for _, f := range strings.Split(at, ", ") {
		switch f {
		case ".metadata.annotations.kubernetes.io/config.hash", ".metadata.annotations.kubernetes.io/config.mirror",
			".metadata.annotations.kubernetes.io/config.seen", ".metadata.uid", ".metadata.creationTimestamp":
		default:
			return false
		}
	}
	return true
}

// csrCleaned says whether a difference is a certificate request that
// Kubernetes itself removed: the controller manager's cleaner deletes an
// approved request an hour after it was issued, and any request after a
// day. A run that takes longer than an hour on a fresh stand sees the
// stand's bootstrap requests go. minosd holds no right on certificate
// requests in any mode, so their removal is never its doing.
func csrCleaned(u string) bool {
	return strings.HasPrefix(u, "removed: certificatesigningrequests.certificates.k8s.io /")
}

func TestCSRCleaned(t *testing.T) {
	cases := map[string]bool{
		"removed: certificatesigningrequests.certificates.k8s.io /csr-2qqqc":            true,
		"added: certificatesigningrequests.certificates.k8s.io /csr-2qqqc":              false,
		"changed: certificatesigningrequests.certificates.k8s.io /csr-2qqqc at .status": false,
		"removed: secrets kube-system/csr-2qqqc":                                        false,
	}
	for u, want := range cases {
		if got := csrCleaned(u); got != want {
			t.Errorf("%q: %v, want %v", u, got, want)
		}
	}
}

func TestRebootChurn(t *testing.T) {
	cases := map[string]bool{
		"added: pods kube-system/coredns-f98564579-nhr6c":                                                                   true,
		"removed: pods kube-system/kube-proxy-srq68":                                                                        true,
		"changed: endpoints kube-system/kube-dns at .metadata.annotations.endpoints.kubernetes.io/last-change-trigger-time": true,
		"changed: endpointslices.discovery.k8s.io kube-system/kube-dns-bsvnt at .endpoints[0].addresses[0]":                 true,
		"changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation":                               true,
		"changed: pods kube-system/kube-apiserver-cp-1 at .metadata.annotations.kubernetes.io/config.hash, .metadata.annotations.kubernetes.io/config.mirror, .metadata.annotations.kubernetes.io/config.seen, .metadata.creationTimestamp, .metadata.uid": true,
		"added: ciliumendpoints.cilium.io kube-system/coredns-6cb54fb45c-6hcp6":   true,
		"removed: ciliumendpoints.cilium.io kube-system/coredns-6cb54fb45c-n7kq4": true,
		"removed: ciliumendpoints.cilium.io default/web-1":                        false,
		"changed: ciliumnodes.cilium.io /cp-1 at .spec":                           false,
		// Anything else of a static pod, another namespace, a node, the
		// default/kubernetes slice beyond its generation: a difference.
		"changed: pods kube-system/kube-apiserver-cp-1 at .metadata.annotations.kubernetes.io/config.hash, .spec.containers[0].image": false,
		"changed: pods kube-system/kube-apiserver-cp-1 at .metadata.labels.tier":                                                      false,
		"added: pods default/web-1": false,
		"changed: nodes /minosd-q14-worker-1 at .spec.taints, .spec.unschedulable":                    false,
		"changed: endpointslices.discovery.k8s.io default/kubernetes at .metadata.generation, .ports": false,
		"changed: endpoints kube-system/other at .subsets":                                            false,
		"changed: configmaps kube-system/coredns at .data.Corefile":                                   false,
	}
	for u, want := range cases {
		if got := rebootChurn(u); got != want {
			t.Errorf("%q: %v, want %v", u, got, want)
		}
	}
}

// TestCompareNodeTaints pins that a difference in a node's taints names
// them on both sides, by key and effect, and nothing of their values.
func TestCompareNodeTaints(t *testing.T) {
	node := func(taints ...any) map[string]any {
		spec := map[string]any{"podCIDR": "10.244.2.0/24"}
		if taints != nil {
			spec["taints"] = taints
		}
		return map[string]any{"kind": "Node", "metadata": map[string]any{"name": "w-2"}, "spec": spec}
	}
	notReady := map[string]any{"key": "node.kubernetes.io/not-ready", "effect": "NoSchedule"}
	unreachable := map[string]any{"key": "node.kubernetes.io/unreachable", "effect": "NoExecute", "timeAdded": "2026-12-30T04:00:00Z"}
	owner := map[string]any{"key": "example.com/gpu", "value": "secret-ish", "effect": "NoSchedule"}
	snap := func(n map[string]any) *snapshot {
		return &snapshot{objects: map[string]map[string]any{"nodes /w-2": n}, configs: map[string]any{}, talos: map[string]string{}}
	}
	for _, c := range []struct {
		name          string
		before, after map[string]any
		want          string
	}{
		{"a taint gone", node(unreachable, notReady), node(), "changed: nodes /w-2 at .spec.taints (taints before: node.kubernetes.io/not-ready:NoSchedule, node.kubernetes.io/unreachable:NoExecute; after: none)"},
		{"a taint come", node(owner), node(owner, notReady), "changed: nodes /w-2 at .spec.taints (taints before: example.com/gpu:NoSchedule; after: example.com/gpu:NoSchedule, node.kubernetes.io/not-ready:NoSchedule)"},
		{"one taint for another", node(notReady), node(owner), "changed: nodes /w-2 at .spec.taints[0].key, .spec.taints[0].value (taints before: node.kubernetes.io/not-ready:NoSchedule; after: example.com/gpu:NoSchedule)"},
		{"no taint in the difference", map[string]any{"kind": "Node", "metadata": map[string]any{"name": "w-2"}, "spec": map[string]any{"podCIDR": "a"}}, node(), "changed: nodes /w-2 at .spec.podCIDR"},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _ := compare(snap(c.before), snap(c.after))
			if len(got) != 1 || got[0] != c.want {
				t.Errorf("got %q\nwant %q", got, c.want)
			}
			if strings.Contains(strings.Join(got, ""), "secret-ish") {
				t.Error("a taint's value is printed")
			}
		})
	}
}

// The wait before a baseline snapshot waits for the node controller's two
// passing taints only, never for a lasting one.
func TestNodeControllerTaint(t *testing.T) {
	for key, want := range map[string]bool{
		"node.kubernetes.io/not-ready":           true,
		"node.kubernetes.io/unreachable":         true,
		"node.kubernetes.io/unschedulable":       false,
		"node.kubernetes.io/disk-pressure":       false,
		"node.kubernetes.io/memory-pressure":     false,
		"node.kubernetes.io/pid-pressure":        false,
		"node.kubernetes.io/network-unavailable": false,
		"node-role.kubernetes.io/control-plane":  false,
		"example.com/not-ready":                  false,
		"":                                       false,
	} {
		if got := nodeControllerTaint(key); got != want {
			t.Errorf("nodeControllerTaint(%q) = %v, want %v", key, got, want)
		}
	}
}
