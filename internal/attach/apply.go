package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
)

// DetectLine reads the Talos line of the cluster's control plane from its
// nodes, with the owner's files.
func (a *Access) DetectLine(ctx context.Context) (Line, error) {
	if err := a.check(); err != nil {
		return "", err
	}
	f, err := a.readFacts(ctx)
	if err != nil {
		return "", err
	}
	return f.Line, nil
}

// DetachPatch returns the patch that removes the form attach writes on a
// line: the file attach gives the owner for detaching by hand.
func DetachPatch(line Line) ([]byte, error) {
	if _, err := ParseLine(string(line)); err != nil {
		return nil, err
	}
	return templates.ReadFile("templates/talos-detach-patch-" + string(line) + ".yaml")
}

// ByHandPatches is the text shown when detach leaves the Talos
// configuration of a machine as it is and the owner may have to change it:
// the two forms of the patch, to apply with a talosctl of the machine's own
// line.
const ByHandPatches = `By hand, with a talosctl of the machine's own Talos line. Not while an
apply, an upgrade or a try of your own runs on the machine, nor while a
change waits for its reboot: the patch would keep the first for good, and
lose the second.

  talosctl --talosconfig FILE -n ADDRESS patch machineconfig --patch @PATCH.yaml --mode=no-reboot

where PATCH.yaml removes the form in which the machine holds the change.
The field, written by attach on Talos 1.13 and kept by an upgrade:

  machine:
    features:
      kubernetesTalosAPIAccess:
        $patch: delete

The document, written by attach on Talos 1.14:

  apiVersion: v1alpha1
  kind: KubeTalosAPIAccessConfig
  $patch: delete

Skip it if you switched the feature on yourself, or if anything else in the
cluster uses "Talos API access from Kubernetes".
`

// nodeAttach is what attach decided about one control plane machine.
type nodeAttach struct {
	Node    Node
	Found   Feature       // the feature as the configuration holds it now
	Record  MachineRecord // what the record says of this machine
	Change  *change       // nil when the configuration is not changed
	Message string        // said when the configuration is not changed
	// Unproven says that the machine holds the feature exactly as attach
	// writes it and no record says that attach wrote it: an attach by hand
	// may have, and detach will leave it on.
	Unproven bool
	// Own says that this run of attach found the machine without attach's
	// form: what it then recorded is what it read and did itself. Only such
	// an entry goes into the owner's file. A machine that already holds
	// exactly what attach writes was switched on by someone this run cannot
	// name: an earlier attach, an attach by hand, or the owner. What the
	// record in the cluster says of it, or that there is no record, proves
	// nothing, and the owner's file must not say that attach wrote nothing
	// there: detach would take that for the owner's word.
	Own bool
}

// decideAttach decides, for one control plane machine, what the record says
// of it and what is done to its configuration. old is the machine's entry
// in a record that is already in the cluster, or nil.
func decideAttach(n Node, found Feature, line Line, old *MachineRecord) (nodeAttach, error) {
	d := nodeAttach{Node: n, Found: found, Own: !found.isOurs()}
	// Attach ran before and its change is still there: what the machine
	// was before that first attach is still the truth, and stays on record.
	if old != nil && old.Wrote != WroteNothing && found.isOurs() {
		d.Record = *old
		d.Record.Address, d.Record.Talos = n.Address, n.Talos
		d.Message = "exactly as an earlier attach wrote it; the record of what was there before is kept"
		return d, nil
	}
	if err := found.check(); err != nil {
		return d, fmt.Errorf("on %s (%s) the configuration holds Talos API access from Kubernetes with %v: attach could not write that into its record, and so could not put it back. Nothing was changed", n.Address, n.Name, err)
	}
	d.Record = MachineRecord{Name: n.Name, Address: n.Address, Talos: n.Talos, Prior: found, Wrote: WroteNothing}
	switch {
	case !found.on():
		c, err := attachChange(found, line)
		if err != nil {
			return d, err
		}
		d.Change = c
		d.Record.Wrote = c.To.Form
	case found.isOurs():
		d.Unproven = true
		d.Message = "exactly as attach writes it, and this run of attach did not switch it on: detach will leave it on"
	case found.allowsUs():
		d.Message = "switched on by someone else (" + found.String() + "), and it lets the agent in: detach will leave it as it is"
	default:
		return d, fmt.Errorf("on %s (%s) Talos API access from Kubernetes is already on and does not let the agent in (it is %s). Someone else switched it on, and attach does not edit it: add the namespace %s and the role %s to it yourself, then run attach again",
			n.Address, n.Name, found, Namespace, TalosRole)
	}
	return d, nil
}

// applyChange applies the patches of a change to one machine with one call
// of talosctl, without a reboot: the machine goes from what it was to the
// result, with no state in between, or stays as it was. What the change was
// decided on goes with it on standard input: NativeRunner compares it with
// the very configuration it patches, and sends nothing when the feature is
// another one by then.
func (a *Access) applyChange(ctx context.Context, node string, c *change) error {
	dir, err := os.MkdirTemp("", "minosctl-patch-")
	if err != nil {
		return errors.New("no temporary directory for the patches")
	}
	defer os.RemoveAll(dir)
	args := []string{"patch", "machineconfig"}
	for i, p := range c.Patches {
		file := filepath.Join(dir, fmt.Sprintf("patch-%d.yaml", i+1))
		if err := os.WriteFile(file, p, 0o600); err != nil {
			return errors.New("the patches cannot be written")
		}
		args = append(args, "--patch", "@"+file)
	}
	args = append(args, "--mode=no-reboot")
	var found []byte
	if c.Found != nil {
		if found, err = json.Marshal(c.Found); err != nil {
			return errors.New("what the patches were decided on cannot be written")
		}
	}
	// What talosctl prints is not relayed: it works on the full
	// configuration.
	if _, err := a.Runner.Run(ctx, a.talosctlBin(), a.talosctlArgs([]string{node}, args...), found); err != nil {
		var changed *featureChangedError
		if errors.As(err, &changed) {
			return changed
		}
		var notKept *NotKeptError
		if errors.As(err, &notKept) {
			return notKept
		}
		var te *ToolError
		if errors.As(err, &te) {
			te.Stderr = "(its message is not shown: the command handles the machine configuration; run it yourself to see it)"
		}
		return fmt.Errorf("changing the Talos configuration of %s: %w", node, err)
	}
	return nil
}

