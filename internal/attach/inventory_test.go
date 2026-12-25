package attach

import (
	"bytes"
	"fmt"
	"os"
	"reflect"
	"slices"
	"sort"
	"strings"
	"testing"
)

// TestManifestsAreTheInventory: what attach applies is what the inventory
// says attach creates. An object added to a manifest and not to the
// inventory fails here, and so does the reverse.
func TestManifestsAreTheInventory(t *testing.T) {
	for _, line := range Lines {
		m, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range manifestObjects(t, m) {
			kind, _ := d["kind"].(string)
			apiVersion, _ := d["apiVersion"].(string)
			meta, _ := d["metadata"].(map[string]any)
			name, _ := meta["name"].(string)
			ns, _ := meta["namespace"].(string)
			o := Object{APIVersion: apiVersion, Kind: kind, Namespace: ns, Name: name}
			got = append(got, o.APIVersion+" "+o.ref())

			labels, _ := meta["labels"].(map[string]any)
			if labels[LabelPartOf] != PartOf || labels[LabelManagedBy] != ManagedBy {
				t.Errorf("%s: %s does not carry the labels of attach", line, o.ref())
			}
			outside := false
			for _, x := range Outside {
				outside = outside || (x.APIVersion == apiVersion && x.Kind == kind && x.Namespace == ns && x.Name == name)
			}
			if kind != "Namespace" && ns != Namespace && !outside {
				t.Errorf("%s: %s is outside the namespace %s and is not one of the objects the inventory names outside it", line, o.ref(), Namespace)
			}
			if annotations, ok := meta["annotations"]; ok {
				t.Errorf("%s: %s carries annotations: %v", line, o.ref(), annotations)
			}
			if _, ok := meta["finalizers"]; ok {
				t.Errorf("%s: %s carries finalizers", line, o.ref())
			}
			// The metadata says which object it is and carries the labels
			// of attach, and nothing else: an owner reference or a
			// finalizer in a manifest would hold the object in the
			// cluster, or hand it to another object, beyond what the
			// inventory says.
			for k := range meta {
				switch k {
				case "name", "labels":
				case "namespace":
					if kind == "Namespace" {
						t.Errorf("%s: the namespace is written with a namespace", line)
					}
				default:
					t.Errorf("%s: %s is written with metadata.%s", line, o.ref(), k)
				}
			}
			wantLabels := map[string]any{"app.kubernetes.io/name": AgentName, LabelPartOf: PartOf, LabelManagedBy: ManagedBy}
			if kind == "Namespace" {
				wantLabels = map[string]any{LabelPartOf: PartOf, LabelManagedBy: ManagedBy, "pod-security.kubernetes.io/enforce": "restricted"}
			}
			if !reflect.DeepEqual(labels, wantLabels) {
				t.Errorf("%s: %s carries the labels %v, want exactly %v", line, o.ref(), labels, wantLabels)
			}
			// Never created in a cluster, whatever the inventory says.
			switch kind {
			case "CustomResourceDefinition", "ValidatingWebhookConfiguration", "MutatingWebhookConfiguration",
				"ValidatingAdmissionPolicy", "ValidatingAdmissionPolicyBinding", "APIService":
				t.Errorf("%s: attach creates a %s", line, kind)
			case "ClusterRole", "ClusterRoleBinding":
				// Only the agent's right to list Nodes, of Outside
				// (TestRoleGrantsTheAgentsOwnOnly holds what it grants).
				if o.Name != NodesRBAC || o.Namespace != "" {
					t.Errorf("%s: attach creates the %s %s", line, kind, o.Name)
				}
			}
		}
		want := []string{TheNamespace.APIVersion + " " + TheNamespace.ref()}
		for _, o := range Objects {
			// The join token Secret is made by kubectl from the owner's
			// file, so that the token is in no file attach writes.
			// The manage mode's Role and RoleBinding are only in
			// manage.yaml (TestTheManageSwitch).
			if o.By == "attach" && o.Name != JoinTokenSecret && o.Name != ManageRBAC {
				want = append(want, o.APIVersion+" "+o.ref())
			}
		}
		for _, o := range Outside {
			want = append(want, o.APIVersion+" "+o.ref())
		}
		sort.Strings(got)
		sort.Strings(want)
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: the manifests create\n%s\nand the inventory says attach creates\n%s", line, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		steps := string(m.file(FileSteps))
		if !strings.Contains(steps, "create secret generic "+JoinTokenSecret+" --namespace "+Namespace) {
			t.Errorf("%s: the steps do not create the Secret %s", line, JoinTokenSecret)
		}
	}
}

