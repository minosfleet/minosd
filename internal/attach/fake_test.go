package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// fakeCluster answers the commands attach and detach run, the way kubectl
// and talosctl answer on a real cluster (the shapes were taken from Talos
// 1.13.12 and 1.14.5 clusters), and keeps the state they change. It fails
// the test on a command it does not know: a new command must be added here
// on purpose.
//
// What it says about objects it says as kubectl does: it builds each object
// as a value and has encoding/json write it, which is what kubectl does
// with what the API server sent. A name, a label, a finalizer or an owner
// reference of the model can therefore be any string at all, and reaches
// the code under test in the bytes a real kubectl would print for it. The
// model does not check what the API server would refuse: it is at least as
// hostile as a cluster can be.
//
// Nothing goes at once that takes time on a cluster: a pod that is being
// deleted is there until its node has stopped it (podGrace listings later,
// or never while nodeDown), and an object whose owner is gone is there
// until the garbage collector comes by (gcDelay listings later, or never
// with noGC).
type fakeCluster struct {
	// rootCA and rootCAErr answer the read of kube-system/kube-root-ca.crt.
	rootCA    []byte
	rootCAErr error
	t         *testing.T

	nodes         []Node
	conf          map[string]*nodeConf // by control plane address
	clientVersion string
	down          map[string]bool   // addresses whose Talos API does not answer
	talosNames    map[string]string // by address: the node name the machine reports, when not the node's own

	nsExists  bool
	nsLabeled bool
	entries   []obj
	// outside are the objects in kube-system under the names of attach's
	// Role and RoleBinding there (InNamespace is kube-system), and those of
	// no namespace under the name of its ClusterRole and ClusterRoleBinding
	// (ClusterScoped).
	outside []obj
	// clusterObjs are the manage mode's objects outside attach's namespace
	// under attach's names: its ClusterRole and ClusterRoleBinding (of no
	// namespace), and its Role and RoleBinding in kube-system (InNamespace
	// is kube-system).
	clusterObjs []obj
	// tick counts the listings of the namespace: the model's clock.
	tick int
	// podGrace is how many listings a pod that is being deleted stays
	// before its node has stopped it; nodeDown keeps it for good.
	podGrace int
	nodeDown bool
	// gcDelay is how many listings pass before the garbage collector
	// deletes an object whose owner is gone; noGC keeps it from coming.
	gcDelay int
	noGC    bool
	// immutable names Secrets marked immutable.
	immutable map[string]bool
	// reviewStatus, when set, is the status every SubjectAccessReview comes
	// back with, in place of the model's own answer.
	reviewStatus map[string]any
	// reviewForbidden makes the question itself be refused: the owner's
	// account may not create a SubjectAccessReview.
	reviewForbidden bool
	// onListing runs before each listing of the namespace is answered: a
	// hand that changes the cluster while detach or attach is at work.
	onListing func()
	// reviewsAt holds, for each SubjectAccessReview, how many changes had
	// been made when it was asked.
	reviewsAt []int
	crd       bool     // Talos's kind for ServiceAccounts, with its APIService
	invKey    bool     // Talos's record that it created the kind
	svc       bool     // the Service default/talos and what comes with it
	otherSAs  []string // namespace/name of Talos ServiceAccounts of others

	record string // the content of the record of attach, when it is in the cluster
	// roleVerbs holds, by the name of a Role, the rules it was last applied
	// with, each as "resource[names]: verbs". An apply replaces them, as
	// the API server replaces the rules of a Role.
	roleVerbs map[string][]string
	// roleRules holds the same rules for the authorizer of the model: by
	// the name of a Role, what it allows. A Role counts while a RoleBinding
	// of its name is in the cluster.
	roleRules map[string][]fakeRule
	// alsoMayCreate names kinds the agent's account may create through
	// something that is not a Role of attach: a binding of someone else's.
	alsoMayCreate map[string]bool
	// otherManager names, by "Kind/name", another field manager that wrote
	// fields of the object with other values than attach's manifest: an
	// apply without --force-conflicts is refused for it, as server-side
	// apply refuses it.
	otherManager map[string]string
	// content says, by "Kind/name", how much an object the agent writes
	// into holds: the number of keys of a Secret, 1 for a Lease with a
	// holder.
	content  map[string]int
	noConfig map[string]bool // addresses whose machine configuration cannot be read
	// rawConfig replaces, by address, the machine configuration the machine
	// returns: for shapes the model cannot hold.
	rawConfig map[string]string

	// beforeStore changes, by "Kind/name", an applied object before the
	// API server keeps it: a field another manager holds, which an apply
	// does not take away.
	beforeStore func(key string, doc map[string]any)

	// afterPatch changes what a machine holds after Talos took a patch: a
	// Talos that does not give what the patch asked for.
	afterPatch func(*nodeConf)

	nsTerminating bool // the namespace is being deleted and is still there
	// refuseDelete names, by "Kind/name", objects whose delete the API
	// server refuses outright: a webhook of the owner's, a missing right.
	refuseDelete map[string]bool

	// oldPods is how many reads of the rollout wait still see a pod of an
	// older template of the agent's (below zero: every read);
	// deploymentStatus replaces fields of the Deployment's status.
	oldPods int
	// oldPodPhase, when set, is the phase of that pod, which is then not
	// being deleted: it has ended, as one left Completed by a reboot.
	oldPodPhase      string
	rolloutReads     int
	rsRevision       string // the revision of the current ReplicaSet when set, else the Deployment's
	hidePods         bool   // the rollout wait's read lists no pod
	deploymentStatus map[string]any

	failOn string // a command containing this fails
	// trying are the machines that run a change Talos has not kept.
	trying     map[string]bool
	failStderr string // with this on its error stream
	mutations  []string
	// foreground lists the objects whose delete asked for foreground
	// deletion; podsAtRoleDelete is how many pods were in the namespace
	// when the agent's Role was deleted, -1 before that.
	foreground       []string
	podsAtRoleDelete int
	patched          [][][]byte // the patches of every call of talosctl that changed a configuration
	pipes            [][2][]string
	// feeds are the commands Feed ran, with what they were given on
	// standard input; that input is not in seen.
	feeds []fed
	seen  [][]byte // everything given to a tool: arguments and input
}

func newFakeCluster(t *testing.T, version string) *fakeCluster {
	prefix := "10.6.0."
	return &fakeCluster{
		t: t,
		nodes: []Node{
			{Name: "cp-1", Address: prefix + "2", ControlPlane: true, Talos: version},
			{Name: "worker-1", Address: prefix + "3", Talos: version},
		},
		conf:          map[string]*nodeConf{prefix + "2": {}},
		clientVersion: version,
		down:          map[string]bool{},
		talosNames:    map[string]string{},
		noConfig:      map[string]bool{},
		rawConfig:     map[string]string{},
		roleVerbs:     map[string][]string{},
		roleRules:     map[string][]fakeRule{},
		alsoMayCreate: map[string]bool{},
		otherManager:  map[string]string{},
		content:       map[string]int{},
		refuseDelete:  map[string]bool{},
		immutable:     map[string]bool{},
		podGrace:      1,
		gcDelay:       1,
	}
}

// fakeRule is one rule of a Role, as the authorizer of the model reads it.
type fakeRule struct {
	resources, names, verbs []string
}

// agentMay answers as the RBAC authorizer does for the agent's account and
// a request that names no object: a rule with resourceNames never allows
// "create", because the name is not known when the right is asked for.
func (f *fakeCluster) agentMay(verb, resource string) bool {
	if verb == "create" && f.alsoMayCreate[resource] {
		return true
	}
	for role, rules := range f.roleRules {
		if !f.has("RoleBinding", role) || !f.has("Role", role) {
			continue
		}
		for _, r := range rules {
			if contains(r.resources, resource) && contains(r.verbs, verb) && len(r.names) == 0 {
				return true
			}
		}
	}
	return false
}

// configMarker stands in for the keys of a machine configuration. The
// configuration the model returns carries it in several places; no output,
// no error, no file and no argument of a tool may ever carry it.
const configMarker = "MARKER-machine-configuration-secret-must-never-appear"

// accessConf is the feature as a configuration holds it, in one of its two
// forms. enabled is nil where the form does not say.
type accessConf struct {
	enabled    *bool
	roles      []string
	namespaces []string
}

func (c *accessConf) on() bool { return c != nil && c.enabled != nil && *c.enabled }

// nodeConf is the part of a machine's configuration that attach touches.
// Talos keeps the two forms apart, and so does this model: the field
// machine.features.kubernetesTalosAPIAccess of Talos 1.13, which an upgrade
// to 1.14 keeps, and the document KubeTalosAPIAccessConfig of Talos 1.14.
// nil means that the form is absent from the configuration.
type nodeConf struct {
	field *accessConf
	doc   *accessConf
}

func (c *nodeConf) clone() *nodeConf {
	cp := func(a *accessConf) *accessConf {
		if a == nil {
			return nil
		}
		out := &accessConf{roles: append([]string(nil), a.roles...), namespaces: append([]string(nil), a.namespaces...)}
		if a.enabled != nil {
			e := *a.enabled
			out.enabled = &e
		}
		return out
	}
	return &nodeConf{field: cp(c.field), doc: cp(c.doc)}
}

// feature is the model's configuration as the code under test should read
// it.
func (c *nodeConf) feature() Feature {
	switch {
	case c.doc != nil:
		return Feature{Form: FormDocument, Roles: c.doc.roles, Namespaces: c.doc.namespaces}
	case c.field != nil:
		return Feature{Form: FormField, Enabled: c.field.enabled, Roles: c.field.roles, Namespaces: c.field.namespaces}
	}
	return absent()
}

func (f *fakeCluster) versionOf(addr string) string {
	for _, n := range f.nodes {
		if n.Address == addr {
			return n.Talos
		}
	}
	return ""
}