// waitFeature waits until a machine holds the feature in the form want and
// Talos reports it accordingly.
func (a *Access) waitFeature(ctx context.Context, n Node, want Feature) error {
	state := "off"
	if want.on() {
		state = "on"
	}
	return poll(ctx, "the configuration of "+n.Address+" holds the feature as it should and Talos reports it "+state, func() (bool, error) {
		m, err := a.readMachine(ctx, n)
		if err != nil {
			return false, err
		}
		if !m.Known {
			return false, &unreadError{"control plane machine " + n.Address + ": " + m.Problem}
		}
		return m.Feature.equal(want) && m.State.Enabled == want.on(), nil
	})
}

// splitAgentManifest sorts the documents of agent.yaml into the three parts
// attach applies, each in the order of the file.
//
// bounds are the objects that say what the agent may do and what may reach
// it: its ServiceAccount, the Roles and RoleBindings, the NetworkPolicy.
// Attach owns them outright and nothing of the agent or of the owner lives
// in them, so they are applied with --force-conflicts: whoever else wrote
// the fields the manifest names (an earlier manifest applied with plain
// "kubectl apply", an edit by hand), the cluster ends with what the
// manifest says in them. A field the manifest does not name is not taken
// away by that, so attach reads each of them back afterwards and fails when
// one holds anything else than the file (checkBounds).
//
// rest is applied without force: the two Secrets and the Lease, whose
// content is the agent's, and the objects that carry what the owner gave or
// may have tuned (the hub's CA, the Talos ServiceAccount). A conflict there
// stops attach and names the field.
//
// deployment is the agent itself, applied without force, last, and only
// when everything before it was applied.
func splitAgentManifest(content []byte) (bounds, rest, deployment []byte, err error) {
	var b, r, d bytes.Buffer
	for _, doc := range strings.Split("\n"+string(content), "\n---\n") {
		var head struct {
			APIVersion string `yaml:"apiVersion"`
			Kind       string `yaml:"kind"`
			Metadata   struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
		}
		if err := yaml.Unmarshal([]byte(doc), &head); err != nil || head.Kind == "" || head.Metadata.Name == "" {
			return nil, nil, nil, fmt.Errorf("%s holds a document that is not one object", FileAgent)
		}
		into := &r
		switch {
		case isBound(head.APIVersion, head.Kind):
			into = &b
		case head.Kind == "Deployment":
			into = &d
		}
		into.WriteString("---\n" + strings.TrimLeft(doc, "\n") + "\n")
	}
	return b.Bytes(), r.Bytes(), d.Bytes(), nil
}

// isBound reports whether a kind is one of those that bound the agent. The
// Talos ServiceAccount has the kind of the agent's own and grants a Talos
// role: it is not one of them, and is not forced.
func isBound(apiVersion, kind string) bool {
	switch kind {
	case "Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding":
		return apiVersion == "rbac.authorization.k8s.io/v1"
	case "NetworkPolicy":
		return apiVersion == "networking.k8s.io/v1"
	case "ServiceAccount":
		return apiVersion == "v1"
	}
	return false
}

// checkBounds compares what bounds the agent in the cluster with the
// manifest that was just applied: every object of the manifest must be
// there, and hold, besides its metadata and its status, exactly the fields
// of the manifest with their values. A forced apply takes the fields it
// names from whoever wrote them, and leaves any other field as it was: a
// rule of the NetworkPolicy that lets connections in, a pull secret on the
// ServiceAccount. Such a field is found here. Its name is said, never its
// value.
func checkBounds(manifest []byte, entries []Entry) error {
	dec := yaml.NewDecoder(bytes.NewReader(manifest))
	seen := 0
	for {
		var doc map[string]any
		if err := dec.Decode(&doc); err == io.EOF {
			break
		} else if err != nil {
			return fmt.Errorf("%s cannot be read again", FileAgent)
		}
		if doc == nil {
			continue
		}
		// Through JSON, so that both sides are made of the same types.
		var want map[string]any
		if b, err := json.Marshal(doc); err != nil || json.Unmarshal(b, &want) != nil {
			return fmt.Errorf("%s cannot be read again", FileAgent)
		}
		apiVersion, _ := want["apiVersion"].(string)
		kind, _ := want["kind"].(string)
		meta, _ := want["metadata"].(map[string]any)
		name, _ := meta["name"].(string)
		ns, _ := meta["namespace"].(string)
		inPlace := ns == Namespace || ns == OutsideNamespace
		if clusterScoped(apiVersion, kind) {
			inPlace = ns == ""
		}
		if !isBound(apiVersion, kind) || name == "" || !inPlace {
			return fmt.Errorf("%s: the part that bounds the agent holds something else", FileAgent)
		}
		delete(want, "apiVersion")
		delete(want, "kind")
		delete(want, "metadata")
		seen++
		o := Object{APIVersion: apiVersion, Kind: kind, Namespace: ns, Name: name}
		var found *Entry
		for i := range entries {
			// An entry of attach's namespace has no namespace of its own,
			// nor has one of a kind of no namespace (its kind tells them
			// apart).
			inNS := (entries[i].Namespace == "" && ns == Namespace) || entries[i].Namespace == ns
			if entries[i].is(o) && inNS {
				found = &entries[i]
			}
		}
		if found == nil {
			return fmt.Errorf("%s was applied and is not in the cluster when it is read back", o.ref())
		}
		got := map[string]any{}
		for k, raw := range found.Body {
			var v any
			if json.Unmarshal(raw, &v) != nil {
				return errAnswer(o.ref())
			}
			got[k] = v
		}
		if diff := differs(want, got, "", 2); len(diff) > 0 {
			return fmt.Errorf("%s was applied with force, and read back from the cluster it does not hold what %s says: it differs at %s. A forced apply sets the fields the file names and leaves every other field of the object as someone else wrote it. Look at the object, take out what is not in the file, and run attach again",
				o.ref(), FileAgent, strings.Join(diff, ", "))
		}
	}
	if seen == 0 {
		return fmt.Errorf("%s holds nothing that bounds the agent", FileAgent)
	}
	return nil
}