// TestInventoryIsWellFormed: every object detach may delete lies in the
// agent's namespace and has a fixed name, and none is named twice.
func TestInventoryIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, o := range Objects {
		if o.Namespace != Namespace || o.Name == "" || strings.ContainsAny(o.Name, "*?") || o.Kind == "Namespace" {
			t.Errorf("%s: detach deletes by exact name inside %s only", o.ref(), Namespace)
		}
		switch o.By {
		// Nothing detach deletes by name is created by the agent: in the
		// observe mode it has no right to create, in the manage mode only
		// Events, which go with the namespace; what it keeps, attach
		// creates empty.
		case "attach", "Talos":
		default:
			t.Errorf("%s: created by %q", o.ref(), o.By)
		}
		key := o.APIVersion + " " + o.ref()
		if seen[key] {
			t.Errorf("%s is in the inventory twice", key)
		}
		seen[key] = true
	}
	// Outside the namespace: exactly the Role and RoleBinding in
	// kube-system and the ClusterRole and ClusterRoleBinding, by fixed
	// names, the bindings deleted first.
	var outside []string
	for _, o := range Outside {
		if o.By != "attach" || o.APIVersion != "rbac.authorization.k8s.io/v1" {
			t.Errorf("%s: created by %q, of %s", o.ref(), o.By, o.APIVersion)
		}
		outside = append(outside, o.Kind+" "+o.Namespace+"/"+o.Name)
	}
	wantOutside := []string{"RoleBinding kube-system/" + ComponentsRBAC, "ClusterRoleBinding /" + NodesRBAC, "Role kube-system/" + ComponentsRBAC, "ClusterRole /" + NodesRBAC}
	if strings.Join(outside, ", ") != strings.Join(wantOutside, ", ") {
		t.Errorf("outside the namespace attach creates %v, want %v", outside, wantOutside)
	}
	// The agent goes before its credentials, its identity last.
	if Objects[0].Kind != "Deployment" || Objects[len(Objects)-1].ref() != "ServiceAccount "+Namespace+"/"+AgentName {
		t.Error("the order of deletion changed: the agent first, its service account last")
	}
}