// state is what Talos reports of the feature on a machine. Talos 1.13
// reports the lists of the field also when it is switched off; from 1.14 on
// the lists are empty unless the feature is on (the controller of each
// release was read).
func (f *fakeCluster) state(addr string) AccessState {
	c := f.conf[addr]
	s := AccessState{Node: addr}
	if strings.HasPrefix(f.versionOf(addr), "v1.13.") {
		if c.field != nil {
			s.Enabled, s.Roles, s.Namespaces = c.field.on(), c.field.roles, c.field.namespaces
		}
		return s
	}
	switch {
	case c.doc != nil:
		s.Enabled, s.Roles, s.Namespaces = true, c.doc.roles, c.doc.namespaces
	case c.field.on():
		s.Enabled, s.Roles, s.Namespaces = true, c.field.roles, c.field.namespaces
	}
	return s
}

func boolp(b bool) *bool { return &b }

// setField puts the field of Talos 1.13 into a machine's configuration, as
// its owner would.
func (f *fakeCluster) setField(addr string, enabled bool, roles, namespaces []string) {
	f.conf[addr].field = &accessConf{enabled: &enabled, roles: roles, namespaces: namespaces}
}

// setDoc puts the document of Talos 1.14 into a machine's configuration.
func (f *fakeCluster) setDoc(addr string, roles, namespaces []string) {
	f.conf[addr].doc = &accessConf{roles: roles, namespaces: namespaces}
}

// setOn switches the feature on in the form of the machine's line.
func (f *fakeCluster) setOn(addr string, roles, namespaces []string) {
	if strings.HasPrefix(f.versionOf(addr), "v1.13.") {
		f.setField(addr, true, roles, namespaces)
	} else {
		f.setDoc(addr, roles, namespaces)
	}
}

// machineConfig writes the configuration of a machine the way Talos stores
// it: the main document, then the named ones. Everything around the feature
// is a marker: the code under test must take the feature and nothing else.
func (f *fakeCluster) machineConfig(addr string) string {
	if raw, ok := f.rawConfig[addr]; ok {
		return raw
	}
	c := f.conf[addr]
	var b strings.Builder
	list := func(indent, key string, values []string) {
		if len(values) == 0 {
			return
		}
		fmt.Fprintf(&b, "%s%s:\n", indent, key)
		for _, v := range values {
			fmt.Fprintf(&b, "%s    - %s\n", indent, v)
		}
	}
	b.WriteString("version: v1alpha1 # " + configMarker + "\ndebug: false\npersist: true\nmachine:\n    type: controlplane\n")
	b.WriteString("    token: " + configMarker + "\n    ca:\n        crt: " + configMarker + "\n        key: " + configMarker + "\n")
	b.WriteString("    kubelet:\n        extraArgs:\n            kubernetesTalosAPIAccess: " + configMarker + "\n")
	b.WriteString("    features:\n        rbac: true\n")
	if c.field != nil {
		if c.field.enabled == nil && len(c.field.roles) == 0 && len(c.field.namespaces) == 0 {
			b.WriteString("        kubernetesTalosAPIAccess: {}\n")
		} else {
			b.WriteString("        kubernetesTalosAPIAccess:\n")
			if c.field.enabled != nil {
				fmt.Fprintf(&b, "            enabled: %t\n", *c.field.enabled)
			}
			list("            ", "allowedRoles", c.field.roles)
			list("            ", "allowedKubernetesNamespaces", c.field.namespaces)
		}
	}
	b.WriteString("cluster:\n    id: " + configMarker + "\n    secret: " + configMarker + "\n    inlineManifests:\n        - name: theirs\n          contents: |\n")
	b.WriteString("            kind: KubeTalosAPIAccessConfig\n            allowedRoles: [" + configMarker + "]\n")
	b.WriteString("---\napiVersion: v1alpha1\nkind: HostnameConfig\nhostname: " + configMarker + "\n")
	if c.doc != nil {
		b.WriteString("---\napiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n")
		list("", "allowedRoles", c.doc.roles)
		list("", "allowedKubernetesNamespaces", c.doc.namespaces)
	}
	return b.String()
}

func stringsOf(v any) []string {
	var out []string
	list, _ := v.([]any)
	for _, x := range list {
		out = append(out, fmt.Sprint(x))
	}
	return out
}

// patchConfig applies one patch to a configuration the way talosctl of the
// machine's line does it (seen with talosctl 1.13.12 and 1.14.5 on
// configurations in files): a mapping is merged key by key, a list is
// appended to without looking for repeats, "$patch: delete" removes what it
// stands in and is nothing where that is absent, and a talosctl of 1.13
// does not know the document. It returns what the patch was, for the record
// of changes.
func (f *fakeCluster) patchConfig(c *nodeConf, old bool, patch []byte) (string, error) {
	var d map[string]any
	if err := yaml.Unmarshal(patch, &d); err != nil {
		f.t.Fatalf("patch: not YAML: %v", err)
	}
	merge := func(into **accessConf, from map[string]any) {
		if *into == nil {
			*into = &accessConf{}
		}
		if e, ok := from["enabled"].(bool); ok {
			(*into).enabled = &e
		}
		(*into).roles = append((*into).roles, stringsOf(from["allowedRoles"])...)
		(*into).namespaces = append((*into).namespaces, stringsOf(from["allowedKubernetesNamespaces"])...)
	}
	if d["kind"] == "KubeTalosAPIAccessConfig" {
		if d["$patch"] == "delete" {
			c.doc = nil
			return "document-delete", nil
		}
		if old {
			return "", refusal(`"KubeTalosAPIAccessConfig" "v1alpha1": not registered`)
		}
		for k := range d {
			if k != "apiVersion" && k != "kind" && k != "allowedRoles" && k != "allowedKubernetesNamespaces" {
				f.t.Fatalf("patch: a document with the key %q", k)
			}
		}
		merge(&c.doc, d)
		return "document", nil
	}
	machine, _ := d["machine"].(map[string]any)
	features, _ := machine["features"].(map[string]any)
	field, ok := features["kubernetesTalosAPIAccess"].(map[string]any)
	if !ok || len(d) != 1 || len(machine) != 1 || len(features) != 1 {
		f.t.Fatalf("patch: touches something else than the feature:\n%s", patch)
	}
	if field["$patch"] == "delete" {
		c.field = nil
		return "field-delete", nil
	}
	for k := range field {
		if k != "enabled" && k != "allowedRoles" && k != "allowedKubernetesNamespaces" {
			f.t.Fatalf("patch: a field with the key %q", k)
		}
	}
	merge(&c.field, field)
	return "field", nil
}

func refusal(msg string) error {
	return &ToolError{Bin: "talosctl", Err: errors.New("exit status 1"), Stderr: msg}
}

// patchMachine applies the patches of one call of talosctl, in their order,
// and then lets Talos look at the result: it takes all of it or nothing.
// Talos refuses the document next to the field.
func (f *fakeCluster) patchMachine(addr string, patches [][]byte) (string, error) {
	old := strings.HasPrefix(f.versionOf(addr), "v1.13.")
	c := f.conf[addr].clone()
	var what []string
	for _, p := range patches {
		w, err := f.patchConfig(c, old, p)
		if err != nil {
			return "", err
		}
		what = append(what, w)
	}
	if c.field != nil && c.doc != nil {
		return "", refusal(".machine.features.kubernetesTalosAPIAccess is already set in v1alpha1 config " + configMarker)
	}
	if f.afterPatch != nil {
		f.afterPatch(c)
	}
	f.conf[addr] = c
	return strings.Join(what, "+"), nil
}

func (f *fakeCluster) access1() *Access {
	dir := f.t.TempDir()
	kc, tc := filepath.Join(dir, "kubeconfig"), filepath.Join(dir, "talosconfig")
	for _, p := range []string{kc, tc} {
		if err := os.WriteFile(p, []byte("fixture\n"), 0o600); err != nil {
			f.t.Fatal(err)
		}
	}
	return &Access{Kubeconfig: kc, KubeContext: "admin@fake", Talosconfig: tc, CacheDir: dir, Runner: f}
}

// obj is one object of the model's namespace. Every string of it is free.
type obj struct {
	APIVersion string
	Kind       string
	Name       string
	PartOf     string   // value of the label app.kubernetes.io/part-of
	Owners     []string // "Kind/name": the name is everything after the first slash
	// Terminating says that the object is being deleted and still there.
	Terminating bool
	Finalizers  []string
	Labels      map[string]string // besides the one of PartOf
	Annotations map[string]string
	// Body is every other field of the object: spec, rules, data.
	Body map[string]any
	// InNamespace is what the object says its namespace is, when it is to
	// say another one than the agent's.
	InNamespace string
	// ClusterScoped says that the object's kind belongs to no namespace:
	// it says none.
	ClusterScoped bool

	gcAt, stopAt int // the listing at which the collector, or the node, is done; 0: not set
}

// entry is the object as the code under test should read it.
func (o obj) entry() Entry {
	e := Entry{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Name, PartOf: o.PartOf, Labels: o.labels(), Terminating: o.Terminating, Finalizers: o.Finalizers}
	for _, w := range o.Owners {
		k, n, _ := strings.Cut(w, "/")
		e.Owners = append(e.Owners, Owner{k, n})
	}
	return e
}

func (o obj) named() bool { return o.entry().named() }

// labels are all labels of the object: Labels, and the one of PartOf.
func (o obj) labels() map[string]string {
	labels := map[string]string{}
	for k, v := range o.Labels {
		labels[k] = v
	}
	if o.PartOf != "" {
		labels[LabelPartOf] = o.PartOf
	}
	if len(labels) == 0 {
		return nil
	}
	return labels
}

// marked returns the object with the mark of attach on it, as attach's
// manifest labels what it creates.
func marked(o obj) obj {
	labels := map[string]string{"app.kubernetes.io/name": AgentName, LabelManagedBy: ManagedBy}
	for k, v := range o.Labels {
		labels[k] = v
	}
	o.Labels, o.PartOf = labels, PartOf
	return o
}

// agentsLabels are the labels of a ReplicaSet or a pod of the agent's, as
// Kubernetes writes them for attach's Deployment, written out here and not
// taken from the code under test.
func agentsLabels(hash string) map[string]string {
	return map[string]string{"app.kubernetes.io/name": "minosd-agent", "app.kubernetes.io/part-of": "minosd", "pod-template-hash": hash}
}