// differs returns the names of the fields at which two parsed objects
// differ, down to a depth, without any value. A field that is empty on one
// side and absent on the other is the same field.
func differs(want, got any, at string, depth int) []string {
	if !present(want) && !present(got) {
		return nil
	}
	w, _ := json.Marshal(normal(want))
	g, _ := json.Marshal(normal(got))
	if bytes.Equal(w, g) {
		return nil
	}
	wm, wok := want.(map[string]any)
	gm, gok := got.(map[string]any)
	if !wok || !gok || depth == 0 {
		if at == "" {
			at = "the whole object"
		}
		return []string{at}
	}
	keys := map[string]bool{}
	for k := range wm {
		keys[k] = true
	}
	for k := range gm {
		keys[k] = true
	}
	var out []string
	for k := range keys {
		field := show(k)
		if at != "" {
			field = at + "." + field
		}
		out = append(out, differs(wm[k], gm[k], field, depth-1)...)
	}
	sort.Strings(out)
	return out
}

// createRefused are the kinds the agent's account must not be able to
// create after attach: the two an earlier Role allowed.
var createRefused = []struct{ group, resource string }{{"", "secrets"}, {"coordination.k8s.io", "leases"}}

// unprovenNotice is said, twice, when attach finds the feature on exactly
// as attach writes it and has no record of having written it.
func unprovenNotice(n Node) string {
	return fmt.Sprintf(`NOTE, %[1]s (%[2]s): "minosctl detach" WILL LEAVE Talos API access from Kubernetes ON on this machine.
  The feature was already on, exactly in the form attach writes, and the cluster held no record of an
  earlier "attach --apply". Attach cannot know who switched it on, so its record in the cluster says
  that attach changed nothing on this machine, and nothing about this machine is written into your
  %[4]s. Detach will not change this machine, will say so, and will exit with 1 while
  the machine holds this form. If an attach by hand switched it on (the steps of STEPS.md, which
  write no record), it is attach's all the same: switch it off yourself with talos-detach-patch.yaml,
  and detach then ends clean. While it is on, %[3]s.
`, n.Address, n.Name, stillLetsIn, FileRecord)
}

// Apply attaches the cluster with the material written to dir. It reads, on
// every control plane machine, the form in which the configuration holds
// the feature; creates the namespace; writes the record of what it found
// into it; switches the feature on where it is off; puts the join token
// into the cluster; and starts the agent. It reports each
// step to w, and writes the record as it applied it into dir.
//
// It refuses, before it changes anything, when it cannot tell that the
// result will be what the inventory says, or could not put back what it
// found: a namespace that is already there and is not attach's, the feature
// already switched on by someone else in a form that does not let the agent
// in, a configuration it cannot read or cannot write into its record, a
// namespace or an object of the inventory that is being deleted, or, where
// no record of an earlier attach is in the cluster, an object the agent
// writes into that already holds something. It never edits a feature that
// is switched on. A field that is switched off is replaced by attach's
// form, never merged into, and is on record.
//
// Before it changes a machine it applies what bounds the agent (its
// ServiceAccount, Roles, RoleBindings and NetworkPolicy), reads these back
// and fails if one differs from the file, and asks the cluster whether the
// agent's account may create a Secret or a Lease, and fails if it may or if
// the cluster does not say. The agent's Deployment is applied last, and
// only when everything before it was applied.
func (a *Access) Apply(ctx context.Context, m *Material, dir string, w io.Writer) error {
	return a.ApplyWhenConfirmed(ctx, m.Line, func() (*Material, string, error) { return m, dir, nil }, w)
}