// TestRoleGrantsTheAgentsOwnOnly pins what the agent may do in Kubernetes:
// three Roles and one ClusterRole, each bound to its service account and to
// nothing else. They
// allow reading and updating three objects by their names, reading the
// agent's own Deployment by its name, and listing the Deployments and
// DaemonSets of kube-system and the Nodes, and nothing more: the agent cannot create,
// replace or delete anything. An object the agent could create would be an
// object outside the inventory.
func TestRoleGrantsTheAgentsOwnOnly(t *testing.T) {
	for _, line := range Lines {
		m, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		var got, bindings []string
		clusterRoles := 0
		for _, d := range manifestObjects(t, m) {
			name := at(t, d, "metadata", "name").(string)
			switch d["kind"] {
			case "Role":
				for _, r := range at(t, d, "rules").([]any) {
					rule := r.(map[string]any)
					got = append(got, fmt.Sprintf("%s: groups=%v resources=%v names=%v verbs=%v", name, rule["apiGroups"], rule["resources"], rule["resourceNames"], rule["verbs"]))
					// Said of every rule on its own, whatever the list
					// below is changed to. A rule without names reaches
					// every object of the kind; and "create" cannot be
					// held to a name, because the API server asks for the
					// right to create before it knows the object's name.
					verbs, _ := rule["verbs"].([]any)
					if len(verbs) == 0 {
						t.Errorf("%s: the Role %s has a rule without verbs: %v", line, name, rule)
					}
					ns := at(t, d, "metadata", "namespace").(string)
					if ns == OutsideNamespace {
						// The one Role outside: list, of the two kinds of
						// apps, and nothing else; no names (list cannot be
						// held to one), so no other verb may stand there.
						if name != ComponentsRBAC || fmt.Sprint(rule["apiGroups"]) != "[apps]" || fmt.Sprint(rule["resources"]) != "[deployments daemonsets]" || fmt.Sprint(verbs) != "[list]" {
							t.Errorf("%s: the Role %s in %s allows %v: only list of deployments and daemonsets of apps", line, name, ns, rule)
						}
						continue
					}
					if names, _ := rule["resourceNames"].([]any); len(names) == 0 {
						t.Errorf("%s: the Role %s has a rule that names no object: %v", line, name, rule)
					}
					for _, v := range verbs {
						if v != "get" && v != "update" {
							t.Errorf("%s: the Role %s allows %q: the agent may only get and update what attach created for it", line, name, v)
						}
					}
				}
			case "RoleBinding":
				// All of the reference: the same name as a ClusterRole, or
				// in another group, would be another grant.
				ref := at(t, d, "roleRef").(map[string]any)
				if len(ref) != 3 {
					t.Errorf("%s: the RoleBinding %s refers to its Role with %v", line, name, ref)
				}
				bindings = append(bindings, fmt.Sprintf("%s: %v %v/%v to %v", name, ref["kind"], ref["apiGroup"], ref["name"], at(t, d, "subjects")))
			case "ClusterRole":
				// The one ClusterRole: list of Nodes, and nothing else.
				var rules []string
				for _, r := range at(t, d, "rules").([]any) {
					rule := r.(map[string]any)
					rules = append(rules, fmt.Sprintf("groups=%v resources=%v names=%v verbs=%v", rule["apiGroups"], rule["resources"], rule["resourceNames"], rule["verbs"]))
				}
				if name != NodesRBAC || strings.Join(rules, "; ") != "groups=[] resources=[nodes] names=<nil> verbs=[list]" {
					t.Errorf("%s: the ClusterRole %s allows %v: only list of Nodes", line, name, rules)
				}
				clusterRoles++
			case "ClusterRoleBinding":
				ref := at(t, d, "roleRef").(map[string]any)
				got := fmt.Sprintf("%s: %v %v/%v to %v", name, ref["kind"], ref["apiGroup"], ref["name"], at(t, d, "subjects"))
				if want := NodesRBAC + ": ClusterRole rbac.authorization.k8s.io/" + NodesRBAC + " to [map[kind:ServiceAccount name:minosd-agent namespace:minosd-system]]"; len(ref) != 3 || got != want {
					t.Errorf("%s: the ClusterRoleBinding is %s, want %s", line, got, want)
				}
				clusterRoles++
			}
		}
		if clusterRoles != 2 {
			t.Errorf("%s: %d ClusterRoles and ClusterRoleBindings, want the one of each that lists Nodes", line, clusterRoles)
		}
		want := []string{
			"minosd-agent: groups=[] resources=[secrets] names=[minosd-agent-link] verbs=[get update]",
			"minosd-agent: groups=[coordination.k8s.io] resources=[leases] names=[minosd-agent] verbs=[get update]",
			"minosd-agent: groups=[apps] resources=[deployments] names=[minosd-agent] verbs=[get]",
			"minosd-agent-components: groups=[apps] resources=[deployments daemonsets] names=<nil> verbs=[list]",
			"minosd-agent-digest-key: groups=[] resources=[secrets] names=[minosd-agent-digest-key] verbs=[get update]",
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: the Roles grant\n%s\nwant\n%s", line, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		subject := "[map[kind:ServiceAccount name:minosd-agent namespace:minosd-system]]"
		wantBindings := []string{"minosd-agent: Role rbac.authorization.k8s.io/minosd-agent to " + subject,
			"minosd-agent-components: Role rbac.authorization.k8s.io/minosd-agent-components to " + subject,
			"minosd-agent-digest-key: Role rbac.authorization.k8s.io/minosd-agent-digest-key to " + subject}
		if strings.Join(bindings, "\n") != strings.Join(wantBindings, "\n") {
			t.Errorf("%s: the RoleBindings are\n%s\nwant\n%s", line, strings.Join(bindings, "\n"), strings.Join(wantBindings, "\n"))
		}
	}
}

// TestWhatTheAgentKeepsIsCreatedEmpty: every object a Role lets the agent
// update is created by attach, and created empty: the two Secrets without a
// key in them, the Lease held by nobody. The agent fills them in the
// cluster; no file attach writes holds a key.
func TestWhatTheAgentKeepsIsCreatedEmpty(t *testing.T) {
	for _, line := range Lines {
		m, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		objects := manifestObjects(t, m)
		// What the Roles let the agent change. The one rule that only reads
		// is of the agent's own Deployment, which attach creates as the
		// agent (TestRoleGrantsTheAgentsOwnOnly pins it).
		named := map[string]bool{}
		for _, d := range objects {
			if d["kind"] != "Role" {
				continue
			}
			for _, r := range at(t, d, "rules").([]any) {
				rule := r.(map[string]any)
				if !slices.Contains(rule["verbs"].([]any), any("update")) {
					continue
				}
				for _, res := range rule["resources"].([]any) {
					names, _ := rule["resourceNames"].([]any)
					for _, n := range names {
						named[fmt.Sprintf("%v/%v", res, n)] = true
					}
				}
			}
		}
		created := map[string]bool{}
		for _, d := range objects {
			var key string
			switch d["kind"] {
			case "Secret":
				key = fmt.Sprintf("secrets/%v", at(t, d, "metadata", "name"))
				if d["apiVersion"] != "v1" || d["type"] != "Opaque" {
					t.Errorf("%s: %s is a %v of type %v", line, key, d["apiVersion"], d["type"])
				}
			case "Lease":
				key = fmt.Sprintf("leases/%v", at(t, d, "metadata", "name"))
				if d["apiVersion"] != "coordination.k8s.io/v1" {
					t.Errorf("%s: %s is a %v", line, key, d["apiVersion"])
				}
			default:
				continue
			}
			created[key] = true
			if !named[key] {
				t.Errorf("%s: attach creates %s, and no Role names it", line, key)
			}
			// Nothing but what says which object it is.
			for k := range d {
				switch k {
				case "apiVersion", "kind", "metadata", "type":
				default:
					t.Errorf("%s: %s is written with %q: it must be created empty", line, key, k)
				}
			}
			// And of the metadata, its name, its namespace and the three
			// labels of attach: no owner, no finalizer, no annotation.
			meta := at(t, d, "metadata").(map[string]any)
			wantMeta := map[string]any{"name": at(t, d, "metadata", "name"), "namespace": Namespace,
				"labels": map[string]any{"app.kubernetes.io/name": AgentName, LabelPartOf: PartOf, LabelManagedBy: ManagedBy}}
			if !reflect.DeepEqual(meta, wantMeta) {
				t.Errorf("%s: %s is written with the metadata %v, want exactly %v", line, key, meta, wantMeta)
			}
		}
		want := []string{"leases/" + AgentName, "secrets/" + DigestKeySecret, "secrets/" + LinkSecret}
		var gotNamed, gotCreated []string
		for k := range named {
			gotNamed = append(gotNamed, k)
		}
		for k := range created {
			gotCreated = append(gotCreated, k)
		}
		sort.Strings(gotNamed)
		sort.Strings(gotCreated)
		if strings.Join(gotNamed, " ") != strings.Join(want, " ") {
			t.Errorf("%s: the Roles name %v, want %v", line, gotNamed, want)
		}
		// A named object that attach does not create could never exist:
		// the agent has no right to create it.
		if strings.Join(gotCreated, " ") != strings.Join(want, " ") {
			t.Errorf("%s: attach creates %v for the agent, and the Roles name %v", line, gotCreated, want)
		}
	}
}

// TestTheRecordIsInTheInventory: the record is an object attach creates and
// detach removes; it is published, and it is not one of the objects detach
// deletes before the Talos configuration is back.
func TestTheRecordIsInTheInventory(t *testing.T) {
	if TheRecord.Namespace != Namespace || TheRecord.Kind != "ConfigMap" || TheRecord.By != "attach" {
		t.Errorf("the record: %+v", TheRecord)
	}
	for _, o := range Objects {
		if o.Kind == TheRecord.Kind && o.Name == TheRecord.Name {
			t.Error("the record is among the objects detach deletes first")
		}
	}
	for _, line := range Lines {
		if !strings.Contains(InventoryMarkdown(line), "| `"+TheRecord.ref()+"` | attach |") {
			t.Errorf("the inventory of Talos %s does not list the record", line)
		}
	}
	r := &Record{Version: recordVersion, Machines: []MachineRecord{{Name: "cp-1", Address: "10.6.0.2", Talos: "v1.14.5", Prior: absent(), Wrote: WroteDocument}}}
	b, err := r.manifest()
	if err != nil {
		t.Fatal(err)
	}
	docs := documents(t, b)
	if len(docs) != 1 {
		t.Fatalf("%d documents", len(docs))
	}
	labels := at(t, docs[0], "metadata", "labels").(map[string]any)
	if docs[0]["kind"] != TheRecord.Kind || at(t, docs[0], "metadata", "name") != TheRecord.Name || at(t, docs[0], "metadata", "namespace") != Namespace ||
		labels[LabelPartOf] != PartOf || labels[LabelManagedBy] != ManagedBy {
		t.Errorf("the manifest of the record: %v", docs[0]["metadata"])
	}
	back, err := parseRecord([]byte(at(t, docs[0], "data", recordKey).(string)))
	if err != nil || len(back.Machines) != 1 || back.Machines[0].Name != "cp-1" || back.Machines[0].Wrote != WroteDocument || !back.Machines[0].Prior.equal(absent()) {
		t.Errorf("the record does not read back: %v", err)
	}
}

const publishedInventory = "../../docs/attach.md"

func markers(line Line) (begin, end string) {
	return fmt.Sprintf("<!-- inventory of Talos %s: generated from internal/attach/inventory.go, checked by its test -->\n", line),
		fmt.Sprintf("<!-- end of the inventory of Talos %s -->\n", line)
}

// TestDocsCarryTheInventory: docs/attach.md carries the inventory of the code,
// word for word, for each line.
func TestDocsCarryTheInventory(t *testing.T) {
	doc, err := os.ReadFile(publishedInventory)
	if err != nil {
		t.Fatal(err)
	}
	text := string(doc)
	for _, line := range Lines {
		begin, end := markers(line)
		i, j := strings.Index(text, begin), strings.Index(text, end)
		if i < 0 || j < i {
			t.Fatalf("%s has no inventory of Talos %s between its markers", publishedInventory, line)
		}
		want := "\n" + InventoryMarkdown(line) + "\n"
		if got := text[i+len(begin) : j]; got != want {
			if *update {
				text = text[:i+len(begin)] + want + text[j:]
				continue
			}
			t.Errorf("%s: the inventory of Talos %s is not the one of the code; run go test ./internal/attach -update and review the difference", publishedInventory, line)
		}
	}
	if *update {
		if err := os.WriteFile(publishedInventory, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const webInventory = "../../web/src/lib/attach-inventory.gen.json"

// TestWebInventory: the web interface's copy of the inventory is what the
// code gives, byte for byte. A change to the inventory that is not carried
// into the file fails here; make web-inventory-gen writes it.
func TestWebInventory(t *testing.T) {
	want, err := WebJSON()
	if err != nil {
		t.Fatal(err)
	}
	if *update {
		if err := os.WriteFile(webInventory, want, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	got, err := os.ReadFile(webInventory)
	if err != nil {
		t.Fatalf("%v; run make web-inventory-gen", err)
	}
	if string(got) != string(want) {
		t.Errorf("%s is not the inventory of the code; run make web-inventory-gen and review the difference", webInventory)
	}
}

// TestWebForms: the forms the interface names for a line are the ones
// detach can find there. Talos 1.13 knows only the field; on Talos 1.14 a
// cluster attached on 1.14 holds the document, and one attached on 1.13 and
// upgraded still holds the field. Stated here by hand, from those facts of
// Talos, so that a change to how the forms are worked out goes red.
func TestWebForms(t *testing.T) {
	want := map[string]string{
		"1.13": "field (the field `machine.features.kubernetesTalosAPIAccess`, attached on 1.13)",
		"1.14": "document (the document `KubeTalosAPIAccessConfig`, attached on 1.14); field (the field `machine.features.kubernetesTalosAPIAccess`, attached on 1.13)",
	}
	inv := Web()
	if len(inv.Lines) != len(want) {
		t.Fatalf("the web inventory has %d lines, the test knows %d", len(inv.Lines), len(want))
	}
	for _, l := range inv.Lines {
		var got []string
		for _, f := range l.Forms {
			got = append(got, fmt.Sprintf("%s (%s, attached on %s)", f.Form, f.Name, f.AttachedOn))
		}
		if s := strings.Join(got, "; "); s != want[l.Line] {
			t.Errorf("Talos %s: the forms are %q, want %q", l.Line, s, want[l.Line])
		}
	}
}

// TestTheManageSwitch: manage.yaml, written only when a manage image is
// given, holds the agent's Deployment with the manage image and
// --mode=manage and otherwise as agent.yaml writes it, and the Role and
// RoleBinding of the manage mode, which allow creating Events in the
// agent's namespace and nothing else. Every object carries attach's labels
// and is in the inventory, so that detach removes it. Without a manage
// image there is no manage.yaml.
func TestTheManageSwitch(t *testing.T) {
	const manageImage = "registry.example/minosd/minosd-agent-manage:v1@sha256:" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, line := range Lines {
		plain, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		if plain.file(FileManage) != nil {
			t.Errorf("%s: manage.yaml is written without a manage image", line)
		}
		p := testParams(t, line)
		p.AgentManageImage = manageImage
		m, err := render(p, testNow)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(m.file(FileAgent), plain.file(FileAgent)) {
			t.Errorf("%s: a manage image changes agent.yaml", line)
		}
		var agentDeployment map[string]any
		for _, d := range documents(t, m.file(FileAgent)) {
			if d["kind"] == "Deployment" {
				agentDeployment = d
			}
		}
		var got []string
		for _, d := range documents(t, m.file(FileManage)) {
			meta := d["metadata"].(map[string]any)
			ns, _ := meta["namespace"].(string)
			o := Object{APIVersion: d["apiVersion"].(string), Kind: d["kind"].(string), Namespace: ns, Name: meta["name"].(string)}
			got = append(got, o.APIVersion+" "+o.ref())
			labels := meta["labels"].(map[string]any)
			if labels[LabelManagedBy] != ManagedBy || labels[LabelPartOf] != PartOf {
				t.Errorf("%s: %s in manage.yaml does not carry attach's labels", line, o.ref())
			}
			found := false
			for _, x := range append(append([]Object{}, Objects...), ClusterWide...) {
				found = found || (x.APIVersion == o.APIVersion && x.Kind == o.Kind && x.Namespace == o.Namespace && x.Name == o.Name)
			}
			if !found {
				t.Errorf("%s: %s in manage.yaml is not in the inventory", line, o.ref())
			}
			switch {
			case o.Kind == "Role" && ns == OutsideNamespace:
				if fmt.Sprint(d["rules"]) != manageKubeSystemRules {
					t.Errorf("%s: the manage Role in %s allows %v; want %s", line, OutsideNamespace, d["rules"], manageKubeSystemRules)
				}
			case o.Kind == "RoleBinding" && ns == OutsideNamespace:
				if fmt.Sprint(d["roleRef"]) != "map[apiGroup:rbac.authorization.k8s.io kind:Role name:"+ManageRBAC+"]" ||
					fmt.Sprint(d["subjects"]) != "[map[kind:ServiceAccount name:"+AgentName+" namespace:"+Namespace+"]]" {
					t.Errorf("%s: the manage RoleBinding in %s is %v %v", line, OutsideNamespace, d["roleRef"], d["subjects"])
				}
			case o.Kind == "Role":
				if fmt.Sprint(d["rules"]) != "[map[apiGroups:[] resources:[events] verbs:[create]] map[apiGroups:[apps] resourceNames:[minosd-agent] resources:[deployments] verbs:[get patch]]]" {
					t.Errorf("%s: the manage Role allows %v; only create of Events, and get and patch of the agent's own Deployment", line, d["rules"])
				}
			case o.Kind == "RoleBinding":
				if fmt.Sprint(d["roleRef"]) != "map[apiGroup:rbac.authorization.k8s.io kind:Role name:"+ManageRBAC+"]" ||
					fmt.Sprint(d["subjects"]) != "[map[kind:ServiceAccount name:"+AgentName+" namespace:"+Namespace+"]]" {
					t.Errorf("%s: the manage RoleBinding is %v %v", line, d["roleRef"], d["subjects"])
				}
			case o.Kind == "ClusterRole":
				// The drain of an upgrade (no Node status, no delete of a
				// Node or a Pod), then the sync of the bootstrap manifests:
				// the kinds Talos renders, and what the readiness and the
				// checks of a minor step list. Nothing else.
				if fmt.Sprint(d["rules"]) != manageClusterRules {
					t.Errorf("%s: the manage ClusterRole allows %v; want %s", line, d["rules"], manageClusterRules)
				}
				if _, ok := d["aggregationRule"]; ok {
					t.Errorf("%s: the manage ClusterRole aggregates others", line)
				}
			case o.Kind == "ClusterRoleBinding":
				if fmt.Sprint(d["roleRef"]) != "map[apiGroup:rbac.authorization.k8s.io kind:ClusterRole name:"+ManageRBAC+"]" ||
					fmt.Sprint(d["subjects"]) != "[map[kind:ServiceAccount name:"+AgentName+" namespace:"+Namespace+"]]" {
					t.Errorf("%s: the manage ClusterRoleBinding is %v %v", line, d["roleRef"], d["subjects"])
				}
			case o.Kind == "Deployment":
				c := at(t, d, "spec", "template", "spec", "containers", 0).(map[string]any)
				if c["image"] != manageImage {
					t.Errorf("%s: manage.yaml runs %v", line, c["image"])
				}
				args := c["args"].([]any)
				if args[len(args)-1] != "--mode=manage" {
					t.Errorf("%s: manage.yaml's agent runs with %v", line, args)
				}
				// The pod's own name, namespace and UID, from the Downward
				// API, for the drain of an upgrade.
				if fmt.Sprint(c["env"]) != "[map[name:MINOSD_POD_NAME valueFrom:map[fieldRef:map[fieldPath:metadata.name]]] map[name:MINOSD_POD_NAMESPACE valueFrom:map[fieldRef:map[fieldPath:metadata.namespace]]] map[name:MINOSD_POD_UID valueFrom:map[fieldRef:map[fieldPath:metadata.uid]]]]" {
					t.Errorf("%s: manage.yaml's agent's env is %v", line, c["env"])
				}
				// The pod tolerates a control plane's taint, as the
				// observe pod does, and a cordoned node, and only those
				// (TestOnlyTheManageDeploymentToleratesACordon).
				podSpec := at(t, d, "spec", "template", "spec").(map[string]any)
				tols, _ := podSpec["tolerations"].([]any)
				if fmt.Sprint(tols) != "[map[effect:NoSchedule key:node-role.kubernetes.io/control-plane operator:Exists] map[effect:NoSchedule key:node.kubernetes.io/unschedulable operator:Exists]]" {
					t.Errorf("%s: manage.yaml's pod tolerates %v", line, podSpec["tolerations"])
				}
				// Otherwise the Deployment of agent.yaml.
				c["image"] = testImage
				c["args"] = args[:len(args)-1]
				delete(c, "env")
				if len(tols) > 0 {
					podSpec["tolerations"] = tols[:len(tols)-1]
				}
				if !reflect.DeepEqual(d, agentDeployment) {
					t.Errorf("%s: manage.yaml's Deployment differs from agent.yaml's beyond the image and the mode", line)
				}
			default:
				t.Errorf("%s: manage.yaml holds a %s", line, o.Kind)
			}
		}
		want := []string{
			"rbac.authorization.k8s.io/v1 Role.rbac.authorization.k8s.io " + Namespace + "/" + ManageRBAC,
			"rbac.authorization.k8s.io/v1 RoleBinding.rbac.authorization.k8s.io " + Namespace + "/" + ManageRBAC,
			"rbac.authorization.k8s.io/v1 ClusterRole.rbac.authorization.k8s.io " + ManageRBAC,
			"rbac.authorization.k8s.io/v1 ClusterRoleBinding.rbac.authorization.k8s.io " + ManageRBAC,
			"rbac.authorization.k8s.io/v1 Role.rbac.authorization.k8s.io " + OutsideNamespace + "/" + ManageRBAC,
			"rbac.authorization.k8s.io/v1 RoleBinding.rbac.authorization.k8s.io " + OutsideNamespace + "/" + ManageRBAC,
			"apps/v1 Deployment.apps " + Namespace + "/" + AgentName,
		}
		if strings.Join(got, "\n") != strings.Join(want, "\n") {
			t.Errorf("%s: manage.yaml holds\n%s\nwant\n%s", line, strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
		// The observe image is no manage image.
		p.AgentManageImage = p.AgentImage
		if _, err := render(p, testNow); err == nil {
			t.Errorf("%s: the agent's image is taken as its manage image", line)
		}
	}
}

// TestTheManageRoleGrantsItsOwn: the manage mode's Role lets the agent
// create Events in its namespace, and get and patch its own Deployment by
// its name (the agent update), and nothing else; its ClusterRole grants
// exactly the drain's and the manifests sync's rules listed here; the
// observe manifest holds no patch at all (TestRoleGrantsTheAgentsOwnOnly)
// and the observe switch applies no rights.
func TestTheManageRoleGrantsItsOwn(t *testing.T) {
	const image = "registry.example/minosd/minosd-agent-manage:v1@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	rbac, dep, err := renderMode("cl-1", "https://hub.example:8443", image, true, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range documents(t, rbac) {
		if d["kind"] != "Role" {
			continue
		}
		name := at(t, d, "metadata", "name").(string)
		if at(t, d, "metadata", "namespace") == OutsideNamespace && name == ManageRBAC {
			continue // the sync's, held by TestTheManageSwitch
		}
		if name != ManageRBAC || at(t, d, "metadata", "namespace") != Namespace {
			t.Errorf("a Role %s in the manage mode's manifest", name)
		}
		for _, r := range at(t, d, "rules").([]any) {
			rule := r.(map[string]any)
			got = append(got, fmt.Sprintf("groups=%v resources=%v names=%v verbs=%v", rule["apiGroups"], rule["resources"], rule["resourceNames"], rule["verbs"]))
		}
	}
	want := []string{
		"groups=[] resources=[events] names=<nil> verbs=[create]",
		"groups=[apps] resources=[deployments] names=[minosd-agent] verbs=[get patch]",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("the manage mode's Role grants\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// The Deployment's own words say what the hub may change in this mode,
	// and the observe Deployment says that it may not.
	if !strings.Contains(string(dep), "the hub can ask the agent\n          # to change this one field") {
		t.Errorf("the manage mode's Deployment does not say what the hub may change:\n%s", dep)
	}
	// The ClusterRole the switch applies, and its binding to the agent
	// alone. The observe mode applies no rights at all.
	var cluster []string
	for _, d := range documents(t, rbac) {
		switch d["kind"] {
		case "ClusterRole":
			for _, r := range at(t, d, "rules").([]any) {
				rule := r.(map[string]any)
				cluster = append(cluster, fmt.Sprintf("groups=%v resources=%v names=%v verbs=%v", rule["apiGroups"], rule["resources"], rule["resourceNames"], rule["verbs"]))
			}
		case "ClusterRoleBinding":
			cluster = append(cluster, fmt.Sprintf("binding %v to %v", d["roleRef"], d["subjects"]))
		}
	}
	wantCluster := []string{
		"groups=[] resources=[nodes] names=<nil> verbs=[list patch]",
		"groups=[] resources=[pods] names=<nil> verbs=[list delete]",
		"groups=[] resources=[pods/eviction] names=<nil> verbs=[create]",
		"groups=[policy] resources=[poddisruptionbudgets] names=<nil> verbs=[list]",
		"groups=[] resources=[persistentvolumes persistentvolumeclaims] names=<nil> verbs=[list]",
		"groups=[] resources=[namespaces] names=[kube-system] verbs=[get]",
		"groups=[rbac.authorization.k8s.io] resources=[clusterroles clusterrolebindings] names=<nil> verbs=[get list create patch delete]",
		"groups=[rbac.authorization.k8s.io] resources=[clusterroles] names=<nil> verbs=[escalate bind]",
		"groups=[apiextensions.k8s.io] resources=[customresourcedefinitions] names=<nil> verbs=[get list create patch]",
		"groups=[resource.k8s.io] resources=[podschedulingcontexts] names=<nil> verbs=[list]",
		"groups=[scheduling.k8s.io] resources=[workloads podgroups] names=<nil> verbs=[list]",
		"groups=[*] resources=[*] names=<nil> verbs=[get list create patch delete]",
		"groups=[rbac.authorization.k8s.io] resources=[roles] names=<nil> verbs=[escalate bind]",
		"binding map[apiGroup:rbac.authorization.k8s.io kind:ClusterRole name:" + ManageRBAC + "] to [map[kind:ServiceAccount name:" + AgentName + " namespace:" + Namespace + "]]",
	}
	if strings.Join(cluster, "\n") != strings.Join(wantCluster, "\n") {
		t.Errorf("the manage mode's ClusterRole grants\n%s\nwant\n%s", strings.Join(cluster, "\n"), strings.Join(wantCluster, "\n"))
	}
	obsRBAC, obs, err := renderMode("cl-1", "https://hub.example:8443", image, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if obsRBAC != nil {
		t.Errorf("the observe mode applies rights:\n%s", obsRBAC)
	}
	if !strings.Contains(string(obs), "The hub cannot change it: only you can.") || strings.Contains(string(obs), "the hub can ask") {
		t.Errorf("the observe mode's Deployment:\n%s", obs)
	}
}

// What the owner reads before saying yes to the manage mode names every
// right of its ClusterRole that changes something, in words written here by
// hand: a new such right fails until its words are given. The reads are not
// held (manage.yaml's first lines name them), nor what the agent does with a
// right.
func TestTheConsentNamesTheRightsThatChange(t *testing.T) {
	words := map[string]string{
		"nodes patch": "patch every Node", "pods delete": "list, evict and delete any Pod (a delete passes by disruption budgets",
		"pods/eviction create": "list, evict and delete any Pod", "clusterroles escalate": "with escalate and bind", "clusterroles bind": "with escalate and bind",
		"roles escalate": "escalate and bind Roles", "roles bind": "escalate and bind Roles",
	}
	for _, verb := range []string{"create", "patch", "delete"} {
		words["* "+verb] = "get, list, create, change and delete any object in any namespace, Secrets included"
		for _, kind := range []string{"clusterroles", "clusterrolebindings"} {
			words[kind+" "+verb] = "write ClusterRoles and ClusterRoleBindings"
		}
	}
	for _, verb := range []string{"create", "patch"} {
		words["customresourcedefinitions "+verb] = "write CustomResourceDefinitions"
	}
	rbac, _, err := renderMode("cl-1", "https://hub.example:8443", testImage, true, "")
	if err != nil {
		t.Fatal(err)
	}
	held := 0
	for _, d := range documents(t, rbac) {
		if d["kind"] != "ClusterRole" {
			continue
		}
		for _, rule := range at(t, d, "rules").([]any) {
			for _, kind := range at(t, rule, "resources").([]any) {
				for _, verb := range at(t, rule, "verbs").([]any) {
					if verb == "get" || verb == "list" {
						continue
					}
					held++
					right := fmt.Sprint(kind, " ", verb)
					if w := words[right]; w == "" || !strings.Contains(manageGrant, w) {
						t.Errorf("the ClusterRole grants %q; the text before the yes does not say %q:\n%s", right, w, manageGrant)
					}
				}
			}
		}
	}
	if held == 0 {
		t.Error("the manage mode's ClusterRole grants no right that changes anything: is it still read?")
	}
}

// Where agent.yaml and STEPS.md say what of the agent's lies outside
// attach's namespace, they name every object of Outside: an owner who
// applies by hand reads them first. Not seen: what they say of its rights.
func TestTheFilesNameWhatLiesOutsideTheNamespace(t *testing.T) {
	m, err := render(testParams(t, Line114), testNow)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{}
	for _, f := range m.Files {
		files[f.Name] = string(f.Content)
	}
	head, _, _ := strings.Cut(files["agent.yaml"], "apiVersion:")
	_, row, _ := strings.Cut(files["STEPS.md"], "| `agent.yaml` |")
	row, _, _ = strings.Cut(row, "\n")
	for name, text := range map[string]string{"agent.yaml's first lines": head, "STEPS.md's row of agent.yaml": row} {
		for _, o := range Outside {
			if !strings.Contains(text, o.Kind) || !strings.Contains(text, o.Name) {
				t.Errorf("%s do not name the %s %s:\n%s", name, o.Kind, o.Name, text)
			}
		}
	}
	if strings.Contains(files["agent.yaml"], "one other right") {
		t.Error("agent.yaml counts one right outside the namespace; the agent has two")
	}
}

// manageClusterRules are the rules of the manage mode's ClusterRole, as
// fmt prints them: the drain of an upgrade, then the sync of the bootstrap
// manifests. The agent's own test holds the same list to the rights its
// code asks the cluster for.
const manageClusterRules = "[map[apiGroups:[] resources:[nodes] verbs:[list patch]] map[apiGroups:[] resources:[pods] verbs:[list delete]] map[apiGroups:[] resources:[pods/eviction] verbs:[create]] " +
	"map[apiGroups:[policy] resources:[poddisruptionbudgets] verbs:[list]] " +
	"map[apiGroups:[] resources:[persistentvolumes persistentvolumeclaims] verbs:[list]] " +
	"map[apiGroups:[] resourceNames:[kube-system] resources:[namespaces] verbs:[get]] " +
	"map[apiGroups:[rbac.authorization.k8s.io] resources:[clusterroles clusterrolebindings] verbs:[get list create patch delete]] map[apiGroups:[rbac.authorization.k8s.io] resources:[clusterroles] verbs:[escalate bind]] " +
	"map[apiGroups:[apiextensions.k8s.io] resources:[customresourcedefinitions] verbs:[get list create patch]] " +
	"map[apiGroups:[resource.k8s.io] resources:[podschedulingcontexts] verbs:[list]] map[apiGroups:[scheduling.k8s.io] resources:[workloads podgroups] verbs:[list]] " +
	"map[apiGroups:[*] resources:[*] verbs:[get list create patch delete]] map[apiGroups:[rbac.authorization.k8s.io] resources:[roles] verbs:[escalate bind]]]"

// manageKubeSystemRules are the rules of the manage mode's Role in
// kube-system, as fmt prints them: the sync of the bootstrap manifests
// there, the update of Talos's inventory ConfigMap alone.
const manageKubeSystemRules = "[map[apiGroups:[] resources:[configmaps secrets serviceaccounts services] verbs:[get create patch delete]] " +
	"map[apiGroups:[] resources:[serviceaccounts services] verbs:[list]] " +
	"map[apiGroups:[] resourceNames:[talos-bootstrap-manifests-inventory] resources:[configmaps] verbs:[update]] " +
	"map[apiGroups:[apps] resources:[deployments daemonsets] verbs:[get list create patch delete]] map[apiGroups:[apps] resources:[replicasets] verbs:[list]]]"