// The hash Kubernetes's Deployment controller gives the model's one
// ReplicaSet, and the five characters it ends the name of its pod with.
const (
	fakeHash   = "5d4f8"
	fakeSuffix = "x2x9z"
)

// podOf returns what the Deployment controller and the ReplicaSet controller
// make for a Deployment: a ReplicaSet and a pod named after it, with the
// labels of its pod template and the hash.
func podOf(deployment string, template map[string]string) (rs, pod obj) {
	labels := func() map[string]string {
		out := map[string]string{"pod-template-hash": fakeHash}
		for k, v := range template {
			if k != LabelPartOf {
				out[k] = v
			}
		}
		return out
	}
	rs = obj{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: deployment + "-" + fakeHash, PartOf: template[LabelPartOf], Labels: labels(), Owners: []string{"Deployment/" + deployment}}
	pod = obj{APIVersion: "v1", Kind: "Pod", Name: rs.Name + "-" + fakeSuffix, PartOf: template[LabelPartOf], Labels: labels(), Owners: []string{"ReplicaSet/" + rs.Name}}
	return rs, pod
}

// fakeKinds says how kubectl is told each kind the model lets detach name.
// It is written out here and not taken from the code under test.
var fakeKinds = map[string][2]string{
	"deployments.v1.apps":                       {"apps/v1", "Deployment"},
	"replicasets.v1.apps":                       {"apps/v1", "ReplicaSet"},
	"pods.v1.":                                  {"v1", "Pod"},
	"networkpolicies.v1.networking.k8s.io":      {"networking.k8s.io/v1", "NetworkPolicy"},
	"serviceaccounts.v1alpha1.talos.dev":        {"talos.dev/v1alpha1", "ServiceAccount"},
	"secrets.v1.":                               {"v1", "Secret"},
	"leases.v1.coordination.k8s.io":             {"coordination.k8s.io/v1", "Lease"},
	"configmaps.v1.":                            {"v1", "ConfigMap"},
	"rolebindings.v1.rbac.authorization.k8s.io": {"rbac.authorization.k8s.io/v1", "RoleBinding"},
	"roles.v1.rbac.authorization.k8s.io":        {"rbac.authorization.k8s.io/v1", "Role"},
	"serviceaccounts.v1.":                       {"v1", "ServiceAccount"},
}

// fakeNameRE is the alphabet of a name the model lets detach give to
// kubectl, written out here as well.
var fakeNameRE = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// pruned drops what the API server leaves out when it writes an object: an
// empty list, an empty mapping, a null.
func pruned(v any) any {
	switch x := v.(type) {
	case nil:
		return nil
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			if p := pruned(e); p != nil {
				out[k] = p
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []any:
		if len(x) == 0 {
			return nil
		}
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = e
		}
		return out
	}
	return v
}

// meta is the metadata of an object as the API server returns it.
func (f *fakeCluster) meta(o obj) map[string]any {
	ns := Namespace
	if o.InNamespace != "" {
		ns = o.InNamespace
	}
	m := map[string]any{
		"name": o.Name, "namespace": ns, "uid": "uid-of-" + o.Kind + "-" + o.Name,
		"resourceVersion": "4711", "creationTimestamp": "2026-11-22T09:00:00Z",
		"managedFields": []any{map[string]any{"manager": FieldManager, "operation": "Apply", "apiVersion": o.APIVersion,
			"fieldsType": "FieldsV1", "fieldsV1": map[string]any{"f:metadata": map[string]any{"f:labels": map[string]any{}}}}},
	}
	if o.ClusterScoped {
		delete(m, "namespace")
	}
	if labels := o.labels(); len(labels) > 0 {
		m["labels"] = labels
	}
	if len(o.Annotations) > 0 {
		m["annotations"] = o.Annotations
	}
	var owners []any
	for _, w := range o.Owners {
		k, n, _ := strings.Cut(w, "/")
		owners = append(owners, map[string]any{"apiVersion": "apps/v1", "kind": k, "name": n, "uid": "uid-of-" + k + "-" + n,
			"controller": true, "blockOwnerDeletion": true})
	}
	if owners != nil {
		m["ownerReferences"] = owners
	}
	if o.Terminating {
		m["deletionTimestamp"] = "2026-11-22T10:00:00Z"
		m["deletionGracePeriodSeconds"] = 0
	}
	if len(o.Finalizers) > 0 {
		m["finalizers"] = o.Finalizers
	}
	return m
}

// whole is an object as "kubectl get -o json" prints it.
func (f *fakeCluster) whole(o obj) map[string]any {
	out := map[string]any{}
	if b, ok := pruned(map[string]any(o.Body)).(map[string]any); ok {
		for k, v := range b {
			out[k] = v
		}
	}
	if o.Kind == "Lease" && f.content["Lease/"+o.Name] > 0 {
		spec, _ := out["spec"].(map[string]any)
		if spec == nil {
			spec = map[string]any{}
		}
		spec["holderIdentity"] = "minosd-agent-5d4f8-x2x9z"
		out["spec"] = spec
	}
	if o.Kind == "Pod" || o.Kind == "Deployment" || o.Kind == "ReplicaSet" {
		out["status"] = map[string]any{"phase": "Running", "observedGeneration": 1}
	}
	meta := f.meta(o)
	if o.Kind == "Deployment" {
		// A Deployment the controller has rolled out: every replica of
		// its first revision updated and available, unless the test says
		// otherwise.
		meta["generation"] = 1
		annotations := map[string]any{revisionAnnotation: "1"}
		for k, v := range o.Annotations {
			annotations[k] = v
		}
		meta["annotations"] = annotations
		replicas := 1.0
		if spec, _ := out["spec"].(map[string]any); spec != nil {
			if n, ok := spec["replicas"].(float64); ok {
				replicas = n
			} else if n, ok := spec["replicas"].(int); ok {
				replicas = float64(n)
			}
		}
		status := map[string]any{"observedGeneration": 1, "replicas": replicas, "updatedReplicas": replicas, "readyReplicas": replicas, "availableReplicas": replicas}
		for k, v := range f.deploymentStatus {
			status[k] = v
		}
		out["status"] = status
	}
	out["apiVersion"], out["kind"], out["metadata"] = o.APIVersion, o.Kind, meta
	return out
}

// clusterKinds are the kinds of the model's objects of no namespace, in
// order.
func (f *fakeCluster) clusterKinds() string {
	var kinds []string
	for _, e := range f.clusterObjs {
		kinds = append(kinds, e.Kind)
	}
	sort.Strings(kinds)
	return strings.Join(kinds, " ")
}

func (f *fakeCluster) has(kind, name string) bool {
	for _, e := range f.entries {
		if e.Kind == kind && e.Name == name {
			return true
		}
	}
	return false
}

// add puts an object into the namespace, as a test's own hand would: what
// is there under the same name is replaced whole.
func (f *fakeCluster) add(e obj) {
	for i, x := range f.entries {
		if x.APIVersion == e.APIVersion && x.Kind == e.Kind && x.Name == e.Name {
			f.entries[i] = e
			return
		}
	}
	f.entries = append(f.entries, e)
}

// applied is add for a server-side apply: an object that is there keeps
// what the manifest does not speak of (its owners, its finalizers, that it
// is being deleted, its other labels, and every field of its body the
// manifest does not name) and gets the labels and the named fields of the
// manifest. Below the
// top, the fields of "spec" are set one by one; any other field is set
// whole.
func (f *fakeCluster) applied(e obj) {
	for i, x := range f.entries {
		if x.APIVersion == e.APIVersion && x.Kind == e.Kind && x.Name == e.Name {
			f.entries[i].PartOf = e.PartOf
			if len(e.Labels) > 0 {
				labels := map[string]string{}
				for k, v := range x.Labels {
					labels[k] = v
				}
				for k, v := range e.Labels {
					labels[k] = v
				}
				f.entries[i].Labels = labels
			}
			if e.Body == nil {
				return
			}
			body := map[string]any{}
			for k, v := range x.Body {
				body[k] = v
			}
			for k, v := range e.Body {
				was, _ := body[k].(map[string]any)
				now, isMap := v.(map[string]any)
				if k != "spec" || !isMap || was == nil {
					body[k] = v
					continue
				}
				merged := map[string]any{}
				for sk, sv := range was {
					merged[sk] = sv
				}
				for sk, sv := range now {
					merged[sk] = sv
				}
				body[k] = merged
			}
			f.entries[i].Body = body
			return
		}
	}
	f.entries = append(f.entries, e)
}

func (f *fakeCluster) find(apiVersion, kind, name string) *obj {
	for i := range f.entries {
		if e := &f.entries[i]; e.APIVersion == apiVersion && e.Kind == kind && e.Name == name {
			return e
		}
	}
	return nil
}

// remove takes an object out of the cluster at once, whatever holds it: the
// hand of a test, not a delete through the API.
func (f *fakeCluster) remove(apiVersion, kind, name string) {
	var keep []obj
	for _, e := range f.entries {
		if !(e.APIVersion == apiVersion && e.Kind == kind && e.Name == name) {
			keep = append(keep, e)
		}
	}
	f.entries = keep
	f.settle()
}

func without(list []string, drop ...string) []string {
	var out []string
	for _, v := range list {
		if !contains(drop, v) {
			out = append(out, v)
		}
	}
	return out
}

// dependents returns the indexes of the objects that name e as an owner.
// Every owner reference of the model blocks the deletion of its owner, as
// those of a ReplicaSet and a pod do.
func (f *fakeCluster) dependents(e obj) []int {
	var out []int
	for i, d := range f.entries {
		if contains(d.Owners, e.Kind+"/"+e.Name) {
			out = append(out, i)
		}
	}
	return out
}