// ApplyWhenConfirmed is Apply with the material taken only after every read
// and after a.Confirm, when set, said yes to the plan: from material, which
// returns it with the directory it was written to. A one-time link is
// fetched there, so that a plan the owner declines spends nothing. When
// Confirm or material fails, nothing in the cluster was changed.
func (a *Access) ApplyWhenConfirmed(ctx context.Context, line Line, material func() (*Material, string, error), w io.Writer) error {
	if err := a.check(); err != nil {
		return err
	}
	facts, err := a.readFacts(ctx)
	if err != nil {
		return err
	}
	if facts.Line != line {
		return fmt.Errorf("the material is for Talos %s and the cluster's control plane is on Talos %s", line, facts.Line)
	}
	ns, err := a.readNamespace(ctx)
	if err != nil {
		return err
	}
	if ns.Exists && !ns.Labeled {
		return fmt.Errorf("the namespace %s exists and does not carry the label %s=%s: attach did not create it and will not take it over", Namespace, LabelPartOf, PartOf)
	}
	if _, _, foreign := classify(ns.Entries); len(foreign) > 0 {
		var names []string
		for _, e := range foreign {
			names = append(names, e.ref()+e.notAttachsNote())
		}
		return fmt.Errorf("the namespace %s holds objects that attach did not create (%s): attach will not share it", Namespace, strings.Join(names, ", "))
	}

	// Talos creates its kind for ServiceAccounts once. It keeps a record of
	// what it created and never creates that again: if the kind was
	// deleted by hand, switching the feature on does not bring it back.
	remains, err := a.readRemains(ctx)
	if err != nil {
		return err
	}
	if !remains[remainCRD].Present && remains[remainKey].Present {
		return fmt.Errorf("the CustomResourceDefinition %s is not in the cluster, and Talos's record of having created it is (the key %s in the ConfigMap %s/%s): it was deleted by hand. Talos does not create again what it has a record of, so the agent could not get its certificate. Remove that key from the ConfigMap, then run attach again; the documentation of attach has the command",
			RemainCRD, RemainInventoryKey, RemainInventoryNS, RemainInventory)
	}

	// The record of an earlier attach, if this cluster has one.
	var old *Record
	if ns.Exists {
		st, err := a.readRecord(ctx)
		if err != nil {
			return err
		}
		if st.Exists && st.Record == nil {
			return fmt.Errorf("the ConfigMap %s/%s is in the cluster and cannot be used (%s). It says what the machines were before an earlier attach, and attach does not write over it. Run \"minosctl detach\" first, or look at it yourself", Namespace, RecordConfigMap, st.Problem)
		}
		old = st.Record
	}

	// Nothing is applied onto what is on its way out.
	if ns.Terminating {
		return fmt.Errorf("the namespace %s is being deleted and is not gone yet: run \"minosctl detach\" to see what holds it, and attach when it is gone", Namespace)
	}
	for _, e := range ns.Entries {
		if e.Terminating && e.named() {
			return fmt.Errorf("%s is being deleted and is not gone yet: run \"minosctl detach\" first, which says what holds it", e.ref())
		}
	}

	// A cluster in the manage mode: applying agent.yaml would switch the
	// agent back to the observe mode and leave the manage mode's Role
	// behind it. Attach does neither silently: the
	// owner chooses first.
	for _, e := range ns.Entries {
		// One that manage-off.yaml emptied grants nothing: the mode was
		// taken back, and attach goes on over it.
		if (e.Kind == "Role" || e.Kind == "RoleBinding") && e.Name == ManageRBAC && !e.takenBack() {
			return fmt.Errorf("the agent is in the manage mode: %s is in the cluster. Attaching again applies agent.yaml, which would switch the agent back to the observe mode and leave the manage mode's Role behind. To attach again, run \"minosctl manage off\" first, or delete them yourself (%s: only what carries attach's mark) and attach again: that leaves the agent in the observe mode. To stay in the manage mode, apply manage.yaml again after it (\"kubectl apply --server-side --field-manager=%s -f manage.yaml\"). Nothing was changed", e.ref(), a.deleteManageRights(), FieldManager)
		}
	}

	// What the agent writes into, attach creates empty. One that is there
	// already and holds something is the agent's of an earlier attach, and
	// is kept, when the record says that there was one. Without a record
	// nothing says whose it is: the agent would take a key for the hub, a
	// digest key or a holder of its Lease from an unknown hand, and a
	// finalizer or an owner reference on it is not attach's either.
	kept, err := a.agentsObjects(ctx, ns.Entries, old != nil, agentIn(ns.Entries))
	if err != nil {
		return fmt.Errorf("%w. Nothing was changed", err)
	}

	// The form of the feature on every control plane machine, and the
	// decision for each, before one of them is changed.
	if err := a.readFeatures(ctx, facts); err != nil {
		return err
	}
	var decisions []nodeAttach
	record := &Record{Version: recordVersion}
	for i, n := range facts.controlPlaneNodes() {
		d, err := decideAttach(n, facts.Features[i], facts.Line, old.machine(n.Name))
		if err != nil {
			return err
		}
		decisions = append(decisions, d)
		record.Machines = append(record.Machines, d.Record)
	}
	// A machine of the old record that is no control plane node now, one
	// that is off and whose Node was deleted, may come back as attach left
	// it: detach needs what the record says of it.
	// Past what a record holds the rest is left to the owner's files.
	var notSeen, notKept []string
	if old != nil {
		for _, m := range old.Machines {
			switch {
			case record.machine(m.Name) != nil:
			case len(record.Machines) >= maxRecordMachines:
				notKept = append(notKept, fmt.Sprintf("%s (%s)", m.Address, m.Name))
			default:
				record.Machines = append(record.Machines, m)
				notSeen = append(notSeen, fmt.Sprintf("%s (%s)", m.Address, m.Name))
			}
		}
	}
	recordManifest, err := record.manifest()
	if err != nil {
		return err
	}
	// The owner's file: what this run itself read and did, and no word of
	// a record that was in the cluster before.
	owners := &Record{Version: recordVersion}
	var notVouched []string
	for _, d := range decisions {
		if d.Own {
			owners.Machines = append(owners.Machines, d.Record)
		} else {
			notVouched = append(notVouched, fmt.Sprintf("%s (%s)", d.Node.Address, d.Node.Name))
		}
	}
	var ownersManifest []byte
	if len(owners.Machines) > 0 {
		if ownersManifest, err = owners.manifest(); err != nil {
			return err
		}
	}
	for _, d := range decisions {
		if d.Change == nil {
			fmt.Fprintf(w, "Talos API access from Kubernetes is already on on %s, %s: not changed\n", d.Node.Address, d.Message)
		}
		if d.Unproven {
			fmt.Fprint(w, unprovenNotice(d.Node))
		}
	}
	// The record as the cluster holds it, to say truly whether this run
	// changed it.
	recordWas := ""
	if old != nil {
		if b, err := old.marshal(); err == nil {
			recordWas = string(b)
		}
	}
	recordNow, err := record.marshal()
	if err != nil {
		return err
	}

	// What is said when attach stops after it began to change the cluster.
	// An agent that an earlier attach started is not stopped by that.
	earlier := ""
	for _, e := range ns.Entries {
		if e.is(Objects[0]) {
			earlier = ". THE AGENT OF AN EARLIER ATTACH IS IN THE CLUSTER AND KEEPS RUNNING (" + Objects[0].ref() + "): \"minosctl detach\" removes it"
		}
	}
	notStarted := "The agent was not started by this run" + earlier
	noMachine := "No machine was changed by this run. " + notStarted

	// Server-side apply, under attach's own name. With force, attach takes
	// every field of its manifest from whoever wrote it before; without, a
	// field someone else wrote differently stops the command.
	applyArgs := func(force bool, from string) []string {
		args := []string{"apply", "--server-side", "--field-manager=" + FieldManager}
		if force {
			args = append(args, "--force-conflicts")
		}
		return append(args, "-f", from)
	}
	// The Role and RoleBinding in kube-system are attach's only with
	// attach's mark: one of their names without it is not taken over.
	outsideBefore, err := a.readOutside(ctx)
	if err != nil {
		return fmt.Errorf("reading what is in %s under the names of attach's Role and RoleBinding: %w. %s", OutsideNamespace, err, noMachine)
	}
	if err := refuseForeignOutside(outsideBefore); err != nil {
		return fmt.Errorf("%w. %s", err, noMachine)
	}
	for _, e := range outsideBefore {
		if e.Terminating {
			return fmt.Errorf("%s%s is not gone yet: what attach applies onto it would go with it. Attach again when it is gone. %s", e.ref(), held(e), noMachine)
		}
	}
	// The manage mode's objects outside the namespace (ClusterWide): attach
	// never applies them, and does not go on over them, as it does not over
	// the manage mode's Role.
	clusterWide, err := a.readClusterWide(ctx)
	if err != nil {
		return fmt.Errorf("reading the manage mode's ClusterRole and ClusterRoleBinding %s: %w. %s", ManageRBAC, err, noMachine)
	}
	// Those manage-off.yaml emptied grant nothing: attach goes on over them.
	var granting []Entry
	for _, e := range clusterWide {
		if !e.takenBack() {
			granting = append(granting, e)
		}
	}
	clusterWide = granting
	if len(clusterWide) > 0 {
		way := "Run \"minosctl manage off\" first"
		if !ns.Exists {
			// No namespace, no agent: manage off cannot run; detach can.
			way = "Run \"minosctl detach\" first, which removes it also without the namespace"
		}
		return fmt.Errorf("%s is in the cluster: the agent is, or was, in the manage mode. Attaching again applies agent.yaml, which would switch the agent back to the observe mode and leave the manage mode's rights behind. %s, or delete attach's yourself (%s: they delete only what carries attach's mark; one without the mark is not attach's: look at it first). Then attach again. %s",
			clusterWide[0].ref(), way, a.deleteManageRights(), noMachine)
	}

	// Everything is read: the plan is said, and nothing is changed unless
	// the owner says yes to it.
	if a.Confirm != nil {
		plan := &ChangePlan{What: "attach"}
		for _, d := range decisions {
			mc := MachineChange{Address: d.Node.Address, Name: d.Node.Name}
			if d.Change != nil {
				mc.Change = describeChange(d.Change)
			} else {
				mc.Why = "Talos API access from Kubernetes is already on, " + d.Message
			}
			plan.Machines = append(plan.Machines, mc)
		}
		present := func(o Object) bool {
			if o == TheNamespace {
				return ns.Exists
			}
			for _, e := range append(append([]Entry{}, ns.Entries...), outsideBefore...) {
				inNS := (e.Namespace == "" && o.Namespace == Namespace) || e.Namespace == o.Namespace
				if e.is(o) && inNS {
					return true
				}
			}
			return false
		}
		plan.Objects = objectChanges(attachObjects(), present)
		for _, d := range decisions {
			if d.Change == nil {
				continue
			}
			for i, patch := range d.Change.Patches {
				plan.Texts = append(plan.Texts, PlanText{Name: fmt.Sprintf("the Talos patch %d of %s (%s): %s", i+1, d.Node.Address, show(d.Node.Name), d.Change.Steps[i]), Body: patch})
			}
		}
		plan.Texts = append(plan.Texts, PlanText{Name: "the record of attach (" + TheRecord.ref() + ")", Body: recordManifest})
		if agentIn(ns.Entries) {
			if running, err := a.readRunningAgent(ctx); err != nil {
				plan.Notes = append(plan.Notes, fmt.Sprintf("The setting of config imports of the agent already in the cluster cannot be read (%v): attach stops unless it is given with --config-import.", err))
			} else {
				plan.ConfigImport = running.configImport
			}
		}
		if err := a.Confirm(plan); err != nil {
			return err
		}
	}
	m, dir, err := material()
	if err != nil {
		return fmt.Errorf("%w. Nothing in the cluster was changed", err)
	}
	// A join token named by its file is read here, once, and its form
	// checked before anything in the cluster changes; from here on only
	// the checked value is used, given to the runner's Feed.
	tokenFrom := "the join token given by value"
	if m.token == nil && m.JoinTokenFile != "" {
		tok, err := readTokenFile(m.JoinTokenFile)
		if err != nil {
			return fmt.Errorf("%w. Nothing in the cluster was changed", err)
		}
		c := *m
		c.token, c.JoinTokenFile = tok, ""
		m, tokenFrom = &c, "the join token file"
	}
	if m.Line != facts.Line {
		return fmt.Errorf("the material is for Talos %s and the cluster's control plane is on Talos %s. Nothing in the cluster was changed", m.Line, facts.Line)
	}
	agentFile, err := os.ReadFile(filepath.Join(dir, FileAgent))
	if err != nil {
		return fmt.Errorf("%s cannot be read", filepath.Join(dir, FileAgent))
	}
	// The owner's setting of config imports: given, or the one of the
	// agent already there; attaching again never lifts a "forbidden".
	// agent.yaml, manage.yaml and manage-off.yaml in the directory are
	// written with it, so that a file the owner may apply by hand says
	// what was applied.
	importSetting := a.ConfigImport
	if importSetting == "" {
		importSetting = m.configImport
	}
	if importSetting == "" && agentIn(ns.Entries) {
		running, err := a.readRunningAgent(ctx)
		if err != nil {
			return fmt.Errorf("the setting of config imports of the agent already in the cluster cannot be read (%w). Give it with --config-import. Nothing in the cluster was changed", err)
		}
		importSetting = running.configImport
	}
	if importSetting != "" {
		// Every file of the directory that carries the Deployment:
		// manage.yaml and manage-off.yaml are the owner's switches, and
		// applying either must not lift the setting.
		for _, name := range []string{FileAgent, FileManage, FileManageOff} {
			path := filepath.Join(dir, name)
			content := agentFile
			if name != FileAgent {
				c, err := os.ReadFile(path)
				if errors.Is(err, fs.ErrNotExist) {
					continue
				}
				if err != nil {
					return fmt.Errorf("%s cannot be read", path)
				}
				content = c
			}
			set, err := withImportSetting(content, importSetting)
			if err != nil {
				return fmt.Errorf("%s: %w. Nothing in the cluster was changed", name, err)
			}
			if bytes.Equal(set, content) {
				continue
			}
			info, err := os.Stat(path)
			if err != nil {
				return fmt.Errorf("%s cannot be read", path)
			}
			if err := os.WriteFile(path, set, info.Mode().Perm()); err != nil {
				return fmt.Errorf("%s cannot be written with the setting of config imports: %w. Nothing in the cluster was changed", path, err)
			}
			if name == FileAgent {
				agentFile = set
			}
		}
		fmt.Fprintf(w, "the agent's Deployment says config imports are %s\n", importSetting)
	}
	bounds, rest, deployment, err := splitAgentManifest(agentFile)
	if err != nil {
		return err
	}
	if len(bounds) == 0 || len(rest) == 0 || len(deployment) == 0 {
		return fmt.Errorf("%s does not hold the agent's Roles, what the agent keeps, and the agent", FileAgent)
	}
	if m.token == nil {
		return errors.New("attach: the material names no join token")
	}
	feeder, ok := a.Runner.(Feeder)
	if !ok {
		return errors.New("attach: this runner cannot give kubectl a join token on its standard input")
	}

	// The namespace is attach's alone, with its Pod Security level.
	if _, err := a.kubectl(ctx, nil, applyArgs(true, filepath.Join(dir, FileNamespace))...); err != nil {
		return err
	}
	fmt.Fprintf(w, "applied %s\n", FileNamespace)

	// The record goes into the cluster before a machine is changed: if
	// attach stops halfway, detach still knows what every machine was.
	// The owner's file is written first, and holds only what this run
	// vouches for.
	recordFile := filepath.Join(dir, FileRecord)
	if ownersManifest != nil {
		fd, err := os.OpenFile(recordFile, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return fmt.Errorf("%s cannot be created; nothing is overwritten. %s", recordFile, noMachine)
		}
		_, werr := fd.Write(ownersManifest)
		if cerr := fd.Close(); werr != nil || cerr != nil {
			return fmt.Errorf("%s cannot be written. %s", recordFile, noMachine)
		}
	}
	// Not forced: a record someone else wrote into is not written over.
	if _, err := a.kubectl(ctx, recordManifest, applyArgs(false, "-")...); err != nil {
		return fmt.Errorf("%w. %s", err, noMachine)
	}
	switch {
	case old == nil:
		fmt.Fprintf(w, "recorded what Talos API access from Kubernetes was on every control plane machine (ConfigMap %s/%s; your own copy is %s)\n", Namespace, RecordConfigMap, FileRecord)
	case recordWas == string(recordNow):
		fmt.Fprintf(w, "the record of an earlier attach is kept as it was (ConfigMap %s/%s): what the machines were before that attach stays the truth\n", Namespace, RecordConfigMap)
	default:
		fmt.Fprintf(w, "the record of an earlier attach was brought up to date (ConfigMap %s/%s): what it says of a machine that is still as that attach left it is kept\n", Namespace, RecordConfigMap)
	}
	switch {
	case ownersManifest == nil:
		fmt.Fprintf(w, "no %s was written: this run found no machine without attach's form, and so has nothing of its own to say of one\n", FileRecord)
	case old != nil:
		fmt.Fprintf(w, "%s was written for the machines this run itself read and decided about. Keep it together with the %s of every earlier attach: detach takes them all\n", FileRecord, FileRecord)
	}
	if len(notSeen) > 0 {
		fmt.Fprintf(a.notices(w), "NOT A CONTROL PLANE NODE OF THIS CLUSTER NOW: %s. This run read and changed nothing there; what the record of the earlier attach says of it is kept, so that detach can put it back if it returns\n", strings.Join(notSeen, ", "))
	}
	if len(notKept) > 0 {
		fmt.Fprintf(a.notices(w), "NO LONGER IN THE RECORD: %s. These are no control plane nodes of this cluster now, and the record holds %d machines. Should one return as it was, the %s of the attach that switched it on says what it held before: keep that file. Detach does not change such a machine by itself: it names it, prints the patch and exits with 1\n", strings.Join(notKept, ", "), maxRecordMachines, FileRecord)
	}
	if len(notVouched) > 0 {
		fmt.Fprintf(a.notices(w), "NOT IN THE %s OF THIS RUN: %s. Such a machine already held exactly what attach writes, and this run did not switch it on: what it held before that is nothing this run read, and the record in the cluster can be edited in the cluster. Nothing about it is written into your file. Detach changes such a machine back only with the %s of the attach that switched it on; without that file detach leaves it, prints the patch and exits with 1\n",
			FileRecord, strings.Join(notVouched, ", "), FileRecord)
	}

	// What bounds the agent comes before the first machine is changed, with
	// force, so that no failure further down leaves an earlier, wider Role
	// in place, and so that a cluster in which the agent cannot be bounded
	// never gets the Talos feature from this run.
	if _, err := a.kubectl(ctx, bounds, applyArgs(true, "-")...); err != nil {
		return fmt.Errorf("applying the agent's ServiceAccount, Roles, RoleBindings and NetworkPolicy from %s: %w. %s", FileAgent, err, noMachine)
	}
	// Read back: a forced apply leaves what the file does not name.
	back, err := a.readNamespace(ctx)
	if err != nil {
		return fmt.Errorf("reading back what bounds the agent: %w. %s", err, noMachine)
	}
	outside, err := a.readOutside(ctx)
	if err != nil {
		return fmt.Errorf("reading back what bounds the agent in %s: %w. %s", OutsideNamespace, err, noMachine)
	}
	if err := checkBounds(bounds, append(append([]Entry{}, back.Entries...), outside...)); err != nil {
		return fmt.Errorf("%w. %s", err, noMachine)
	}
	fmt.Fprintf(w, "applied the agent's ServiceAccount, Roles, RoleBindings and NetworkPolicy from %s, taking their fields from whoever wrote them before, and read them back: each holds what the file says and nothing else\n", FileAgent)

	// Until its Roles were forced, an agent of an earlier attach may have
	// been able to create what it keeps. From here on it cannot: what is
	// there now is looked at once more: without a record, and with no
	// agent Deployment to say whose its identity is.
	if _, err := a.agentsObjects(ctx, back.Entries, old != nil, agentIn(back.Entries)); err != nil {
		return fmt.Errorf("%w. %s", err, noMachine)
	}

	// Asked of the cluster, not read from the manifest: whatever Roles and
	// bindings are in force now, the agent's account must not be able to
	// create.
	for _, q := range createRefused {
		may, err := a.agentMay(ctx, "create", q.group, q.resource)
		if err != nil {
			return fmt.Errorf("asking the cluster whether the agent's account may create %s in %s: %w. Attach does not go on without that answer; to ask, your own account needs the right to create subjectaccessreviews.authorization.k8s.io. The namespace, the record and what bounds the agent were applied. %s", q.resource, Namespace, err, noMachine)
		}
		if may {
			return fmt.Errorf("the agent's account (ServiceAccount %s/%s) may still create %s in %s after its Roles were applied: something other than what attach writes gives it that right (a RoleBinding or a ClusterRoleBinding that names it, or a group it is in). With it the agent could leave objects the attach inventory does not list. Find it (%s) and remove it, then run attach again. %s",
				Namespace, AgentName, q.resource, Namespace, a.command("get", "rolebindings.v1.rbac.authorization.k8s.io,clusterrolebindings.v1.rbac.authorization.k8s.io", "--all-namespaces", "-o", "wide"), noMachine)
		}
	}
	fmt.Fprintf(w, "asked the cluster: the agent's account may not create Secrets or Leases in %s\n", Namespace)
	if err := a.refuseDrainRights(ctx, "The namespace, the record and what bounds the agent were applied. "+noMachine); err != nil {
		return err
	}
	fmt.Fprintln(w, "asked the cluster: the agent's account may not patch Nodes, evict Pods or create ClusterRoleBindings")

	for _, d := range decisions {
		if d.Change == nil {
			continue
		}
		if err := a.applyChange(ctx, d.Node.Address, d.Change); err != nil {
			var changed *featureChangedError
			if errors.As(err, &changed) {
				return fmt.Errorf("%w; run attach again, which decides on what is there now. The record of attach was written before the machines are changed and names this one as switched on by attach: a detach by it switches the feature off there when it finds it exactly as attach writes it. %s", err, notStarted)
			}
			return fmt.Errorf("%w. %s", err, notStarted)
		}
		if err := a.waitFeature(ctx, d.Node, d.Change.To); err != nil {
			return fmt.Errorf("%w. %s", err, notStarted)
		}
		fmt.Fprintf(w, "switched on Talos API access from Kubernetes on %s, without a reboot (before: %s)\n", d.Node.Address, d.Found)
	}

	// Talos creates its kind for ServiceAccounts after the change.
	if err := poll(ctx, "Talos has created the kind "+RemainCRD, func() (bool, error) { return a.crdExists(ctx) }); err != nil {
		return fmt.Errorf("%w. %s", err, notStarted)
	}
	a.progress(StepTalosAccessOn)
	if _, err := a.kubectl(ctx, nil, "wait", "--for=condition=Established", "--timeout=120s",
		crdResource+"/"+RemainCRD); err != nil {
		return fmt.Errorf("%w. %s", err, notStarted)
	}

	from := tokenFrom
	// The Secret holds the checked value, given to Feed, never on a
	// command line and never in a file.
	secret := m.token.secretManifest()
	err = feeder.Feed(ctx, a.kubectlBin(),
		a.kubectlArgs("apply", "--server-side", "--field-manager="+FieldManager, "-f", "-"), secret)
	clear(secret)
	if err != nil {
		return fmt.Errorf("creating the Secret %s from %s: %w. %s", JoinTokenSecret, from, err, notStarted)
	}
	fmt.Fprintf(w, "created the Secret %s/%s from %s\n", Namespace, JoinTokenSecret, from)

	// What the agent keeps and what it is given, without force. kubectl goes
	// on to the next object when one is refused, and fails at the end: the
	// agent is not started then.
	if _, err := a.kubectl(ctx, rest, applyArgs(false, "-")...); err != nil {
		return fmt.Errorf("applying the Secrets and the Lease the agent writes into, the hub's CA and the Talos ServiceAccount from %s, without force: %w. Where the message names a conflict, someone else wrote that field: attach does not take it over. %s", FileAgent, err, notStarted)
	}
	fmt.Fprintf(w, "applied what the agent keeps and is given from %s: its two Secrets and its Lease, the hub's CA, the Talos ServiceAccount\n", FileAgent)
	for _, line := range kept {
		fmt.Fprintln(w, line)
	}

	// Talos answers the Talos ServiceAccount with a Secret: the sign that
	// the cluster lets the agent in. Only its name is asked for.
	err = poll(ctx, "Talos has issued the agent's certificate (Secret "+TalosServiceAccount+")", func() (bool, error) {
		return a.exists(ctx, "secret/"+TalosServiceAccount, secretsResource, TalosServiceAccount, "--namespace", Namespace)
	})
	if err != nil {
		return fmt.Errorf("%w. %s", err, notStarted)
	}
	fmt.Fprintf(w, "Talos issued the agent's certificate (Secret %s/%s)\n", Namespace, TalosServiceAccount)

	// The agent, last: everything it runs with and is bound by is there.
	if _, err := a.kubectl(ctx, deployment, applyArgs(false, "-")...); err != nil {
		return fmt.Errorf("applying the agent's Deployment from %s, without force: %w. Where the message names a conflict, someone else wrote that field: attach does not take it over. %s", FileAgent, err, notStarted)
	}
	fmt.Fprintf(w, "applied the agent's Deployment from %s\n", FileAgent)
	a.progress(StepManifestApplied)
	// Said again at the end, where it is read.
	for _, d := range decisions {
		if d.Unproven {
			fmt.Fprint(a.notices(w), "\n"+unprovenNotice(d.Node))
		}
	}
	return nil
}

