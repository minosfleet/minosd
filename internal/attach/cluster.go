package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"sort"
	"strings"

	"github.com/minosfleet/minosd/internal/link/clusterca"
)

// What this file reads from a cluster, with the owner's files. Nothing here
// changes anything, and nothing here asks kubectl to print what a Secret
// holds: of a Secret the metadata is read, and how many keys it has. Every
// other object of the agent's namespace is read whole, as JSON (kube.go
// says how an answer is read, and why none is trusted). The machine
// configuration is asked for in one place, readFeature, which keeps the
// feature and nothing else of it.

// Node is one machine of the cluster.
type Node struct {
	Name         string
	Address      string // the address talosctl is given
	ControlPlane bool
	Talos        string // the version the node reports, "v1.14.5"
}

// AccessState is the state of "Talos API access from Kubernetes" on one
// control plane machine, as Talos reports it.
type AccessState struct {
	Node       string
	Enabled    bool
	Roles      []string
	Namespaces []string
}

func (s AccessState) String() string {
	if !s.Enabled {
		return "off"
	}
	return fmt.Sprintf("on, roles %q, namespaces %q", s.Roles, s.Namespaces)
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// sameSet reports whether two lists name the same values. Talos appends a
// patch to a list without looking for repeats, so a value may be there
// twice; it grants nothing more.
func sameSet(a, b []string) bool {
	in := func(list []string) map[string]bool {
		m := map[string]bool{}
		for _, v := range list {
			m[v] = true
		}
		return m
	}
	x, y := in(a), in(b)
	if len(x) != len(y) {
		return false
	}
	for v := range x {
		if !y[v] {
			return false
		}
	}
	return true
}

// Facts is what attach and detach need to know about a cluster before they
// decide anything.
type Facts struct {
	Nodes  []Node
	Line   Line          // the line of the control plane machines
	Access []AccessState // one per control plane machine, in the order of Nodes
	// Features is the form in which each control plane machine's
	// configuration holds the feature, in the same order. Attach fills it
	// (readFeatures); reading the line alone does not.
	Features []Feature
}

// controlPlaneNodes returns the control plane machines, in the order of
// Access and Features.
func (f *Facts) controlPlaneNodes() []Node {
	var out []Node
	for _, n := range f.Nodes {
		if n.ControlPlane {
			out = append(out, n)
		}
	}
	return out
}

// readFeature asks one machine for its configuration and returns the form
// in which it holds the feature. This is the one place where a machine
// configuration, with the keys in it, passes through this process: it is
// parsed, the feature is taken out, and the rest is dropped. Nothing of it
// is put into an error, and what talosctl says when it fails is not passed
// on either.
func (a *Access) readFeature(ctx context.Context, node string) (Feature, error) {
	out, err := a.talosctl(ctx, []string{node}, "get", "machineconfig", "v1alpha1", "-o", "json")
	if err != nil {
		var te *ToolError
		if errors.As(err, &te) {
			te.Stderr = "(its message is not shown: the command handles the machine configuration; run it yourself to see it)"
		}
		return Feature{}, err
	}
	return featureFromAnswer(out, node)
}

// readFeatures fills in the form of the feature on every control plane
// machine. It refuses a machine whose configuration and whose report do
// not agree: then this version does not understand what it read.
func (a *Access) readFeatures(ctx context.Context, f *Facts) error {
	f.Features = nil
	for i, n := range f.controlPlaneNodes() {
		ft, err := a.readFeature(ctx, n.Address)
		if err != nil {
			return fmt.Errorf("control plane machine %s (%s): %w", n.Address, n.Name, err)
		}
		if ft.on() != f.Access[i].Enabled {
			return fmt.Errorf("control plane machine %s (%s): its configuration holds the feature as %s, and Talos reports it %s: the two do not agree, and nothing is decided on that", n.Address, n.Name, ft, f.Access[i])
		}
		f.Features = append(f.Features, ft)
	}
	return nil
}

// controlPlanes returns the addresses of the control plane machines.
func (f *Facts) controlPlanes() []string {
	var out []string
	for _, n := range f.Nodes {
		if n.ControlPlane {
			out = append(out, n.Address)
		}
	}
	return out
}

var addressRE = regexp.MustCompile(`^[0-9A-Fa-f:.]{2,45}$`)

// resource is one answer of "talosctl get ... -o json": the node that
// answered and the fields of the spec this package reads.
type resource struct {
	Node string `json:"node"`
	Spec struct {
		Version                     string   `json:"version"`
		Nodename                    string   `json:"nodename"`
		Enabled                     bool     `json:"enabled"`
		AllowedAPIRoles             []string `json:"allowedAPIRoles"`
		AllowedKubernetesNamespaces []string `json:"allowedKubernetesNamespaces"`
	} `json:"spec"`
}

func decodeResources(out []byte) ([]resource, error) {
	var rs []resource
	dec := json.NewDecoder(bytes.NewReader(out))
	for {
		var r resource
		if err := dec.Decode(&r); err == io.EOF {
			return rs, nil
		} else if err != nil {
			return nil, errors.New("what talosctl printed cannot be read")
		}
		rs = append(rs, r)
	}
}

// readNodes lists the nodes of the cluster from Kubernetes. Every control
// plane machine must have an address of its own. With everyNode the same is
// asked of every other node; without it a node that has none is kept
// without an address, and is never asked anything.
func (a *Access) readNodes(ctx context.Context, everyNode bool) (*Facts, error) {
	out, err := a.kubectl(ctx, nil, "get", "nodes", "-o", "json")
	if err != nil {
		return nil, err
	}
	var list struct {
		Items []struct {
			Metadata struct {
				Name   string            `json:"name"`
				Labels map[string]string `json:"labels"`
			} `json:"metadata"`
			Status struct {
				Addresses []struct {
					Type    string `json:"type"`
					Address string `json:"address"`
				} `json:"addresses"`
			} `json:"status"`
		} `json:"items"`
	}
	if err := json.Unmarshal(out, &list); err != nil {
		return nil, errors.New("the list of nodes kubectl printed cannot be read")
	}
	f := &Facts{}
	seenAddress := map[string]Node{}
	for _, it := range list.Items {
		n := Node{Name: it.Metadata.Name}
		// The name of a node is printed, written into the record and compared
		// with what the machine calls itself: it has to be a name.
		if !nodeNameRE.MatchString(n.Name) {
			return nil, fmt.Errorf("the cluster has a node whose name is not a name of a node (%s)", show(n.Name))
		}
		_, n.ControlPlane = it.Metadata.Labels["node-role.kubernetes.io/control-plane"]
		for _, ad := range it.Status.Addresses {
			if ad.Type == "InternalIP" && n.Address == "" {
				n.Address = ad.Address
			}
		}
		if !addressRE.MatchString(n.Address) {
			if everyNode || n.ControlPlane {
				return nil, fmt.Errorf("node %s has no internal address that could be used to reach its Talos API", n.Name)
			}
			n.Address = ""
		}
		if n.Address != "" {
			// The Node of a machine that was installed again under another
			// name stays until someone deletes it. Detach asks only control
			// plane machines, so two of these are needed to stop it.
			other, twice := seenAddress[n.Address]
			if twice && (everyNode || (n.ControlPlane && other.ControlPlane)) {
				return nil, fmt.Errorf("two nodes have the address %s: %s and %s. If one of them is the Node object of a machine that is gone, delete that object (kubectl delete node NAME) and run this again", n.Address, other.Name, n.Name)
			}
			if !twice || n.ControlPlane {
				seenAddress[n.Address] = n
			}
		}
		f.Nodes = append(f.Nodes, n)
	}
	if len(f.Nodes) == 0 {
		return nil, errors.New("the cluster has no nodes")
	}
	sort.Slice(f.Nodes, func(i, j int) bool { return f.Nodes[i].Name < f.Nodes[j].Name })
	if len(f.controlPlanes()) == 0 {
		return nil, errors.New("no node carries the label node-role.kubernetes.io/control-plane: the control plane machines cannot be told from the others")
	}
	return f, nil
}

// wrongCluster is the refusal when the machine a talosconfig reaches is not
// the node the kubeconfig's cluster has at that address.
func wrongCluster(n Node, calls string) error {
	return fmt.Errorf("the talosconfig and the kubeconfig do not name the same cluster: the machine that answers at %s calls itself node %q, and the cluster of the kubeconfig has node %q at that address. Nothing was changed",
		n.Address, calls, n.Name)
}

var clientVersionRE = regexp.MustCompile(`v[0-9]+\.[0-9]+\.[0-9]+[0-9A-Za-z.+-]*`)

// clientVersion asks the runner for the version of its Talos client: with
// NativeRunner, the Talos library built into minosctl.
func (a *Access) clientVersion(ctx context.Context) (string, error) {
	out, err := a.Runner.Run(ctx, a.talosctlBin(), []string{"version", "--client", "--short"}, nil)
	if err != nil {
		return "", err
	}
	return clientVersionRE.FindString(string(out)), nil
}

// readFacts reads, for attach, the nodes, their Talos versions and the
// state of the feature. It refuses a cluster it cannot place: a node
// without an address or without an answer, a version outside the supported
// lines, control plane machines on two lines, a Talos client older than
// the cluster's line, or a talosconfig that reaches other machines than the
// nodes of the kubeconfig's cluster.
func (a *Access) readFacts(ctx context.Context) (*Facts, error) {
	f, err := a.readNodes(ctx, true)
	if err != nil {
		return nil, err
	}
	byAddress := map[string]*Node{}
	var all []string
	for i := range f.Nodes {
		byAddress[f.Nodes[i].Address] = &f.Nodes[i]
		all = append(all, f.Nodes[i].Address)
	}
	cps := f.controlPlanes()

	// The Talos version of every node, from the node itself.
	out, err := a.talosctl(ctx, all, "get", "version", "-o", "json")
	if err != nil {
		return nil, err
	}
	versions, err := decodeResources(out)
	if err != nil {
		return nil, err
	}
	for _, r := range versions {
		n := byAddress[r.Node]
		if n == nil || n.Talos != "" {
			return nil, fmt.Errorf("talosctl answered for %q, which is not one node of this cluster, or answered twice", r.Node)
		}
		n.Talos = r.Spec.Version
	}
	for _, n := range f.Nodes {
		if n.Talos == "" {
			return nil, fmt.Errorf("node %s (%s) did not report its Talos version", n.Name, n.Address)
		}
		line, err := LineOf(n.Talos)
		if err != nil {
			return nil, fmt.Errorf("node %s (%s): %w", n.Name, n.Address, err)
		}
		if n.ControlPlane {
			if f.Line != "" && f.Line != line {
				return nil, fmt.Errorf("the control plane machines are on two Talos lines (%s and %s): finish the upgrade first", f.Line, line)
			}
			f.Line = line
		}
	}

	// The configuration is patched on the owner's machine, with the Talos
	// client's own knowledge of the documents: it must know the cluster's
	// line, so it is of that line or newer. What it would change besides
	// the feature is refused before anything is sent (NativeRunner).
	client, err := a.clientVersion(ctx)
	if err != nil {
		return nil, err
	}
	// The client's version is compared as a version: it need not be of a
	// supported line, and a newer one than every supported line passes.
	switch clientMinor := minorOf(client); {
	case clientMinor == "":
		return nil, fmt.Errorf("the version of the Talos client (%q) cannot be read as a Talos version such as v1.14.5, so it cannot be told whether it knows Talos %s: use a minosctl that says the version of its Talos library (minosctl version says it)", client, f.Line)
	case !minorAtLeast(clientMinor, string(f.Line)):
		return nil, fmt.Errorf("the Talos client library of this minosctl is version %s, older than Talos %s of the cluster's control plane: use a minosctl whose Talos library is of that line or newer (minosctl version says it)", client, f.Line)
	}

	// The two files are given separately, and nothing in them says that
	// they are of one cluster. Each control plane machine is asked for the
	// name under which it is a node: it must be the node Kubernetes has at
	// that address.
	out, err = a.talosctl(ctx, cps, "get", "nodename", "-o", "json")
	if err != nil {
		return nil, err
	}
	names, err := decodeResources(out)
	if err != nil {
		return nil, err
	}
	named := map[string]bool{}
	for _, r := range names {
		n := byAddress[r.Node]
		if n == nil || !n.ControlPlane || named[r.Node] {
			return nil, fmt.Errorf("talosctl answered for %q, which is not a control plane machine of this cluster, or answered twice", r.Node)
		}
		if r.Spec.Nodename == "" || r.Spec.Nodename != n.Name {
			return nil, wrongCluster(*n, r.Spec.Nodename)
		}
		named[r.Node] = true
	}
	for _, cp := range cps {
		if !named[cp] {
			return nil, fmt.Errorf("control plane machine %s did not say under which name it is a node: it cannot be told that the talosconfig and the kubeconfig name the same cluster", cp)
		}
	}

	// The state of the feature on every control plane machine.
	out, err = a.talosctl(ctx, cps, "get", "kubernetesaccessconfig", "-o", "json")
	if err != nil {
		return nil, err
	}
	states, err := decodeResources(out)
	if err != nil {
		return nil, err
	}
	seen := map[string]AccessState{}
	for _, r := range states {
		if n := byAddress[r.Node]; n == nil || !n.ControlPlane {
			return nil, fmt.Errorf("talosctl answered for %q, which is not a control plane machine of this cluster", r.Node)
		}
		if _, dup := seen[r.Node]; dup {
			return nil, fmt.Errorf("talosctl answered twice for %s", r.Node)
		}
		seen[r.Node] = AccessState{Node: r.Node, Enabled: r.Spec.Enabled, Roles: r.Spec.AllowedAPIRoles, Namespaces: r.Spec.AllowedKubernetesNamespaces}
	}
	for _, cp := range cps {
		s, ok := seen[cp]
		if !ok {
			return nil, fmt.Errorf("control plane machine %s did not report whether Talos API access from Kubernetes is on", cp)
		}
		f.Access = append(f.Access, s)
	}
	return f, nil
}

// machine is what detach reads from one control plane machine. Detach asks
// each machine on its own, and no other node: the feature lives on control
// plane machines only, and a machine that does not answer must not keep
// detach from the rest.
type machine struct {
	Node    Node
	Version string // as the machine reports it; empty when it did not
	// Line is the supported line of Version, or empty: then this version
	// was not checked against the machine's Talos.
	Line Line
	// Minor is the minor line of Version, supported or not ("1.15").
	Minor string
	// State is what Talos reports of the feature, and Feature the form in
	// which the configuration holds it; Known says whether both were read.
	State   AccessState
	Feature Feature
	Known   bool
	// Problem says what could not be read, when something could not.
	Problem string
}

// oneResource asks one machine for one resource; problem says why there is
// none.
func (a *Access) oneResource(ctx context.Context, address, what string, args ...string) (r *resource, problem string) {
	out, err := a.talosctl(ctx, []string{address}, args...)
	if err != nil {
		return nil, fmt.Sprintf("%s could not be read (%v)", what, err)
	}
	rs, err := decodeResources(out)
	if err != nil || len(rs) != 1 || rs[0].Node != address {
		return nil, what + " could not be read: talosctl did not answer with one result for this machine"
	}
	return &rs[0], ""
}

// nodeName is the name under which the machine at an address is a node, as
// it says itself.
func (a *Access) nodeName(ctx context.Context, address string) (name, problem string) {
	r, problem := a.oneResource(ctx, address, "the name under which it is a node", "get", "nodename", "-o", "json")
	if problem != "" {
		return "", problem
	}
	return r.Spec.Nodename, ""
}

// readMachine reads one control plane machine for detach. Only a machine
// that turns out to belong to another cluster is an error: then nothing at
// all may be done. What cannot be read is a Problem of that machine.
func (a *Access) readMachine(ctx context.Context, n Node) (machine, error) {
	m := machine{Node: n, State: AccessState{Node: n.Address}}
	one := func(what string, args ...string) (*resource, string) {
		return a.oneResource(ctx, n.Address, what, args...)
	}
	name, problem := a.nodeName(ctx, n.Address)
	if problem != "" {
		m.Problem = problem
		return m, nil
	}
	if name == "" || name != n.Name {
		return m, wrongCluster(n, name)
	}
	r, problem := one("its Talos version", "get", "version", "-o", "json")
	if problem != "" {
		m.Problem = problem
		return m, nil
	}
	m.Version = r.Spec.Version
	m.Line = lineForDetach(m.Version)
	m.Minor = minorOf(m.Version)
	if r, problem = one("the state of Talos API access from Kubernetes", "get", "kubernetesaccessconfig", "-o", "json"); problem != "" {
		m.Problem = problem
		return m, nil
	}
	m.State = AccessState{Node: n.Address, Enabled: r.Spec.Enabled, Roles: r.Spec.AllowedAPIRoles, Namespaces: r.Spec.AllowedKubernetesNamespaces}
	ft, err := a.readFeature(ctx, n.Address)
	if err != nil {
		m.Problem = fmt.Sprintf("the form of the feature in its configuration could not be read (%v)", err)
		return m, nil
	}
	m.Feature = ft
	m.Known = true
	return m, nil
}

// Owner is what an object says owns it: a kind and a name out of its
// metadata.ownerReferences. Whoever may update the object wrote it. It is
// never a reason to delete or to change anything.
type Owner struct {
	Kind string
	Name string
}

// Entry is one object found in the namespace: what it is, what it says owns
// it and what holds it back from being deleted. Of a Secret nothing else is
// read; of any other object, Body is what it holds.
type Entry struct {
	APIVersion string
	Kind       string
	// Namespace is empty for an object of attach's namespace and for an
	// object of a kind that belongs to no namespace (ClusterWide), and
	// OutsideNamespace for one of the objects attach creates there.
	Namespace string
	Name      string
	PartOf    string // value of the label app.kubernetes.io/part-of
	// Labels are the labels the object carries now. Whoever may update the
	// object wrote them: a label alone never makes an object attach's. It
	// is asked for in addition to a name.
	Labels map[string]string
	Owners []Owner
	// Terminating says that the object is being deleted and is still
	// there: it has a deletionTimestamp.
	Terminating bool
	// Finalizers are the names in metadata.finalizers. While one is there,
	// a delete of the object does not end.
	Finalizers []string
	// Annotations is the number of annotations the object carries.
	Annotations int
	// Body is every field of the object besides its kind, its metadata and
	// its status, as kubectl printed it. It is nil for a Secret: kubectl is
	// never asked to print one.
	Body map[string]json.RawMessage
}

func (e Entry) object() Object {
	ns := Namespace
	if e.Namespace != "" {
		ns = e.Namespace
	}
	if clusterScoped(e.APIVersion, e.Kind) {
		// A kind of no namespace: the entry's empty namespace is not
		// attach's.
		ns = ""
	}
	return Object{APIVersion: e.APIVersion, Kind: e.Kind, Namespace: ns, Name: e.Name}
}

// ref is how the entry is written in a listing. Outside the fixed kinds and
// the safe alphabet of names, a kind, a group or a name that is not plain
// is written in quotes, with its control characters as escapes.
func (e Entry) ref() string {
	if _, outside := outsideOf(e); outside {
		return e.object().ref()
	}
	if _, cluster := clusterWideOf(e); cluster {
		return e.object().ref()
	}
	if _, listed := resourceOf(e.APIVersion, e.Kind); listed && safeName(e.Name) {
		return e.object().ref()
	}
	kind := show(e.Kind)
	if g := groupOf(e.APIVersion); g != "" {
		kind += "." + show(g)
	}
	return kind + " " + Namespace + "/" + show(e.Name)
}

func (e Entry) is(o Object) bool {
	return e.APIVersion == o.APIVersion && e.Kind == o.Kind && e.Name == o.Name
}

// named reports whether the entry has the kind and the name of an object
// the inventory names: one of Objects, or the record. That alone does not
// make it attach's (Entry.attachs): of an object classify took for attach's
// it says that attach owns it outright, and not only follows it. An object
// that only carries the label of attach is not named.
func (e Entry) named() bool {
	if e.is(TheRecord) {
		return true
	}
	for _, o := range Objects {
		if e.is(o) {
			return true
		}
	}
	return false
}

// marked reports whether the entry carries the mark of attach: the label
// app.kubernetes.io/managed-by=minosctl, which attach puts on every object
// it creates.
func (e Entry) marked() bool { return e.Labels[LabelManagedBy] == ManagedBy }

// grantsNothing says whether e is a role with no rule and no aggregation, or
// a binding with no subject, as manage-off.yaml leaves the manage mode's
// objects: such an object gives no right to anyone. Any other kind, and a
// body that cannot be read, grants.
func (e Entry) grantsNothing() bool {
	if e.Body == nil {
		return false
	}
	empty := func(field string) bool {
		raw, ok := e.Body[field]
		if !ok {
			return true
		}
		var list []json.RawMessage
		if err := json.Unmarshal(raw, &list); err != nil {
			return false
		}
		return len(list) == 0
	}
	switch e.Kind {
	case "Role":
		return empty("rules")
	case "ClusterRole":
		if raw, ok := e.Body["aggregationRule"]; ok && string(raw) != "null" {
			return false
		}
		return empty("rules")
	case "RoleBinding", "ClusterRoleBinding":
		return empty("subjects")
	}
	return false
}

// takenBack says whether e is one of attach's objects of the manage mode
// that manage-off.yaml emptied: it carries attach's mark and grants
// nothing.
func (e Entry) takenBack() bool { return e.marked() && e.grantsNothing() }

// LabelPodTemplateHash is the label Kubernetes's Deployment controller puts
// on every ReplicaSet it makes for a Deployment and on that ReplicaSet's
// pods. Its value is the hash at the end of the ReplicaSet's name.
const LabelPodTemplateHash = "pod-template-hash"

// agentPodLabels are the labels attach's Deployment gives the agent's pods
// (agent.yaml, spec.template.metadata.labels). Kubernetes copies them to
// the ReplicaSet it makes for the Deployment and to every pod of it. A test
// fails when the manifest and this list differ.
var agentPodLabels = map[string]string{
	"app.kubernetes.io/name": AgentName,
	LabelPartOf:              PartOf,
}

// generatedAlphabet is what Kubernetes writes generated parts of a name
// in: the hash of a pod template, which is a 32-bit number written in
// decimal, at most ten digits, each mapped to one of these characters; and
// the five random characters at the end of a pod's name
// (k8s.io/apimachinery/pkg/util/rand).
const generatedAlphabet = "bcdfghjklmnpqrstvwxz2456789"

// The names Kubernetes generates for attach's Deployment: the ReplicaSet is
// "minosd-agent-<hash>", its pod "minosd-agent-<hash>-<5 characters>".
var (
	agentReplicaSetRE = regexp.MustCompile(`^` + regexp.QuoteMeta(AgentName) + `-([` + generatedAlphabet + `]{1,10})$`)
	agentPodRE        = regexp.MustCompile(`^` + regexp.QuoteMeta(AgentName) + `-([` + generatedAlphabet + `]{1,10})-[` + generatedAlphabet + `]{5}$`)
)

// agentsKind reports whether the entry is a ReplicaSet or a pod.
func (e Entry) agentsKind() bool {
	return (e.APIVersion == "apps/v1" && e.Kind == "ReplicaSet") || (e.APIVersion == "v1" && e.Kind == "Pod")
}

// agentsOwn reports whether the entry is a ReplicaSet or a pod that
// Kubernetes made for attach's Deployment (the two rows "minosd-agent-*" of
// the inventory's followers). All of this is asked:
//
//   - its name has the shape Kubernetes generates for that Deployment;
//   - it carries the labels attach's Deployment gives the agent's pods;
//   - its label pod-template-hash is the hash in its name.
//
// A name that begins with "minosd-agent-" is not enough: a hub installed as
// the release "minosd-agent-eu", a Job "minosd-agent-backup" and a pod
// "minosd-agent-debug" have such names and are the owner's.
//
// What such an object says of its owner is not asked: a pod whose
// ReplicaSet is gone, or was taken away from it, keeps its name and its
// labels and runs the agent all the same. The agent's own account cannot
// change them: its Roles give it no right on a pod or a ReplicaSet.
//
// What is left: a ReplicaSet or a pod that someone names and labels exactly
// like one of the agent's cannot be told from one, and is deleted.
func (e Entry) agentsOwn() bool {
	var re *regexp.Regexp
	switch {
	case e.APIVersion == "apps/v1" && e.Kind == "ReplicaSet":
		re = agentReplicaSetRE
	case e.APIVersion == "v1" && e.Kind == "Pod":
		re = agentPodRE
	default:
		return false
	}
	m := re.FindStringSubmatch(e.Name)
	if m == nil || e.Labels[LabelPodTemplateHash] != m[1] {
		return false
	}
	for label, value := range agentPodLabels {
		if e.Labels[label] != value {
			return false
		}
	}
	return true
}

// agentsNameOnly reports whether the entry is a ReplicaSet or a pod whose
// name begins like those of the agent's and that is not the agent's.
func (e Entry) agentsNameOnly() bool {
	return e.agentsKind() && strings.HasPrefix(e.Name, AgentName+"-") && !e.agentsOwn()
}

// agentWrites reports whether o is one of the three objects the agent's own
// account may update: its Secret for the hub, its Secret for the digest key
// and its Lease. The account writes their labels too, so a label on them
// proves nothing either way: it could take attach's mark off, and detach
// would then leave what attach created. They are attach's by kind and name
// alone. (On a cluster attached under the earlier Role the agent created
// the first and the last itself, with no label; this covers them as well.)
func agentWrites(o Object) bool {
	switch {
	case o.APIVersion == "v1" && o.Kind == "Secret":
		return o.Name == LinkSecret || o.Name == DigestKeySecret
	case o.APIVersion == "coordination.k8s.io/v1" && o.Kind == "Lease":
		return o.Name == AgentName
	}
	return false
}

// attachs reports whether the entry is the object o of the inventory, and
// attach's. The name and the kind are necessary and not enough: anyone may
// create an object under a name of the inventory once attach's own is gone.
//
//   - An object attach creates is attach's with attach's mark (marked).
//   - The exception is the three objects the agent's own account may
//     update (agentWrites): it writes their labels, so they are attach's by
//     kind and name alone.
//   - The Secret Talos makes for attach's Talos ServiceAccount carries no
//     label: Talos writes none. It is attach's while attach's own Talos
//     ServiceAccount, with attach's mark, is in the namespace
//     (talosAccount) and the Secret names a ServiceAccount of that name as
//     its owner, which is what Talos writes on it. Talos itself does not
//     use a Secret of that name that its ServiceAccount does not own.
func (e Entry) attachs(o Object, talosAccount bool) bool {
	if !e.is(o) {
		return false
	}
	switch o.By {
	case "attach":
		return e.marked() || agentWrites(o)
	case "Talos":
		if !talosAccount {
			return false
		}
		for _, owner := range e.Owners {
			if owner.Kind == "ServiceAccount" && owner.Name == o.Name {
				return true
			}
		}
	}
	return false
}

// talosAccountOf reports whether attach's Talos ServiceAccount, with
// attach's mark, is among the entries.
func talosAccountOf(entries []Entry) bool {
	for _, e := range entries {
		if e.APIVersion == "talos.dev/v1alpha1" && e.Kind == "ServiceAccount" && e.Name == TalosServiceAccount && e.marked() {
			return true
		}
	}
	return false
}

// notAttachsNote says, for a listing, why an object that looks like one of
// attach's is not taken for it; nothing for any other object. It is asked
// only of an object that was not taken for attach's.
func (e Entry) notAttachsNote() string {
	for _, o := range Objects {
		switch {
		case !e.is(o):
		case o.By == "Talos":
			return " (it has the name of the Secret Talos makes for attach, and attach's Talos ServiceAccount is not there with attach's mark, or this Secret does not name it as its owner: not taken for attach's)"
		default:
			return " (it has attach's name, not attach's mark, the label " + LabelManagedBy + "=" + ManagedBy + ": not taken for attach's)"
		}
	}
	switch {
	case e.agentsNameOnly():
		return " (its name begins with " + AgentName + "-; it does not have the name Kubernetes makes for attach's Deployment together with the labels of the agent's pods: not the agent's)"
	case e.PartOf == PartOf:
		return " (it carries the label " + LabelPartOf + "=" + PartOf + ", and the attach inventory does not name it)"
	}
	return ""
}

// everyNamespace reports whether the entry is one of the two objects
// Kubernetes puts into every namespace.
func (e Entry) everyNamespace() bool {
	return e.APIVersion == "v1" && ((e.Kind == "ConfigMap" && e.Name == "kube-root-ca.crt") || (e.Kind == "ServiceAccount" && e.Name == "default"))
}

// The two finalizers of Kubernetes's own garbage collector. The API server
// sets them when a delete asks for it, and the garbage collector takes them
// away when it is done. Detach never removes them.
var collectorFinalizers = map[string]bool{"foregroundDeletion": true, "orphan": true}

// heldBy splits the finalizers of the entry into those that hold the
// object until someone removes them, and those of the garbage collector.
func (e Entry) heldBy() (holding, collector []string) {
	for _, f := range e.Finalizers {
		if collectorFinalizers[f] {
			collector = append(collector, f)
		} else {
			holding = append(holding, f)
		}
	}
	return holding, collector
}

// namespaceState is what readNamespace found.
type namespaceState struct {
	Exists  bool
	Labeled bool // carries the label of attach
	// Terminating says that the namespace itself is being deleted.
	Terminating bool
	Entries     []Entry
}

// resourceNameRE is what the name of a kind looks like in the answer of
// "kubectl api-resources -o name": a plural, and a group after a dot. The
// API server lets a kind be registered under no other alphabet.
var resourceNameRE = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?$`)

// secretsResource is how kubectl is told the kind Secret.
const secretsResource = "secrets.v1."

// metaPath asks kubectl for the metadata of every object of a list, and
// oneMetaPath for that of one object. kubectl prints a mapping as JSON.
const (
	metaPath    = `jsonpath={range .items[*]}{.metadata}{end}`
	oneMetaPath = `jsonpath={.metadata}`
)

// readNamespaceItself reads the namespace object alone: whether it is in
// the cluster, whether it carries the label of attach, and whether it is
// being deleted. It lists nothing in it.
func (a *Access) readNamespaceItself(ctx context.Context) (*namespaceState, error) {
	out, err := a.kubectl(ctx, nil, "get", "namespaces.v1.", Namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, err
	}
	st := &namespaceState{}
	if len(bytes.TrimSpace(out)) == 0 {
		return st, nil
	}
	var ns struct {
		Kind     string     `json:"kind"`
		Metadata objectMeta `json:"metadata"`
	}
	if err := decodeOne(out, &ns); err != nil || ns.Kind != "Namespace" || ns.Metadata.Name != Namespace {
		return nil, errAnswer("the namespace " + Namespace)
	}
	st.Exists, st.Labeled, st.Terminating = true, ns.Metadata.Labels[LabelPartOf] == PartOf, ns.Metadata.DeletionTimestamp != nil
	return st, nil
}

// OtherCluster reports whether the cluster is another than the one the
// hub's record had an agent in (known, as the claim answered it; none when
// the hub does not know). The CA certificates are read where Kubernetes
// puts them for every pod. An error says that it cannot be told.
func (a *Access) OtherCluster(ctx context.Context, known []string) (bool, error) {
	was := clusterca.Said(known)
	if len(was) == 0 {
		return false, nil
	}
	out, err := a.kubectl(ctx, nil, "get", "configmaps.v1.", "kube-root-ca.crt", "--namespace", metaSystem, "--ignore-not-found", "-o", "json")
	if err != nil {
		return false, err
	}
	var cm struct {
		Data map[string]string `json:"data"`
	}
	if len(bytes.TrimSpace(out)) > 0 {
		if err := decodeOne(out, &cm); err != nil {
			return false, err
		}
	}
	is := clusterca.Digests([]byte(cm.Data["ca.crt"]))
	if len(is) == 0 {
		return false, fmt.Errorf("the ConfigMap %s/kube-root-ca.crt holds no CA certificate, or more than %d", metaSystem, clusterca.Max)
	}
	return clusterca.Other(was, is), nil
}

// metaSystem is the namespace every cluster has.
const metaSystem = "kube-system"

// readNamespace lists every object in the agent's namespace, of every kind
// the cluster can list. Events are left out: they are records, and go with
// the namespace.
//
// Every kind but Secret is asked for as JSON, whole. Of the Secrets only
// the metadata is asked for: what a Secret holds is never printed to this
// process.
func (a *Access) readNamespace(ctx context.Context) (*namespaceState, error) {
	about := "the namespace " + Namespace
	st, err := a.readNamespaceItself(ctx)
	if err != nil || !st.Exists {
		return st, err
	}

	// The names of the kinds. This answer is one name to a line; each is
	// checked against the alphabet of such a name before it is used, and no
	// object of the cluster has a say in it: only who may register a kind.
	out, err := a.kubectl(ctx, nil, "api-resources", "--verbs=list", "--namespaced=true", "-o", "name")
	if err != nil {
		return nil, err
	}
	var kinds []string
	for _, r := range strings.Fields(string(out)) {
		if !resourceNameRE.MatchString(r) {
			return nil, errAnswer("the kinds of objects of the cluster")
		}
		switch {
		case r == "events", r == "events.events.k8s.io":
		case strings.HasSuffix(r, ".metrics.k8s.io"): // measurements, not objects
		case r == "secrets": // asked for below, without their content
		default:
			kinds = append(kinds, r)
		}
	}
	if len(kinds) == 0 {
		return nil, errors.New("the cluster lists no kinds of objects")
	}
	out, err = a.kubectl(ctx, nil, "get", strings.Join(kinds, ","), "--namespace", Namespace, "-o", "json")
	if err != nil {
		return nil, err
	}
	if st.Entries, err = decodeList(out); err != nil {
		return nil, errAnswer(about)
	}
	for _, e := range st.Entries {
		if e.APIVersion == "v1" && e.Kind == "Secret" {
			return nil, errAnswer(about)
		}
	}
	out, err = a.kubectl(ctx, nil, "get", secretsResource, "--namespace", Namespace, "-o", metaPath)
	if err != nil {
		return nil, err
	}
	secrets, err := decodeMetas(out, "v1", "Secret")
	if err != nil {
		return nil, errAnswer("the Secrets of " + about)
	}
	st.Entries = append(st.Entries, secrets...)
	// The old Endpoints kind mirrors EndpointSlices and is listed with a
	// deprecation notice; either is reported, as found.
	sort.SliceStable(st.Entries, func(i, j int) bool {
		x, y := st.Entries[i], st.Entries[j]
		if x.Kind != y.Kind {
			return x.Kind < y.Kind
		}
		if x.APIVersion != y.APIVersion {
			return x.APIVersion < y.APIVersion
		}
		return x.Name < y.Name
	})
	return st, nil
}

// readObject reads one object of the fixed kinds as it is now: whether it
// is there, whether it is being deleted, and what holds it. Only its
// metadata is asked for.
func (a *Access) readObject(ctx context.Context, e Entry) (*Entry, error) {
	t, err := target(e)
	if err != nil {
		return nil, err
	}
	out, err := a.kubectl(ctx, nil, append(append([]string{"get"}, t...), "--ignore-not-found", "-o", oneMetaPath)...)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, nil
	}
	var m objectMeta
	if err := decodeOne(out, &m); err != nil || m.Name != e.Name {
		return nil, errAnswer(e.ref())
	}
	now, err := entryOf(e.APIVersion, e.Kind, m)
	if err != nil {
		return nil, errAnswer(e.ref())
	}
	return &now, nil
}

// agentKeeps are the objects of the inventory that the agent writes into:
// attach creates them empty, and what they hold afterwards is the agent's.
func agentKeeps() []Object {
	var out []Object
	for _, o := range Objects {
		if (o.Kind == "Secret" && (o.Name == LinkSecret || o.Name == DigestKeySecret)) || (o.Kind == "Lease" && o.Name == AgentName) {
			out = append(out, o)
		}
	}
	return out
}

// secretShape asks kubectl for the shape of a Secret and never for what it
// holds: one "x" for each key, an "i" when the Secret is marked immutable.
// NativeRunner reads the Secret, decodes its values into nothing and
// clears what the API sent (liveKube.secretShape). Nothing in the Secret
// can shape the answer: it is made of those two letters or it is refused.
const secretShape = `go-template={{range $k, $v := .data}}x{{end}}{{if .immutable}}i{{end}}`

var secretShapeRE = regexp.MustCompile(`^x*i?$`)

// holds says what an object the agent writes into carries besides what
// attach creates it with, in words: the number of keys of a Secret and
// whether it is marked immutable, that a Lease has a holder or anything
// else in its spec, and for either its finalizers, its owner references and
// its annotations, by their number. An object attach has just created
// carries none of these. e is the object as the namespace was listed.
func (a *Access) holds(ctx context.Context, e Entry) (string, error) {
	var parts []string
	switch e.Kind {
	case "Secret":
		t, err := target(e)
		if err != nil {
			return "", err
		}
		out, err := a.kubectl(ctx, nil, append(append([]string{"get"}, t...), "--ignore-not-found", "-o", secretShape)...)
		if err != nil {
			return "", err
		}
		shape := string(out)
		if !secretShapeRE.MatchString(shape) {
			return "", errAnswer(e.ref())
		}
		keys := strings.Count(shape, "x")
		switch keys {
		case 0:
		case 1:
			parts = append(parts, "it holds 1 key")
		default:
			parts = append(parts, fmt.Sprintf("it holds %d keys", keys))
		}
		if strings.HasSuffix(shape, "i") {
			parts = append(parts, "it is marked immutable")
		}
	case "Lease":
		var spec map[string]any
		if raw, ok := e.Body["spec"]; ok && json.Unmarshal(raw, &spec) != nil {
			return "", errAnswer(e.ref())
		}
		holder, _ := spec["holderIdentity"].(string)
		delete(spec, "holderIdentity")
		if holder != "" {
			parts = append(parts, "it has a holder")
		}
		if present(spec) {
			parts = append(parts, "its spec is not empty")
		}
		for k := range e.Body {
			if k != "spec" {
				return "", errAnswer(e.ref())
			}
		}
	default:
		return "", errAnswer(e.ref())
	}
	count := func(n int, one, many string) {
		switch {
		case n == 1:
			parts = append(parts, "it carries 1 "+one)
		case n > 1:
			parts = append(parts, fmt.Sprintf("it carries %d %s", n, many))
		}
	}
	count(len(e.Finalizers), "finalizer", "finalizers")
	count(len(e.Owners), "owner reference", "owner references")
	count(e.Annotations, "annotation", "annotations")
	return strings.Join(parts, ", "), nil
}

// agentMay asks the cluster's own authorizer whether the agent's service
// account may use a verb on a kind of object in its namespace. The question
// is a SubjectAccessReview: the API server answers it and stores nothing.
//
// Only a clean answer counts. "Yes" is allowed and not denied; "no" is not
// allowed. An answer that carries an evaluation error says that an
// authorizer could not decide: that is neither, and it is an error, as is
// an answer that says both or nothing.
func (a *Access) agentMay(ctx context.Context, verb, group, resource string) (bool, error) {
	return a.agentMayIn(ctx, Namespace, verb, group, resource, "")
}

// agentMayIn is agentMay for a namespace ("" for a request of no namespace,
// which only a ClusterRoleBinding can allow) and a subresource.
func (a *Access) agentMayIn(ctx context.Context, ns, verb, group, resource, subresource string) (bool, error) {
	attrs := map[string]string{"verb": verb, "group": group, "resource": resource}
	if ns != "" {
		attrs["namespace"] = ns
	}
	if subresource != "" {
		attrs["subresource"] = subresource
	}
	review, err := json.Marshal(map[string]any{
		"apiVersion": "authorization.k8s.io/v1", "kind": "SubjectAccessReview",
		"spec": map[string]any{
			"user":               "system:serviceaccount:" + Namespace + ":" + AgentName,
			"groups":             []string{"system:serviceaccounts", "system:serviceaccounts:" + Namespace, "system:authenticated"},
			"resourceAttributes": attrs,
		},
	})
	if err != nil {
		return false, errors.New("the question to the cluster cannot be written")
	}
	out, err := a.kubectl(ctx, review, "create", "-f", "-", "-o", "json")
	if err != nil {
		return false, err
	}
	var answer struct {
		Kind   string `json:"kind"`
		Status *struct {
			Allowed         *bool  `json:"allowed"`
			Denied          bool   `json:"denied"`
			EvaluationError string `json:"evaluationError"`
		} `json:"status"`
	}
	unclear := errors.New("the cluster did not answer the question with a clean yes or no")
	if err := decodeOne(out, &answer); err != nil || answer.Kind != "SubjectAccessReview" || answer.Status == nil || answer.Status.Allowed == nil {
		return false, unclear
	}
	switch s := answer.Status; {
	case s.EvaluationError != "":
		return false, errors.New("the cluster could not decide the question: its answer carries an evaluation error")
	case *s.Allowed && s.Denied:
		return false, unclear
	default:
		return *s.Allowed, nil
	}
}

// exists asks kubectl for one object by its name and reports whether it is
// there. kubectl answers with the name of the kind and of the object, or
// with nothing; any other answer is refused.
func (a *Access) exists(ctx context.Context, what string, args ...string) (bool, error) {
	out, err := a.kubectl(ctx, nil, append(append([]string{"get"}, args...), "--ignore-not-found", "-o", "name")...)
	if err != nil {
		return false, err
	}
	switch strings.TrimSpace(string(out)) {
	case "":
		return false, nil
	case what:
		return true, nil
	}
	return false, errAnswer(what)
}

const crdResource = "customresourcedefinitions.v1.apiextensions.k8s.io"

// crdExists reports whether Talos's kind for ServiceAccounts is there.
func (a *Access) crdExists(ctx context.Context) (bool, error) {
	return a.exists(ctx, "customresourcedefinition.apiextensions.k8s.io/"+RemainCRD, crdResource, RemainCRD)
}

// listed is the answer of "kubectl get ... -o json" for a kind that holds
// no secret: the names, and the few fields this package reads.
type listed struct {
	Kind  string `json:"kind"`
	Items []struct {
		Metadata struct {
			Name      string `json:"name"`
			Namespace string `json:"namespace"`
		} `json:"metadata"`
		Spec struct {
			ParentRef struct {
				Resource  string `json:"resource"`
				Namespace string `json:"namespace"`
				Name      string `json:"name"`
			} `json:"parentRef"`
		} `json:"spec"`
	} `json:"items"`
}

// otherTalosServiceAccounts lists, as namespace/name, every Talos
// ServiceAccount of the cluster that is not the agent's: a sign that
// something else uses the feature.
func (a *Access) otherTalosServiceAccounts(ctx context.Context) ([]string, error) {
	ok, err := a.crdExists(ctx)
	if err != nil || !ok {
		return nil, err
	}
	out, err := a.kubectl(ctx, nil, "get", "serviceaccounts.v1alpha1.talos.dev", "--all-namespaces", "-o", "json")
	if err != nil {
		return nil, err
	}
	var list listed
	if err := decodeOne(out, &list); err != nil || list.Kind != "List" {
		return nil, errAnswer("the Talos ServiceAccounts of the cluster")
	}
	var others []string
	for _, it := range list.Items {
		if it.Metadata.Namespace == Namespace && it.Metadata.Name == TalosServiceAccount {
			continue
		}
		others = append(others, show(it.Metadata.Namespace)+"/"+show(it.Metadata.Name))
	}
	sort.Strings(others)
	return others, nil
}

// RemainState says whether one of the things Talos leaves is in the cluster
// now.
type RemainState struct {
	What    string
	Present bool
}

// Places in the result of readRemains.
const (
	remainCRD = 0
	remainKey = 5
)

// readRemains looks for what Talos creates when the feature is on. The
// result has six entries, in the order of the inventory.
func (a *Access) readRemains(ctx context.Context) ([]RemainState, error) {
	var out []RemainState
	one := func(what, answer string, args ...string) error {
		there, err := a.exists(ctx, answer, args...)
		if err != nil {
			return err
		}
		out = append(out, RemainState{What: what, Present: there})
		return nil
	}
	if err := one("CustomResourceDefinition "+RemainCRD, "customresourcedefinition.apiextensions.k8s.io/"+RemainCRD, crdResource, RemainCRD); err != nil {
		return nil, err
	}
	if err := one("APIService "+RemainAPIService, "apiservice.apiregistration.k8s.io/"+RemainAPIService,
		"apiservices.v1.apiregistration.k8s.io", RemainAPIService); err != nil {
		return nil, err
	}
	if err := one("Service "+RemainServiceNS+"/"+RemainService, "service/"+RemainService,
		"services.v1.", RemainService, "--namespace", RemainServiceNS); err != nil {
		return nil, err
	}

	o, err := a.kubectl(ctx, nil, "get", "endpointslices.v1.discovery.k8s.io", "--namespace", RemainServiceNS,
		"--selector", "kubernetes.io/service-name="+RemainService, "-o", "json")
	if err != nil {
		return nil, err
	}
	var slices listed
	if err := decodeOne(o, &slices); err != nil || slices.Kind != "List" {
		return nil, errAnswer("the EndpointSlices of the Service " + RemainServiceNS + "/" + RemainService)
	}
	what := "EndpointSlices of the Service " + RemainServiceNS + "/" + RemainService
	if n := len(slices.Items); n > 0 && n <= 4 {
		var names []string
		for _, it := range slices.Items {
			names = append(names, show(it.Metadata.Name))
		}
		what += " (" + strings.Join(names, ", ") + ")"
	}
	out = append(out, RemainState{What: what, Present: len(slices.Items) > 0})

	address := false
	o, err = a.kubectl(ctx, nil, "get", "ipaddresses.v1.networking.k8s.io", "-o", "json")
	if err != nil {
		// A cluster without the IPAddress kind allocates addresses
		// without objects: there is nothing to stay.
		var te *ToolError
		if !errors.As(err, &te) || !strings.Contains(te.Stderr, "doesn't have a resource type") {
			return nil, err
		}
	} else {
		var addresses listed
		if err := decodeOne(o, &addresses); err != nil || addresses.Kind != "List" {
			return nil, errAnswer("the IPAddresses of the cluster")
		}
		for _, it := range addresses.Items {
			ref := it.Spec.ParentRef
			address = address || (ref.Resource == "services" && ref.Namespace == RemainServiceNS && ref.Name == RemainService)
		}
	}
	out = append(out, RemainState{What: "IPAddress of the Service " + RemainServiceNS + "/" + RemainService, Present: address})

	// Talos's own list of what it created: the names of the keys only.
	o, err = a.kubectl(ctx, nil, "get", "configmaps.v1.", RemainInventory, "--namespace", RemainInventoryNS, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, err
	}
	key := false
	if len(bytes.TrimSpace(o)) > 0 {
		var cm struct {
			Kind string                     `json:"kind"`
			Data map[string]json.RawMessage `json:"data"`
		}
		if err := decodeOne(o, &cm); err != nil || cm.Kind != "ConfigMap" {
			return nil, errAnswer("the ConfigMap " + RemainInventoryNS + "/" + RemainInventory)
		}
		_, key = cm.Data[RemainInventoryKey]
	}
	out = append(out, RemainState{What: "key " + RemainInventoryKey + " in ConfigMap " + RemainInventoryNS + "/" + RemainInventory, Present: key})
	return out, nil
}