// settle is the API server, the garbage collector and the nodes at work,
// until nothing moves any more at this tick of the model's clock:
//   - an object that is being deleted goes when no finalizer is left on it,
//     and stays, being deleted, while one is. A pod goes only when its node
//     has stopped it: podGrace listings after it had no finalizer left, and
//     never while the node is down;
//   - "foregroundDeletion" on an object that is being deleted makes the
//     collector delete its dependents first, and is taken away by the
//     collector when none is left;
//   - an object whose owner is gone is deleted by the collector, gcDelay
//     listings after the owner went, and never when the collector is off.
func (f *fakeCluster) settle() {
	for changed := true; changed; {
		changed = false
		for i := range f.entries {
			e := &f.entries[i]
			deps := f.dependents(*e)
			if e.Terminating && contains(e.Finalizers, "foregroundDeletion") {
				if len(deps) == 0 {
					e.Finalizers = without(e.Finalizers, "foregroundDeletion")
					changed = true
				}
				for _, d := range deps {
					if dep := &f.entries[d]; !dep.Terminating {
						dep.Terminating = true
						if len(f.dependents(*dep)) > 0 && !contains(dep.Finalizers, "foregroundDeletion") {
							dep.Finalizers = append(dep.Finalizers, "foregroundDeletion")
						}
						changed = true
					}
				}
			}
			for _, o := range e.Owners {
				k, n, _ := strings.Cut(o, "/")
				if f.has(k, n) || e.Terminating || f.noGC {
					continue
				}
				if e.gcAt == 0 {
					e.gcAt = f.tick + f.gcDelay
				}
				if f.tick >= e.gcAt {
					e.Terminating = true
					changed = true
				}
			}
			if e.Terminating && len(e.Finalizers) == 0 {
				if e.Kind == "Pod" {
					if e.stopAt == 0 {
						e.stopAt = f.tick + f.podGrace
					}
					if f.nodeDown || f.tick < e.stopAt {
						continue
					}
				}
				f.entries = append(f.entries[:i:i], f.entries[i+1:]...)
				changed = true
				break
			}
		}
	}
}

// Pipe implements Runner: the join token Secret, created by kubectl alone.
func (f *fakeCluster) Pipe(_ context.Context, bin string, from, to []string) error {
	f.note(bin, from, nil)
	f.note(bin, to, nil)
	f.pipes = append(f.pipes, [2][]string{from, to})
	f.mutations = append(f.mutations, "pipe secret "+JoinTokenSecret)
	if !f.nsExists {
		return errors.New("namespace not found")
	}
	f.applied(obj{APIVersion: "v1", Kind: "Secret", Name: JoinTokenSecret})
	return nil
}

type fed struct {
	args  []string
	stdin []byte
}

// Feed implements Feeder: the join token Secret given by value, applied by
// kubectl from its standard input.
func (f *fakeCluster) Feed(_ context.Context, bin string, args []string, secret []byte) error {
	f.note(bin, args, nil)
	f.feeds = append(f.feeds, fed{args, bytes.Clone(secret)})
	f.mutations = append(f.mutations, "feed secret "+JoinTokenSecret)
	if !f.nsExists {
		return errors.New("namespace not found")
	}
	var given struct {
		Metadata struct {
			Labels map[string]string `yaml:"labels"`
		} `yaml:"metadata"`
	}
	if err := yaml.Unmarshal(secret, &given); err != nil {
		f.t.Fatalf("the join token Secret is not YAML: %v", err)
	}
	labels := given.Metadata.Labels
	o := obj{APIVersion: "v1", Kind: "Secret", Name: JoinTokenSecret, PartOf: labels[LabelPartOf]}
	delete(labels, LabelPartOf)
	o.Labels = labels
	f.applied(o)
	return nil
}

func (f *fakeCluster) note(bin string, args []string, stdin []byte) {
	f.seen = append(f.seen, []byte(bin+" "+strings.Join(args, " ")), stdin)
	// Every command attach, detach and the switch give is one minosctl's
	// own runner knows: the model answers no other.
	if err := nativeKnows(args); err != nil {
		f.t.Fatalf("NativeRunner does not know the command %s %s: %v", bin, strings.Join(args, " "), err)
	}
}

// nativeKnows reports whether NativeRunner takes a command. The model's
// Access names no Talos context; one is put in, as minosctl always names it.
func nativeKnows(args []string) error {
	switch {
	case len(args) > 0 && args[0] == "--kubeconfig":
		_, err := parseKubectl(args)
		return err
	case len(args) > 2 && args[0] == "--talosconfig":
		with := append([]string{args[0], args[1], "--context", "fake"}, args[2:]...)
		if args[2] == "--context" {
			with = args
		}
		_, err := parseTalosctl(with)
		return err
	case strings.Join(args, " ") == "version --client --short":
		return nil
	}
	return errUnknownCommand
}

// Run implements Runner.
func (f *fakeCluster) Run(_ context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	f.note(bin, args, stdin)
	cmd := strings.Join(args, " ")
	if f.failOn != "" && strings.Contains(cmd, f.failOn) {
		return nil, &ToolError{Bin: bin, Args: args, Err: errors.New("exit status 1"), Stderr: "the fake was told to fail" + f.failStderr}
	}
	switch bin {
	case "kubectl":
		// Every call names the cluster: no default file, no current context.
		if len(args) < 8 || args[0] != "--kubeconfig" || args[2] != "--context" || args[3] != "admin@fake" || args[4] != "--request-timeout" || args[6] != "--cache-dir" {
			f.t.Fatalf("kubectl called without the named files: %s", cmd)
		}
		return f.kubectl(args[8:], stdin)
	case "talosctl":
		if cmd == "version --client --short" {
			return []byte("Client:\nTalos " + f.clientVersion + "\n"), nil
		}
		if len(args) < 4 || args[0] != "--talosconfig" || args[2] != "--nodes" {
			f.t.Fatalf("talosctl called without the named file and nodes: %s", cmd)
		}
		return f.talosctl(strings.Split(args[3], ","), args[4:], stdin)
	}
	f.t.Fatalf("unknown tool %s", bin)
	return nil, nil
}

func (f *fakeCluster) talosctl(nodes, args []string, stdin []byte) ([]byte, error) {
	cmd := strings.Join(args, " ")
	for _, addr := range nodes {
		if f.down[addr] {
			return nil, &ToolError{Bin: "talosctl", Err: errors.New("exit status 1"), Stderr: "rpc error: code = Unavailable desc = connection refused"}
		}
	}
	var out bytes.Buffer
	switch {
	case cmd == "get version -o json":
		for _, addr := range nodes {
			for _, n := range f.nodes {
				if n.Address == addr && n.Talos != "" {
					fmt.Fprintf(&out, "{\n \"node\": %q,\n \"spec\": {\"name\": \"Talos\", \"version\": %q}\n}\n", addr, n.Talos)
					break
				}
			}
		}
	case cmd == "get nodename -o json":
		for _, addr := range nodes {
			for _, n := range f.nodes {
				if n.Address == addr {
					name := n.Name
					if other, ok := f.talosNames[addr]; ok {
						name = other
					}
					fmt.Fprintf(&out, "{\n \"node\": %q,\n \"spec\": {\"nodename\": %q, \"hostnameVersion\": \"1\", \"skipNodeRegistration\": false}\n}\n", addr, name)
					break // one machine answers, however many Nodes have its address
				}
			}
		}
	case cmd == "get kubernetesaccessconfig -o json":
		for _, addr := range nodes {
			if f.conf[addr] != nil {
				s := f.state(addr)
				b, _ := json.Marshal(map[string]any{"node": addr, "spec": map[string]any{
					"enabled": s.Enabled, "allowedAPIRoles": append([]string{}, s.Roles...),
					"allowedKubernetesNamespaces": append([]string{}, s.Namespaces...)}})
				out.Write(append(b, '\n'))
			}
		}
	case cmd == "get machineconfig v1alpha1 -o json":
		if len(nodes) != 1 || f.conf[nodes[0]] == nil {
			f.t.Fatalf("the machine configuration was asked of %v: one control plane machine at a time", nodes)
		}
		if f.noConfig[nodes[0]] {
			return nil, refusal("rpc error: code = PermissionDenied " + configMarker)
		}
		b, _ := json.Marshal(map[string]any{
			"metadata": map[string]any{"id": "v1alpha1", "namespace": "config", "type": "MachineConfigs.config.talos.dev", "version": 7},
			"node":     nodes[0], "spec": f.machineConfig(nodes[0])})
		out.Write(append(b, '\n'))
	case len(args) >= 5 && args[0] == "patch" && args[1] == "machineconfig" && args[len(args)-1] == "--mode=no-reboot":
		if len(nodes) != 1 || f.conf[nodes[0]] == nil {
			f.t.Fatalf("patch on %v, which is not one control plane machine", nodes)
		}
		var patches [][]byte
		rest := args[2 : len(args)-1]
		if len(rest) == 0 || len(rest)%2 != 0 {
			f.t.Fatalf("patch: %s", cmd)
		}
		for i := 0; i < len(rest); i += 2 {
			if rest[i] != "--patch" || !strings.HasPrefix(rest[i+1], "@") {
				f.t.Fatalf("patch: %s", cmd)
			}
			patch, err := os.ReadFile(strings.TrimPrefix(rest[i+1], "@"))
			if err != nil {
				f.t.Fatalf("patch: %v", err)
			}
			f.seen = append(f.seen, patch)
			patches = append(patches, patch)
		}
		// As NativeRunner does: what the patches were decided on is compared
		// with the configuration they are applied to.
		if stdin != nil {
			if err := stillAsFound(nodes[0], []byte(f.machineConfig(nodes[0])), stdin); err != nil {
				return nil, err
			}
		}
		if f.trying[nodes[0]] {
			return nil, &NotKeptError{nodes[0], whyDiffers}
		}
		was := f.state(nodes[0]).Enabled
		what, err := f.patchMachine(nodes[0], patches)
		if err != nil {
			return nil, err
		}
		f.mutations = append(f.mutations, "talos "+what+" "+nodes[0])
		f.patched = append(f.patched, patches)
		if !was && f.state(nodes[0]).Enabled {
			// Talos creates its kind once, and never again while it has a
			// record of it; the Service comes back every time.
			if !f.invKey {
				f.crd, f.invKey = true, true
			}
			f.svc = true
		}
	default:
		f.t.Fatalf("talosctl: unknown command: %s", cmd)
	}
	return out.Bytes(), nil
}