// agentIn reports whether the listed entries hold the agent's Deployment
// of attach's.
func agentIn(entries []Entry) bool {
	for _, e := range entries {
		if e.is(Objects[0]) {
			return true
		}
	}
	return false
}

// agentsObjects looks at the objects the agent writes into, as the
// namespace was listed. With a record of an earlier attach, one that
// carries something is kept, and a line says so. Without a record, one that
// carries anything at all is refused: content, a finalizer, an owner
// reference, an annotation. The agent's identity for a hub that carries
// something is refused as well when no agent Deployment is there to say
// whose it is (agentThere): a detach cut after its first step leaves it
// so, and an agent of another record started over it enrols with neither.
func (a *Access) agentsObjects(ctx context.Context, entries []Entry, recorded, agentThere bool) (kept []string, err error) {
	for _, o := range agentKeeps() {
		var found *Entry
		for i := range entries {
			if entries[i].is(o) {
				found = &entries[i]
			}
		}
		if found == nil {
			continue
		}
		what, err := a.holds(ctx, *found)
		if err != nil {
			return nil, err
		}
		if what == "" {
			continue
		}
		if recorded && !agentThere && o.Kind == "Secret" && o.Name == LinkSecret {
			t, err := target(*found)
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%s is kept by an earlier attach (%s) and no agent Deployment is in the cluster to say whose identity for a hub it is: a detach that did not finish leaves it so, and an agent started over another record's identity enrols with neither. Finish the detach (\"minosctl detach\") and attach again; or, if it is this record's identity, put the agent back (kubectl apply agent.yaml of the earlier attach) and attach again. Deleting it (%s) works too, but then attach needs a join token or link that was not used",
				o.ref(), what, a.command(append([]string{"delete"}, t...)...))
		}
		if !recorded {
			t, err := target(*found)
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%s is already in the cluster and %s, and no record of an earlier \"attach --apply\" is there to say that it is the agent's: attach creates this object empty and does not take over one that carries anything. Delete it (%s), or run \"minosctl detach\" first; then attach again",
				o.ref(), what, a.command(append([]string{"delete"}, t...)...))
		}
		kept = append(kept, fmt.Sprintf("kept %s as it is: %s, the record says that this cluster was attached before, and attach does not write over what the agent wrote", o.ref(), what))
	}
	return kept, nil
}

// withImportSetting is the agent's Deployment with its one setting of
// config imports, as attach writes it, set to setting.
func withImportSetting(deployment []byte, setting string) ([]byte, error) {
	args := map[string][]byte{
		ConfigImportAllowed:   []byte(`- "--config-import=allowed"`),
		ConfigImportForbidden: []byte(`- "--config-import=forbidden"`),
	}
	want, ok := args[setting]
	if !ok {
		return nil, fmt.Errorf("%q is not a setting of config imports (%s or %s)", setting, ConfigImportAllowed, ConfigImportForbidden)
	}
	var found [][]byte
	for _, arg := range [][]byte{args[ConfigImportAllowed], args[ConfigImportForbidden]} {
		if n := bytes.Count(deployment, arg); n > 0 {
			found = append(found, arg)
			if n > 1 {
				found = append(found, arg)
			}
		}
	}
	if len(found) != 1 {
		return nil, errors.New("the agent's Deployment does not name its setting of config imports once, as attach writes it")
	}
	// The argument is one of the two written above, never the caller's
	// text.
	return bytes.Replace(deployment, found[0], want, 1), nil
}

// progress tells Progress a step, when it is set.
func (a *Access) progress(step string) {
	if a.Progress != nil {
		a.Progress(step)
	}
}