// list writes a List of whole objects as "kubectl get -o json" does.
func list(items []any) ([]byte, error) {
	if items == nil {
		items = []any{}
	}
	return json.MarshalIndent(map[string]any{"apiVersion": "v1", "kind": "List", "metadata": map[string]any{"resourceVersion": ""}, "items": items}, "", "    ")
}

// listedKinds is what the model's api-resources answers, and what the
// listing of the namespace must then ask for: all of it but events,
// measurements and Secrets.
const (
	fakeAPIResources = "configmaps\nevents\nsecrets\nserviceaccounts\npods\ndeployments.apps\nreplicasets.apps\nevents.events.k8s.io\npods.metrics.k8s.io\nserviceaccounts.talos.dev\nleases.coordination.k8s.io\nnetworkpolicies.networking.k8s.io\nrolebindings.rbac.authorization.k8s.io\nroles.rbac.authorization.k8s.io\nwidgets.example.com\n"
	listedKinds      = "configmaps,serviceaccounts,pods,deployments.apps,replicasets.apps,serviceaccounts.talos.dev,leases.coordination.k8s.io,networkpolicies.networking.k8s.io,rolebindings.rbac.authorization.k8s.io,roles.rbac.authorization.k8s.io,widgets.example.com"
)

func (f *fakeCluster) kubectl(args []string, stdin []byte) ([]byte, error) {
	cmd := strings.Join(args, " ")
	name := func(present bool, s string) ([]byte, error) {
		if present {
			return []byte(s + "\n"), nil
		}
		return nil, nil
	}
	inNamespace := " --namespace " + Namespace
	switch {
	case cmd == "get nodes -o json":
		var items []map[string]any
		for _, n := range f.nodes {
			labels := map[string]string{}
			if n.ControlPlane {
				labels["node-role.kubernetes.io/control-plane"] = ""
			}
			items = append(items, map[string]any{
				"metadata": map[string]any{"name": n.Name, "labels": labels},
				"status": map[string]any{"addresses": []map[string]string{
					{"type": "InternalIP", "address": n.Address}, {"type": "Hostname", "address": n.Name}}},
			})
		}
		return json.Marshal(map[string]any{"items": items})
	case cmd == "get configmaps.v1. kube-root-ca.crt --namespace kube-system --ignore-not-found -o json":
		return f.rootCA, f.rootCAErr
	case cmd == "get namespaces.v1. "+Namespace+" --ignore-not-found -o json":
		if !f.nsExists {
			return nil, nil
		}
		meta := map[string]any{"name": Namespace, "uid": "uid-of-the-namespace", "labels": map[string]string{"kubernetes.io/metadata.name": Namespace}}
		if f.nsLabeled {
			meta["labels"] = map[string]string{"kubernetes.io/metadata.name": Namespace, LabelPartOf: PartOf, LabelManagedBy: ManagedBy}
		}
		if f.nsTerminating {
			meta["deletionTimestamp"] = "2026-11-22T10:00:00Z"
		}
		return json.MarshalIndent(map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": meta,
			"spec": map[string]any{"finalizers": []string{"kubernetes"}}, "status": map[string]any{"phase": "Active"}}, "", "    ")
	case cmd == "get deployments.v1.apps "+AgentName+inNamespace+" --ignore-not-found -o json":
		e := f.find("apps/v1", "Deployment", AgentName)
		if e == nil {
			return nil, nil
		}
		return json.MarshalIndent(f.whole(*e), "", "    ")
	case cmd == "get replicasets.v1.apps,pods.v1."+inNamespace+" --selector app.kubernetes.io/name="+AgentName+" -o json":
		// The rollout wait's read: the ReplicaSet of the current
		// template carries the Deployment's revision, and for as many
		// reads as oldPods says (all, below zero) a pod of an older one
		// is left, stopping.
		f.rolloutReads++
		var items []any
		for _, e := range f.entries {
			if e.Kind != "ReplicaSet" && e.Kind != "Pod" || e.labels()["app.kubernetes.io/name"] != AgentName || e.Kind == "Pod" && f.hidePods {
				continue
			}
			o := f.whole(e)
			if e.Kind == "ReplicaSet" {
				revision := "1"
				if f.rsRevision != "" {
					revision = f.rsRevision
				}
				o["metadata"].(map[string]any)["annotations"] = map[string]any{revisionAnnotation: revision}
			}
			items = append(items, o)
		}
		if f.oldPods < 0 || f.rolloutReads <= f.oldPods {
			rs := obj{APIVersion: "apps/v1", Kind: "ReplicaSet", Name: AgentName + "-0ld5", Labels: agentsLabels("0ld5"), Owners: []string{"Deployment/" + AgentName}}
			pod := obj{APIVersion: "v1", Kind: "Pod", Name: rs.Name + "-abcde", Labels: agentsLabels("0ld5"), Owners: []string{"ReplicaSet/" + rs.Name}, Terminating: true}
			if f.oldPodPhase != "" {
				pod.Terminating = false
			}
			old := f.whole(rs)
			old["metadata"].(map[string]any)["annotations"] = map[string]any{revisionAnnotation: "0"}
			p := f.whole(pod)
			if f.oldPodPhase != "" {
				p["status"] = map[string]any{"phase": f.oldPodPhase}
			}
			items = append(items, old, p)
		}
		return list(items)
	case cmd == "get namespaces.v1. "+Namespace+" --ignore-not-found -o name":
		return name(f.nsExists, "namespace/"+Namespace)
	case cmd == "api-resources --verbs=list --namespaced=true -o name":
		return []byte(fakeAPIResources), nil
	case cmd == "get "+listedKinds+inNamespace+" -o json":
		// One listing is one tick of the model's clock.
		if f.onListing != nil {
			f.onListing()
		}
		f.tick++
		f.settle()
		var items []any
		for _, e := range f.entries {
			if !(e.APIVersion == "v1" && e.Kind == "Secret") {
				items = append(items, f.whole(e))
			}
		}
		return list(items)
	case cmd == "get secrets.v1."+inNamespace+" -o jsonpath={range .items[*]}{.metadata}{end}":
		// kubectl writes each mapping as JSON, one after another.
		var out bytes.Buffer
		for _, e := range f.entries {
			if e.APIVersion == "v1" && e.Kind == "Secret" {
				b, _ := json.Marshal(f.meta(e))
				out.Write(b)
			}
		}
		return out.Bytes(), nil
	case len(args) == 8 && args[0] == "get" && strings.HasSuffix(cmd, inNamespace+" --ignore-not-found -o jsonpath={.metadata}"):
		kind, ok := fakeKinds[args[1]]
		if !ok || !fakeNameRE.MatchString(args[2]) {
			f.t.Errorf("kubectl was asked for an object of a kind or a name the inventory cannot have: %q", args[1:3])
			return nil, nil
		}
		// Time passes with every look at the cluster.
		f.tick++
		f.settle()
		e := f.find(kind[0], kind[1], args[2])
		if e == nil {
			return nil, nil
		}
		return json.Marshal(f.meta(*e))
	case len(args) == 8 && args[0] == "get" && args[1] == "secrets.v1." && strings.HasSuffix(cmd, inNamespace+" --ignore-not-found -o go-template={{range $k, $v := .data}}x{{end}}{{if .immutable}}i{{end}}"):
		if !f.has("Secret", args[2]) {
			return nil, nil
		}
		shape := strings.Repeat("x", f.content["Secret/"+args[2]])
		if f.immutable[args[2]] {
			shape += "i"
		}
		return []byte(shape), nil
	case cmd == "get customresourcedefinitions.v1.apiextensions.k8s.io "+RemainCRD+" --ignore-not-found -o name":
		return name(f.crd, "customresourcedefinition.apiextensions.k8s.io/"+RemainCRD)
	case cmd == "get serviceaccounts.v1alpha1.talos.dev --all-namespaces -o json":
		if !f.crd {
			f.t.Fatal("asked for Talos ServiceAccounts on a cluster without their kind")
		}
		var items []any
		for _, sa := range f.otherSAs {
			ns, n, _ := strings.Cut(sa, "/")
			items = append(items, map[string]any{"apiVersion": "talos.dev/v1alpha1", "kind": "ServiceAccount",
				"metadata": map[string]any{"namespace": ns, "name": n}, "spec": map[string]any{"roles": []string{"os:reader"}}})
		}
		if e := f.find("talos.dev/v1alpha1", "ServiceAccount", TalosServiceAccount); e != nil {
			items = append(items, f.whole(*e))
		}
		return list(items)
	case cmd == "get apiservices.v1.apiregistration.k8s.io "+RemainAPIService+" --ignore-not-found -o name":
		return name(f.crd, "apiservice.apiregistration.k8s.io/"+RemainAPIService)
	case cmd == "get services.v1. talos --namespace default --ignore-not-found -o name":
		return name(f.svc, "service/talos")
	case cmd == "get endpointslices.v1.discovery.k8s.io --namespace default --selector kubernetes.io/service-name=talos -o json":
		var items []any
		if f.svc {
			items = append(items, map[string]any{"apiVersion": "discovery.k8s.io/v1", "kind": "EndpointSlice",
				"metadata": map[string]any{"namespace": "default", "name": "talos-ipv4"}})
		}
		return list(items)
	case cmd == "get ipaddresses.v1.networking.k8s.io -o json":
		ref := func(n string) any {
			return map[string]any{"apiVersion": "networking.k8s.io/v1", "kind": "IPAddress", "metadata": map[string]any{"name": "10.96.0." + n},
				"spec": map[string]any{"parentRef": map[string]any{"group": "", "resource": "services", "namespace": "default", "name": n}}}
		}
		items := []any{ref("kubernetes")}
		if f.svc {
			items = append(items, ref("talos"))
		}
		return list(items)
	case cmd == "get configmaps.v1. "+RemainInventory+" --namespace kube-system --ignore-not-found -o json":
		data := map[string]string{"01-csr-node-bootstrap": "applied"}
		if f.invKey {
			data[RemainInventoryKey] = "applied"
		}
		return json.MarshalIndent(map[string]any{"apiVersion": "v1", "kind": "ConfigMap",
			"metadata": map[string]any{"name": RemainInventory, "namespace": "kube-system"}, "data": data}, "", "    ")
	case cmd == "wait --for=condition=Established --timeout=120s customresourcedefinitions.v1.apiextensions.k8s.io/"+RemainCRD:
		return name(f.crd, "condition met")
	case len(args) == 5 && strings.HasPrefix(cmd, "apply --server-side --field-manager=minosctl -f "):
		return f.apply(args[4], stdin, false)
	case len(args) == 6 && strings.HasPrefix(cmd, "apply --server-side --field-manager=minosctl --force-conflicts -f "):
		return f.apply(args[5], stdin, true)
	case cmd == "create -f - -o json":
		return f.review(stdin)
	case len(args) == 8 && args[0] == "patch" && args[3] == "--namespace" && args[4] == Namespace && args[5] == "--type=merge" && args[6] == "-p":
		return f.unfinalize(args[1], args[2], args[7])
	case cmd == "get secrets.v1. "+TalosServiceAccount+inNamespace+" --ignore-not-found -o name":
		return name(f.has("Secret", TalosServiceAccount), "secret/"+TalosServiceAccount)
	case cmd == "delete namespaces.v1. "+Namespace+" --ignore-not-found --wait=false":
		return f.deleteNamespace()
	case len(args) >= 7 && args[0] == "delete" && args[3] == "--namespace" && args[4] == Namespace && args[5] == "--ignore-not-found" && args[6] == "--wait=false":
		foreground := len(args) == 8 && args[7] == "--cascade=foreground"
		if len(args) > 7 && !foreground {
			f.t.Fatalf("kubectl: unknown command: %s", cmd)
		}
		return f.delete(args[1], args[2], foreground)
	case cmd == "get roles.v1.rbac.authorization.k8s.io,rolebindings.v1.rbac.authorization.k8s.io --namespace "+OutsideNamespace+" --field-selector metadata.name="+ComponentsRBAC+" -o json":
		var items []any
		for _, e := range f.outside {
			if !e.ClusterScoped {
				items = append(items, f.whole(e))
			}
		}
		return list(items)
	case cmd == "get clusterroles.v1.rbac.authorization.k8s.io,clusterrolebindings.v1.rbac.authorization.k8s.io --field-selector metadata.name="+NodesRBAC+" -o json":
		var items []any
		for _, e := range f.outside {
			if e.ClusterScoped {
				items = append(items, f.whole(e))
			}
		}
		return list(items)
	case len(args) == 5 && args[0] == "delete" && args[2] == NodesRBAC && args[3] == "--ignore-not-found" && args[4] == "--wait=false":
		kind, ok := map[string]string{"clusterroles.v1.rbac.authorization.k8s.io": "ClusterRole", "clusterrolebindings.v1.rbac.authorization.k8s.io": "ClusterRoleBinding"}[args[1]]
		if !ok {
			f.t.Fatalf("kubectl: a delete of %s %s", args[1], NodesRBAC)
		}
		f.mutations = append(f.mutations, "delete /"+kind+"/"+NodesRBAC)
		if f.refuseDelete["/"+kind] {
			return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (Forbidden): admission webhook denied the request"}
		}
		var keep []obj
		for _, e := range f.outside {
			switch {
			case e.Kind != kind:
				keep = append(keep, e)
			case len(e.Finalizers) > 0:
				e.Terminating = true
				keep = append(keep, e)
			}
		}
		f.outside = keep
		return nil, nil
	case len(args) == 7 && args[0] == "delete" && args[2] == ComponentsRBAC && args[3] == "--namespace" && args[4] == OutsideNamespace && args[5] == "--ignore-not-found" && args[6] == "--wait=false":
		kind, ok := map[string]string{"roles.v1.rbac.authorization.k8s.io": "Role", "rolebindings.v1.rbac.authorization.k8s.io": "RoleBinding"}[args[1]]
		if !ok {
			f.t.Fatalf("kubectl: a delete in %s of %s", OutsideNamespace, args[1])
		}
		f.mutations = append(f.mutations, "delete "+OutsideNamespace+"/"+kind+"/"+ComponentsRBAC)
		if f.refuseDelete[OutsideNamespace+"/"+kind] {
			return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (Forbidden): admission webhook denied the request"}
		}
		var keep []obj
		for _, e := range f.outside {
			switch {
			case e.Kind != kind:
				keep = append(keep, e)
			case len(e.Finalizers) > 0:
				e.Terminating = true
				keep = append(keep, e)
			}
		}
		f.outside = keep
		return nil, nil
	case cmd == "get clusterroles.v1.rbac.authorization.k8s.io,clusterrolebindings.v1.rbac.authorization.k8s.io --field-selector metadata.name="+ManageRBAC+" -o json":
		var items []any
		for _, e := range f.clusterObjs {
			if e.InNamespace == "" {
				items = append(items, f.whole(e))
			}
		}
		return list(items)
	case cmd == "get roles.v1.rbac.authorization.k8s.io,rolebindings.v1.rbac.authorization.k8s.io --namespace "+OutsideNamespace+" --field-selector metadata.name="+ManageRBAC+" -o json":
		var items []any
		for _, e := range f.clusterObjs {
			if e.InNamespace == OutsideNamespace {
				items = append(items, f.whole(e))
			}
		}
		return list(items)
	case len(args) == 7 && args[0] == "delete" && args[2] == ManageRBAC && args[3] == "--namespace" && args[4] == OutsideNamespace && args[5] == "--ignore-not-found" && args[6] == "--wait=false":
		kind, ok := map[string]string{"roles.v1.rbac.authorization.k8s.io": "Role", "rolebindings.v1.rbac.authorization.k8s.io": "RoleBinding"}[args[1]]
		if !ok {
			f.t.Fatalf("kubectl: a delete in %s of %s %s", OutsideNamespace, args[1], args[2])
		}
		f.mutations = append(f.mutations, "delete "+OutsideNamespace+"/"+kind+"/"+ManageRBAC)
		if f.refuseDelete["manage/"+OutsideNamespace+"/"+kind] {
			return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (Forbidden): admission webhook denied the request"}
		}
		var keep []obj
		for _, e := range f.clusterObjs {
			switch {
			case e.Kind != kind || e.InNamespace != OutsideNamespace:
				keep = append(keep, e)
			case len(e.Finalizers) > 0:
				e.Terminating = true
				keep = append(keep, e)
			}
		}
		f.clusterObjs = keep
		return nil, nil
	case len(args) == 5 && args[0] == "delete" && args[2] == ManageRBAC && args[3] == "--ignore-not-found" && args[4] == "--wait=false":
		kind, ok := map[string]string{"clusterroles.v1.rbac.authorization.k8s.io": "ClusterRole", "clusterrolebindings.v1.rbac.authorization.k8s.io": "ClusterRoleBinding"}[args[1]]
		if !ok {
			f.t.Fatalf("kubectl: a delete of %s %s outside every namespace", args[1], args[2])
		}
		f.mutations = append(f.mutations, "delete "+kind+"/"+ManageRBAC)
		if f.refuseDelete["cluster/"+kind] {
			return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (Forbidden): admission webhook denied the request"}
		}
		var keep []obj
		for _, e := range f.clusterObjs {
			switch {
			case e.Kind != kind:
				keep = append(keep, e)
			case len(e.Finalizers) > 0:
				e.Terminating = true
				keep = append(keep, e)
			}
		}
		f.clusterObjs = keep
		return nil, nil
	case cmd == "get configmaps.v1. "+RecordConfigMap+inNamespace+" --ignore-not-found -o json":
		e := f.find("v1", "ConfigMap", RecordConfigMap)
		if e == nil {
			return nil, nil
		}
		o := f.whole(*e)
		o["data"] = map[string]string{recordKey: f.record}
		return json.MarshalIndent(o, "", "    ")
	}
	f.t.Fatalf("kubectl: unknown command: %s", cmd)
	return nil, nil
}

// apply creates the objects of a manifest, from a file or, for "-", from
// the input, and what Kubernetes and Talos make for them. Without force an
// object whose fields another manager wrote is refused and left as it was;
// the others of the manifest are applied all the same, as kubectl does it.
func (f *fakeCluster) apply(file string, stdin []byte, force bool) ([]byte, error) {
	content := stdin
	if file != "-" {
		var err error
		if content, err = os.ReadFile(file); err != nil {
			f.t.Fatalf("apply: %v", err)
		}
	} else if len(stdin) == 0 {
		f.t.Fatal("apply from the input, and the input is empty")
	}
	if f.nsTerminating {
		return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "namespace " + Namespace + " is being terminated"}
	}
	var conflicts []string
	dec := yaml.NewDecoder(bytes.NewReader(content))
	for {
		var raw map[string]any
		if err := dec.Decode(&raw); err != nil {
			break
		}
		if raw == nil {
			continue
		}
		// Through JSON: the API server holds what it was sent as JSON does.
		var doc map[string]any
		if b, err := json.Marshal(raw); err != nil || json.Unmarshal(b, &doc) != nil {
			f.t.Fatalf("apply: a document that is not an object")
		}
		var d struct {
			APIVersion string `json:"apiVersion"`
			Kind       string `json:"kind"`
			Metadata   struct {
				Name      string            `json:"name"`
				Namespace string            `json:"namespace"`
				Labels    map[string]string `json:"labels"`
			} `json:"metadata"`
			Data map[string]string `json:"data"`
			Spec struct {
				Template struct {
					Metadata struct {
						Labels map[string]string `json:"labels"`
					} `json:"metadata"`
				} `json:"template"`
			} `json:"spec"`
			Rules []struct {
				Resources     []string `json:"resources"`
				ResourceNames []string `json:"resourceNames"`
				Verbs         []string `json:"verbs"`
			} `json:"rules"`
		}
		b, _ := json.Marshal(doc)
		if err := json.Unmarshal(b, &d); err != nil {
			f.t.Fatalf("apply: %v", err)
		}
		f.seen = append(f.seen, content)
		key := d.Kind + "/" + d.Metadata.Name
		if f.beforeStore != nil {
			f.beforeStore(key, doc)
		}
		if other, ok := f.otherManager[key]; ok {
			if !force {
				conflicts = append(conflicts, fmt.Sprintf("Apply failed with 1 conflict: conflict with %q: %s", other, key))
				continue
			}
			delete(f.otherManager, key)
		}
		f.mutations = append(f.mutations, "apply "+key)
		if d.Kind == "Namespace" {
			if d.Metadata.Name != Namespace {
				f.t.Fatalf("apply creates the namespace %s", d.Metadata.Name)
			}
			if !f.nsExists {
				f.add(obj{APIVersion: "v1", Kind: "ConfigMap", Name: "kube-root-ca.crt"})
				f.add(obj{APIVersion: "v1", Kind: "ServiceAccount", Name: "default"})
			}
			f.nsExists, f.nsLabeled = true, d.Metadata.Labels[LabelPartOf] == PartOf
			continue
		}
		if (d.Kind == "ClusterRole" || d.Kind == "ClusterRoleBinding") && d.Metadata.Namespace == "" && d.Metadata.Name == NodesRBAC {
			body := map[string]any{}
			for k, v := range doc {
				if k != "apiVersion" && k != "kind" && k != "metadata" {
					body[k] = v
				}
			}
			labels := map[string]string{}
			for k, v := range d.Metadata.Labels {
				if k != LabelPartOf {
					labels[k] = v
				}
			}
			e := obj{APIVersion: d.APIVersion, Kind: d.Kind, Name: d.Metadata.Name, PartOf: d.Metadata.Labels[LabelPartOf], Labels: labels, Body: body, ClusterScoped: true}
			replaced := false
			for i, x := range f.outside {
				if x.Kind == e.Kind {
					for k, v := range x.Labels {
						if _, ok := e.Labels[k]; !ok {
							e.Labels[k] = v
						}
					}
					for k, v := range x.Body {
						if _, ok := e.Body[k]; !ok {
							e.Body[k] = v
						}
					}
					e.Finalizers, e.Terminating = x.Finalizers, x.Terminating
					f.outside[i], replaced = e, true
				}
			}
			if !replaced {
				f.outside = append(f.outside, e)
			}
			continue
		}
		if d.Kind == "ClusterRole" || d.Kind == "ClusterRoleBinding" {
			if d.Metadata.Namespace != "" || d.Metadata.Name != ManageRBAC {
				f.t.Fatalf("apply puts %s/%s into %q", d.Kind, d.Metadata.Name, d.Metadata.Namespace)
			}
			body := map[string]any{}
			for k, v := range doc {
				if k != "apiVersion" && k != "kind" && k != "metadata" {
					body[k] = v
				}
			}
			labels := map[string]string{}
			for k, v := range d.Metadata.Labels {
				if k != LabelPartOf {
					labels[k] = v
				}
			}
			e := obj{APIVersion: d.APIVersion, Kind: d.Kind, Name: d.Metadata.Name, PartOf: d.Metadata.Labels[LabelPartOf], Labels: labels, Body: body, ClusterScoped: true}
			replaced := false
			for i, x := range f.clusterObjs {
				if x.Kind == e.Kind {
					// A forced apply sets the labels and fields it names and
					// keeps the rest.
					for k, v := range x.Labels {
						if _, ok := e.Labels[k]; !ok {
							e.Labels[k] = v
						}
					}
					for k, v := range x.Body {
						if _, ok := e.Body[k]; !ok {
							e.Body[k] = v
						}
					}
					e.Finalizers, e.Terminating = x.Finalizers, x.Terminating
					f.clusterObjs[i], replaced = e, true
				}
			}
			if !replaced {
				f.clusterObjs = append(f.clusterObjs, e)
			}
			continue
		}
		if d.Metadata.Namespace == OutsideNamespace && d.Metadata.Name == ManageRBAC && (d.Kind == "Role" || d.Kind == "RoleBinding") {
			body := map[string]any{}
			for k, v := range doc {
				if k != "apiVersion" && k != "kind" && k != "metadata" {
					body[k] = v
				}
			}
			labels := map[string]string{}
			for k, v := range d.Metadata.Labels {
				if k != LabelPartOf {
					labels[k] = v
				}
			}
			e := obj{APIVersion: d.APIVersion, Kind: d.Kind, Name: d.Metadata.Name, PartOf: d.Metadata.Labels[LabelPartOf], Labels: labels, Body: body, InNamespace: OutsideNamespace}
			replaced := false
			for i, x := range f.clusterObjs {
				if x.Kind == e.Kind && x.InNamespace == OutsideNamespace {
					for k, v := range x.Labels {
						if _, ok := e.Labels[k]; !ok {
							e.Labels[k] = v
						}
					}
					for k, v := range x.Body {
						if _, ok := e.Body[k]; !ok {
							e.Body[k] = v
						}
					}
					e.Finalizers, e.Terminating = x.Finalizers, x.Terminating
					f.clusterObjs[i], replaced = e, true
				}
			}
			if !replaced {
				f.clusterObjs = append(f.clusterObjs, e)
			}
			continue
		}
		if d.Metadata.Namespace == OutsideNamespace {
			if (d.Kind != "Role" && d.Kind != "RoleBinding") || d.Metadata.Name != ComponentsRBAC {
				f.t.Fatalf("apply puts %s/%s into %s", d.Kind, d.Metadata.Name, OutsideNamespace)
			}
			body := map[string]any{}
			for k, v := range doc {
				if k != "apiVersion" && k != "kind" && k != "metadata" {
					body[k] = v
				}
			}
			labels := map[string]string{}
			for k, v := range d.Metadata.Labels {
				if k != LabelPartOf {
					labels[k] = v
				}
			}
			e := obj{APIVersion: d.APIVersion, Kind: d.Kind, Name: d.Metadata.Name, PartOf: d.Metadata.Labels[LabelPartOf], Labels: labels, Body: body, InNamespace: OutsideNamespace}
			replaced := false
			for i, x := range f.outside {
				if x.Kind == e.Kind {
					// A forced apply sets the labels and fields it names and
					// keeps the rest.
					for k, v := range x.Labels {
						if _, ok := e.Labels[k]; !ok {
							e.Labels[k] = v
						}
					}
					for k, v := range x.Body {
						if _, ok := e.Body[k]; !ok {
							e.Body[k] = v
						}
					}
					e.Finalizers, e.Terminating = x.Finalizers, x.Terminating
					f.outside[i], replaced = e, true
				}
			}
			if !replaced {
				f.outside = append(f.outside, e)
			}
			continue
		}
		if d.Metadata.Namespace != Namespace || !f.nsExists {
			f.t.Fatalf("apply puts %s/%s into the namespace %q", d.Kind, d.Metadata.Name, d.Metadata.Namespace)
		}
		if d.Kind == "Secret" && len(d.Data) > 0 {
			f.t.Fatalf("apply writes content into the Secret %s", d.Metadata.Name)
		}
		body := map[string]any{}
		for k, v := range doc {
			if k != "apiVersion" && k != "kind" && k != "metadata" && !(d.Kind == "Secret" || (d.Kind == "ConfigMap" && d.Metadata.Name == RecordConfigMap)) {
				body[k] = v
			}
		}
		labels := map[string]string{}
		for k, v := range d.Metadata.Labels {
			if k != LabelPartOf {
				labels[k] = v
			}
		}
		f.applied(obj{APIVersion: d.APIVersion, Kind: d.Kind, Name: d.Metadata.Name, PartOf: d.Metadata.Labels[LabelPartOf], Labels: labels, Body: body})
		if d.Kind == "ConfigMap" && d.Metadata.Name == RecordConfigMap {
			f.record = d.Data[recordKey]
		}
		if d.Kind == "Role" {
			var rules []string
			var parsed []fakeRule
			for _, r := range d.Rules {
				rules = append(rules, fmt.Sprintf("%v%v: %v", r.Resources, r.ResourceNames, r.Verbs))
				parsed = append(parsed, fakeRule{r.Resources, r.ResourceNames, r.Verbs})
			}
			f.roleVerbs[d.Metadata.Name] = rules
			f.roleRules[d.Metadata.Name] = parsed
		}
		switch {
		case d.Kind == "Deployment":
			// Kubernetes makes a ReplicaSet and a pod, with the labels of
			// the pod template and the hash of it.
			rs, pod := podOf(d.Metadata.Name, d.Spec.Template.Metadata.Labels)
			f.applied(rs)
			f.applied(pod)
		case d.APIVersion == "talos.dev/v1alpha1":
			if !f.crd {
				return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: `no matches for kind "ServiceAccount" in version "talos.dev/v1alpha1"`}
			}
			// Talos answers with a Secret it owns through the object, and
			// puts no label on it.
			f.applied(obj{APIVersion: "v1", Kind: "Secret", Name: d.Metadata.Name, Owners: []string{"ServiceAccount/" + d.Metadata.Name}})
		}
	}
	if len(conflicts) > 0 {
		return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: strings.Join(conflicts, "\n")}
	}
	return nil, nil
}

// review answers a SubjectAccessReview about the agent's account, and
// nothing else, as kubectl prints the object the API server sent back.
func (f *fakeCluster) review(stdin []byte) ([]byte, error) {
	var r struct {
		Kind string `json:"kind"`
		Spec struct {
			User               string   `json:"user"`
			Groups             []string `json:"groups"`
			ResourceAttributes struct {
				Namespace, Verb, Group, Resource, Subresource string
			} `json:"resourceAttributes"`
		} `json:"spec"`
	}
	if err := json.Unmarshal(stdin, &r); err != nil || r.Kind != "SubjectAccessReview" {
		f.t.Fatalf("create: input that is not a SubjectAccessReview: %s", stdin)
	}
	q := r.Spec.ResourceAttributes
	wantGroups := []string{"system:serviceaccounts", "system:serviceaccounts:" + Namespace, "system:authenticated"}
	if r.Spec.User != "system:serviceaccount:"+Namespace+":"+AgentName || strings.Join(r.Spec.Groups, " ") != strings.Join(wantGroups, " ") {
		f.t.Fatalf("the review does not ask about the agent's account: %s", stdin)
	}
	sync := q.Namespace == OutsideNamespace && q.Group == "" && q.Resource == "secrets" && q.Verb == "create" && q.Subresource == ""
	drain := sync || q.Namespace == "" && ((q.Group == "" && q.Resource == "nodes" && q.Verb == "patch" && q.Subresource == "") ||
		(q.Group == "" && q.Resource == "pods" && q.Verb == "create" && q.Subresource == "eviction") ||
		(q.Group == "rbac.authorization.k8s.io" && q.Resource == "clusterrolebindings" && q.Verb == "create" && q.Subresource == ""))
	if !drain && q.Namespace != Namespace {
		f.t.Fatalf("the review does not ask about the agent's namespace: %s", stdin)
	}
	if !drain && map[string]string{"secrets": "", "leases": "coordination.k8s.io"}[q.Resource] != q.Group {
		f.t.Fatalf("the review asks about %q in the group %q", q.Resource, q.Group)
	}
	// Not a change: where it came among the changes is kept.
	f.reviewsAt = append(f.reviewsAt, len(f.mutations))
	if f.reviewForbidden {
		return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"),
			Stderr: `Error from server (Forbidden): subjectaccessreviews.authorization.k8s.io is forbidden: User "owner" cannot create resource "subjectaccessreviews"`}
	}
	var spec map[string]any
	var whole map[string]any
	_ = json.Unmarshal(stdin, &whole)
	spec, _ = whole["spec"].(map[string]any)
	// The manage mode's ClusterRole counts while its binding is there, and
	// its Role in kube-system (which lets the agent create Secrets there,
	// for the sync of the bootstrap manifests) while that binding is.
	// A role with no rule, or a binding with no subject (as manage-off.yaml
	// leaves them), grants nothing.
	cr, crb, role, rb := false, false, false, false
	for _, e := range f.clusterObjs {
		if fakeGrantsNothing(e) {
			continue
		}
		cr = cr || e.Kind == "ClusterRole"
		crb = crb || e.Kind == "ClusterRoleBinding"
		role = role || e.Kind == "Role" && e.InNamespace == OutsideNamespace
		rb = rb || e.Kind == "RoleBinding" && e.InNamespace == OutsideNamespace
	}
	allowed := f.agentMay(q.Verb, q.Resource)
	if sync {
		// alsoMayCreate["kube-system/secrets"] stands for a grant of
		// someone else's.
		allowed = (role && rb) || f.alsoMayCreate[OutsideNamespace+"/secrets"]
	} else if drain {
		// alsoMayCreate["nodes"], ["pods/eviction"] or
		// ["clusterrolebindings"] stands for a grant of someone else's.
		key := q.Resource
		if q.Subresource != "" {
			key += "/" + q.Subresource
		}
		allowed = (cr && crb) || f.alsoMayCreate[key]
	}
	var status any = map[string]any{"allowed": allowed}
	if f.reviewStatus != nil {
		status = f.reviewStatus
		if len(f.reviewStatus) == 0 {
			status = nil
		}
	}
	out := map[string]any{"apiVersion": "authorization.k8s.io/v1", "kind": "SubjectAccessReview", "metadata": map[string]any{}, "spec": spec}
	if status != nil {
		out["status"] = status
	}
	return json.MarshalIndent(out, "", "    ")
}

// fakeGrantsNothing: a role whose rules, or a binding whose subjects, are
// missing or an empty list, as RBAC reads them.
func fakeGrantsNothing(e obj) bool {
	field := "rules"
	if strings.HasSuffix(e.Kind, "Binding") {
		field = "subjects"
	}
	list, _ := e.Body[field].([]any)
	return len(list) == 0
}

// target finds the object a delete or a patch names. The model lets only a
// kind of the inventory and a name of its alphabet be named: anything else
// would be an object of the owner's, and fails the test.
func (f *fakeCluster) target(verb, resource, name string) (*obj, [2]string, bool) {
	kind, ok := fakeKinds[resource]
	if !ok || !fakeNameRE.MatchString(name) || len(name) > 253 {
		f.t.Errorf("%s of %q %q: not a kind and a name of the inventory", verb, resource, name)
		return nil, kind, false
	}
	return f.find(kind[0], kind[1], name), kind, true
}

// unfinalize is the one patch detach sends: a merge patch that replaces the
// list of finalizers of one object, and touches nothing else of it. The API
// server lets a finalizer be taken off at any time and refuses a new one on
// an object that is being deleted.
func (f *fakeCluster) unfinalize(resource, name, patch string) ([]byte, error) {
	e, kind, ok := f.target("patch", resource, name)
	if !ok {
		return nil, nil
	}
	var p map[string]map[string]*[]string
	if err := json.Unmarshal([]byte(patch), &p); err != nil || len(p) != 1 || len(p["metadata"]) != 1 {
		f.t.Fatalf("patch: touches something else than the finalizers: %s", patch)
	}
	keep, ok := p["metadata"]["finalizers"]
	if !ok {
		f.t.Fatalf("patch: touches something else than the finalizers: %s", patch)
	}
	if e == nil {
		return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (NotFound)"}
	}
	if !e.named() {
		f.t.Errorf("a finalizer was removed from %s/%s, which the inventory does not name", kind[1], name)
	}
	if !e.Terminating {
		f.t.Errorf("a finalizer was removed from %s/%s before its delete was asked for: whoever put it there can put it back", kind[1], name)
	}
	var now []string
	if keep != nil {
		now = *keep
	}
	for _, fin := range now {
		if e.Terminating && !contains(e.Finalizers, fin) {
			return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Forbidden: no new finalizers can be added if the object is being deleted"}
		}
	}
	for _, fin := range e.Finalizers {
		if (fin == "foregroundDeletion" || fin == "orphan") && !contains(now, fin) {
			f.t.Errorf("the finalizer %s of the garbage collector was removed from %s/%s", fin, kind[1], name)
		}
	}
	f.mutations = append(f.mutations, "unfinalize "+kind[1]+"/"+name)
	e.Finalizers = append([]string(nil), now...)
	f.settle()
	return nil, nil
}

// delete is "kubectl delete --wait=false": it asks the API server to delete
// one object and comes back. An object that something holds is then being
// deleted and still there.
func (f *fakeCluster) delete(resource, name string, foreground bool) ([]byte, error) {
	e, kind, ok := f.target("delete", resource, name)
	if !ok {
		return nil, nil
	}
	f.mutations = append(f.mutations, "delete "+kind[1]+"/"+name)
	if foreground {
		f.foreground = append(f.foreground, kind[1]+"/"+name)
	}
	if kind[1] == "Role" && name == AgentName {
		f.podsAtRoleDelete = 0
		for _, x := range f.entries {
			if x.Kind == "Pod" {
				f.podsAtRoleDelete++
			}
		}
	}
	if e == nil {
		return nil, nil // --ignore-not-found
	}
	if f.refuseDelete[kind[1]+"/"+name] {
		return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (Forbidden): admission webhook denied the request"}
	}
	e.Terminating = true
	// The delete says how dependents are dealt with, and the API server
	// sets or takes away the collector's finalizers accordingly.
	e.Finalizers = without(e.Finalizers, "foregroundDeletion", "orphan")
	if foreground && len(f.dependents(*e)) > 0 {
		e.Finalizers = append(e.Finalizers, "foregroundDeletion")
	}
	f.settle()
	if f.find(kind[0], kind[1], name) == nil && kind[1] == "ConfigMap" && name == RecordConfigMap {
		f.record = ""
	}
	return nil, nil
}

// deleteNamespace is the delete of the agent's namespace.
func (f *fakeCluster) deleteNamespace() ([]byte, error) {
	f.mutations = append(f.mutations, "delete Namespace/"+Namespace)
	// Kubernetes would delete whatever is in the namespace with it. Detach
	// must not lean on that: by the time it deletes the namespace, only
	// what Kubernetes puts into every namespace may be left in it.
	for _, e := range f.entries {
		if !(e.Kind == "ConfigMap" && e.Name == "kube-root-ca.crt") && !(e.Kind == "ServiceAccount" && e.Name == "default" && e.APIVersion == "v1") {
			f.t.Errorf("the namespace was deleted while it still held %q/%q", e.Kind, e.Name)
		}
	}
	if f.refuseDelete["Namespace/"+Namespace] {
		return nil, &ToolError{Bin: "kubectl", Err: errors.New("exit status 1"), Stderr: "Error from server (Forbidden): admission webhook denied the request"}
	}
	f.nsExists, f.nsLabeled, f.nsTerminating, f.entries, f.record = false, false, false, nil, ""
	return nil, nil
}

// sortedMutations returns the changes the tools made, sorted.
func (f *fakeCluster) sortedMutations() []string {
	out := append([]string(nil), f.mutations...)
	sort.Strings(out)
	return out
}

// neverSaw fails the test if anything given to a tool carried s.
func (f *fakeCluster) neverSaw(s string) {
	f.t.Helper()
	for _, b := range f.seen {
		if bytes.Contains(b, []byte(s)) {
			f.t.Errorf("a tool was given %q", s)
		}
	}
}

func (o obj) is(x Object) bool { return o.entry().is(x) }

func (o obj) object() Object { return o.entry().object() }

// fakeResource returns how kubectl is told the kind of an object, from the
// model's own table.
func fakeResource(t *testing.T, o Object) string {
	t.Helper()
	for res, k := range fakeKinds {
		if k[0] == o.APIVersion && k[1] == o.Kind {
			return res
		}
	}
	t.Fatalf("the model has no kind %s %s", o.APIVersion, o.Kind)
	return ""
}

// pass lets the model's clock run on by n listings.
func (f *fakeCluster) pass(n int) {
	for i := 0; i < n; i++ {
		f.tick++
		f.settle()
	}
}

func fakeMustCompile(s string) *regexp.Regexp { return regexp.MustCompile(s) }
