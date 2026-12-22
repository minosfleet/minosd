package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// The switch of the agent's mode, done by minosctl in the owner's cluster
// with the owner's kubeconfig. On: what manage.yaml holds (the Role and
// RoleBinding minosd-agent-manage, which let the agent create Events in its
// namespace and get and patch its own Deployment by its name, so that it
// can change the image of its own container to the hub's manage image when
// the owner asks through the hub; the objects of ClusterWide, which let it
// drain and upgrade machines and sync the bootstrap manifests; and the
// agent's Deployment with the manage image and --mode=manage). Off: those
// six objects deleted by name, and the Deployment as agent.yaml writes it.
// The hub has no part in it.
//
// The Deployment is written again from this minosctl's templates with the
// hub address and the cluster id the running Deployment holds, the cluster
// id checked against the one given, and the image given: an image is pinned
// by digest, and the digest of one mode's image cannot be told from the
// other's, so the image is always named by the owner.

// checkKube refuses an Access that would let the Kubernetes client pick a
// file on its own; the switch needs no talosconfig.
func (a *Access) checkKube() error {
	if a.Kubeconfig == "" || a.KubeContext == "" {
		return errors.New("--kubeconfig and --kube-context are both required: the cluster is always named, never taken from a default")
	}
	if fi, err := os.Stat(a.Kubeconfig); err != nil || !fi.Mode().IsRegular() {
		return fmt.Errorf("%s is not a readable file", a.Kubeconfig)
	}
	if a.Runner == nil {
		return errors.New("attach: no runner")
	}
	return nil
}

// runningAgent is what the switch reads of the agent's Deployment.
type runningAgent struct {
	clusterID, hubURL, image string
	manage                   bool
	// configImport is the setting of config imports the Deployment says;
	// "" when it says none (an earlier attach).
	configImport string
	// toleratesCordon says that its pod tolerates a cordoned node, as the
	// manage mode's does; toleratesControlPlane that it tolerates a control
	// plane's taint, as the pod of both modes does; otherTolerations that it
	// tolerates anything else.
	toleratesCordon, toleratesControlPlane, otherTolerations bool
}

// cordonTaint is the taint of a cordoned node, which the manage mode's pod
// tolerates; controlPlaneTaint the taint of a control plane, which the pod
// of both modes tolerates.
const (
	cordonTaint       = "node.kubernetes.io/unschedulable"
	controlPlaneTaint = "node-role.kubernetes.io/control-plane"
)

// readRunningAgent reads the agent's Deployment: it must be attach's (its
// mark), have one container, and name one cluster id and one hub address of
// the forms attach writes.
func (a *Access) readRunningAgent(ctx context.Context) (*runningAgent, error) {
	out, err := a.kubectl(ctx, nil, "get", "deployments.v1.apps", AgentName, "--namespace", Namespace, "--ignore-not-found", "-o", "json")
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return nil, fmt.Errorf("the agent's Deployment %s/%s is not in the cluster: attach the cluster first", Namespace, AgentName)
	}
	var d struct {
		Kind     string     `json:"kind"`
		Metadata objectMeta `json:"metadata"`
		Spec     struct {
			Template struct {
				Spec struct {
					Containers []struct {
						Image string   `json:"image"`
						Args  []string `json:"args"`
					} `json:"containers"`
					Tolerations []struct {
						Key, Operator, Value, Effect string
					} `json:"tolerations"`
				} `json:"spec"`
			} `json:"template"`
		} `json:"spec"`
	}
	if err := decodeOne(out, &d); err != nil || d.Kind != "Deployment" || d.Metadata.Name != AgentName || d.Metadata.Namespace != Namespace {
		return nil, errAnswer("the agent's Deployment")
	}
	if d.Metadata.Labels[LabelManagedBy] != ManagedBy {
		return nil, fmt.Errorf("the Deployment %s/%s does not carry attach's mark (%s=%s): it is not attach's, and the mode is not switched on it", Namespace, AgentName, LabelManagedBy, ManagedBy)
	}
	if d.Metadata.DeletionTimestamp != nil {
		return nil, fmt.Errorf("the agent's Deployment %s/%s is being deleted", Namespace, AgentName)
	}
	if len(d.Spec.Template.Spec.Containers) != 1 {
		return nil, errors.New("the agent's Deployment does not hold the one container attach writes")
	}
	c := d.Spec.Template.Spec.Containers[0]
	r := &runningAgent{image: c.Image}
	for _, tol := range d.Spec.Template.Spec.Tolerations {
		switch {
		case tol.Operator != "Exists" || tol.Value != "" || tol.Effect != "NoSchedule":
			r.otherTolerations = true
		case tol.Key == cordonTaint && !r.toleratesCordon:
			r.toleratesCordon = true
		case tol.Key == controlPlaneTaint && !r.toleratesControlPlane:
			r.toleratesControlPlane = true
		default:
			r.otherTolerations = true
		}
	}
	for _, arg := range c.Args {
		switch {
		case strings.HasPrefix(arg, "--cluster-id="):
			if r.clusterID != "" {
				return nil, errors.New("the agent's Deployment names its cluster id twice")
			}
			r.clusterID = strings.TrimPrefix(arg, "--cluster-id=")
		case strings.HasPrefix(arg, "--hub-url="):
			if r.hubURL != "" {
				return nil, errors.New("the agent's Deployment names the hub's address twice")
			}
			r.hubURL = strings.TrimPrefix(arg, "--hub-url=")
		case arg == "--mode=manage":
			r.manage = true
		case strings.TrimLeft(arg, "-") == "config-import" || (strings.HasPrefix(strings.TrimLeft(arg, "-"), "config-import=") && !strings.HasPrefix(arg, "--config-import=")):
			// A form the agent's flags take and attach does not write
			// ("-config-import=x", or the value as the next argument):
			// read as unset it would be written over with allowed.
			return nil, errors.New("the agent's Deployment names its setting of config imports in a form attach does not write (write --config-import=allowed or --config-import=forbidden)")
		case strings.HasPrefix(arg, "--config-import="):
			v := strings.TrimPrefix(arg, "--config-import=")
			if r.configImport != "" || (v != ConfigImportAllowed && v != ConfigImportForbidden) {
				return nil, errors.New("the agent's Deployment names a setting of config imports that attach does not write, or names it twice")
			}
			r.configImport = v
		}
	}
	if !clusterIDRE.MatchString(r.clusterID) {
		return nil, errors.New("the agent's Deployment names no cluster id of the form attach writes")
	}
	u, err := normaliseHubURL(r.hubURL)
	if err != nil {
		return nil, errors.New("the agent's Deployment names no hub address of the form attach writes")
	}
	r.hubURL = u
	return r, nil
}

// renderMode returns what the switch applies: for the manage mode, the
// Role, RoleBinding, ClusterRole and ClusterRoleBinding of manage.yaml and
// its Deployment; for the observe
// mode, the Deployment of agent.yaml alone.
func renderMode(clusterID, hubURL, image string, manage bool, configImport string) (rbac, deployment []byte, err error) {
	if len(image) > 512 || !imageRE.MatchString(image) {
		return nil, nil, errors.New("the agent's image must be pinned by digest: registry/name[:tag]@sha256:<64 hex digits>, in lower case")
	}
	m := &material{ClusterID: clusterID, HubURL: hubURL, AgentImage: image, AgentManageImage: image, ConfigImport: configImport}
	if !manage {
		t, err := newTemplate("observe", []byte(`{{template "deployment" .}}`))
		if err != nil {
			return nil, nil, err
		}
		var b bytes.Buffer
		if err := t.Execute(&b, m); err != nil {
			return nil, nil, fmt.Errorf("attach: the Deployment: %w", err)
		}
		return nil, b.Bytes(), nil
	}
	all, err := renderTemplate("manage.yaml.tmpl", m.manage())
	if err != nil {
		return nil, nil, err
	}
	bounds, rest, dep, err := splitAgentManifest(all)
	if err != nil {
		return nil, nil, err
	}
	if len(rest) != 0 || len(bounds) == 0 || len(dep) == 0 {
		return nil, nil, errors.New("attach: manage.yaml does not hold the Role, the RoleBinding, the ClusterRole, the ClusterRoleBinding and the Deployment")
	}
	return bounds, dep, nil
}

// renderManageOff renders manage-off.yaml for the cluster: the manage
// mode's six objects emptied, then the observe Deployment with image.
func renderManageOff(clusterID, hubURL, image, configImport string) ([]byte, error) {
	if len(image) > 512 || !imageRE.MatchString(image) {
		return nil, errors.New("the agent's observe image must be pinned by digest: registry/name[:tag]@sha256:<64 hex digits>, in lower case")
	}
	return renderTemplate("manage-off.yaml.tmpl", &material{ClusterID: clusterID, HubURL: hubURL, AgentImage: image, ConfigImport: configImport})
}

// SwitchMode switches the agent of the cluster to the manage mode (manage)
// or back to the observe mode, with image as the agent's image of that
// mode. It reads first, says the plan to a.Confirm, and changes nothing
// unless that says yes.
func (a *Access) SwitchMode(ctx context.Context, manage bool, clusterID, image string, w io.Writer) error {
	if err := a.checkKube(); err != nil {
		return err
	}
	st, err := a.readNamespace(ctx)
	if err != nil {
		return err
	}
	switch {
	case !st.Exists:
		if cw, err := a.readClusterWide(ctx); err == nil && len(cw) > 0 {
			return fmt.Errorf("the namespace %s is not in the cluster, and %s is: an object of the manage mode's name (a detach of an earlier minosctl leaves attach's). \"minosctl detach\" removes it, also without the namespace, when it carries attach's mark; or delete it yourself, only with the mark (%s). Nothing was changed",
				Namespace, cw[0].ref(), a.deleteManageRights())
		}
		return fmt.Errorf("the namespace %s is not in the cluster: attach the cluster first. Nothing was changed", Namespace)
	case !st.Labeled:
		return fmt.Errorf("the namespace %s does not carry the label %s=%s: attach did not create it. Nothing was changed", Namespace, LabelPartOf, PartOf)
	case st.Terminating:
		return fmt.Errorf("the namespace %s is being deleted. Nothing was changed", Namespace)
	}
	agent, err := a.readRunningAgent(ctx)
	if err != nil {
		return fmt.Errorf("%w. Nothing was changed", err)
	}
	if agent.clusterID != clusterID {
		return fmt.Errorf("the agent in this cluster was started for the cluster %s, not %s: check --kube-context and --cluster-id. Nothing was changed", agent.clusterID, clusterID)
	}
	// The owner's setting of config imports goes with the switch as the
	// Deployment says it.
	rbac, deployment, err := renderMode(clusterID, agent.hubURL, image, manage, agent.configImport)
	if err != nil {
		return err
	}
	var off []byte
	if manage && a.OffImage != "" {
		if off, err = renderManageOff(clusterID, agent.hubURL, a.OffImage, agent.configImport); err != nil {
			return err
		}
	}

	// The manage mode's Role and RoleBinding as they are now: one of their
	// names without attach's mark is not attach's, and is not touched.
	var manageObjs []Object
	for _, o := range Objects {
		if o.Name == ManageRBAC {
			manageObjs = append(manageObjs, o)
		}
	}
	found := map[string]Entry{}
	for _, e := range st.Entries {
		for _, o := range manageObjs {
			if e.is(o) {
				if !e.marked() {
					return fmt.Errorf("%s is in the cluster without attach's mark (%s=%s): it is not attach's, and the mode is not switched over it. Nothing was changed", e.ref(), LabelManagedBy, ManagedBy)
				}
				if e.Terminating {
					return fmt.Errorf("%s is being deleted. Nothing was changed", e.ref())
				}
				found[rbacKey(o.Namespace, o.Kind)] = e
			}
		}
	}
	// The manage mode's objects outside its namespace, likewise.
	clusterWide, err := a.readClusterWide(ctx)
	if err != nil {
		return fmt.Errorf("reading the manage mode's ClusterRole, ClusterRoleBinding, and Role and RoleBinding in %s: %w. Nothing was changed", OutsideNamespace, err)
	}
	for _, e := range clusterWide {
		o, ok := clusterWideOf(e)
		if !ok {
			continue
		}
		t, _ := clusterWideTarget(e)
		byHand := fmt.Sprintf(" The way back by hand: look at it (%s); delete the manage mode's rights that carry attach's mark (%s), then apply agent.yaml (%s). Those commands never delete an object without the mark",
			a.command(append(append([]string{"get"}, t...), "-o", "yaml")...),
			a.deleteManageRights(),
			a.command("apply", "--server-side", "--field-manager="+FieldManager, "-f", FileAgent))
		if !e.marked() {
			return fmt.Errorf("%s is in the cluster without attach's mark (%s=%s): it is not attach's, and the mode is not switched over it. Nothing was changed.%s", e.ref(), LabelManagedBy, ManagedBy, byHand)
		}
		if e.Terminating {
			return fmt.Errorf("%s is being deleted: something holds it (a finalizer). Nothing was changed.%s", e.ref(), byHand)
		}
		found[rbacKey(o.Namespace, o.Kind)] = e
	}

	plan := &ChangePlan{What: "the switch to the observe mode"}
	if manage {
		plan.What = "the switch to the manage mode"
		// A binding names its role: the role goes first.
		all := append(append([]Object{}, manageObjs...), ClusterWide...)
		for _, kind := range []string{"Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding"} {
			for _, o := range all {
				if o.Kind == kind {
					_, there := found[rbacKey(o.Namespace, o.Kind)]
					plan.Objects = append(plan.Objects, objectChanges([]Object{o}, func(Object) bool { return there })...)
				}
			}
		}
	} else {
		// RoleBinding, Role, then outside the namespace the bindings first.
		for _, o := range append(append([]Object{}, manageObjs...), ClusterWide...) {
			if _, there := found[rbacKey(o.Namespace, o.Kind)]; there {
				plan.Objects = append(plan.Objects, ObjectChange{Verb: "delete", APIVersion: o.APIVersion, Kind: o.Kind, Namespace: o.Namespace, Name: o.Name})
			}
		}
	}
	plan.Objects = append(plan.Objects, ObjectChange{Verb: "update", APIVersion: Objects[0].APIVersion, Kind: Objects[0].Kind, Namespace: Namespace, Name: AgentName})
	mode := "observe"
	if manage {
		mode = "manage"
	}
	plan.Notes = append(plan.Notes, fmt.Sprintf("The agent's Deployment is written as this minosctl writes it for the %s mode, with the image %s, the cluster %s and the hub %s (from the running Deployment). No Talos configuration is changed.", mode, image, clusterID, agent.hubURL))
	plan.Notes = append(plan.Notes, fmt.Sprintf("Then it waits, at most %s, until every pod of the agent runs the Deployment written here and no pod of the earlier one is left; until then the switch is not done.", rolloutBound(a.RolloutWait)))
	if manage {
		plan.Notes = append(plan.Notes, manageOnControlPlanes, manageGrant)
		plan.Texts = append(plan.Texts, PlanText{Name: "the manage mode's Roles, RoleBindings, ClusterRole and ClusterRoleBinding", Body: rbac})
	}
	plan.Texts = append(plan.Texts, PlanText{Name: "the agent's Deployment", Body: deployment})
	if a.Confirm != nil {
		if err := a.Confirm(plan); err != nil {
			return err
		}
	}

	apply := func(manifest []byte) error {
		_, err := a.kubectl(ctx, manifest, "apply", "--server-side", "--field-manager="+FieldManager, "--force-conflicts", "-f", "-")
		return err
	}
	// undoRights takes back the manage mode's rights this run created, when
	// the agent's Deployment is not known to run the manage mode as asked;
	// the error says what the Deployment holds now, as read.
	var undoRights func(cause error, deployment string) error
	if manage {
		agentMode := "observe"
		if agent.manage {
			agentMode = "manage"
		}
		// The way back first: from the first right applied on, something
		// may be left to take back, also when the switch fails.
		if off != nil && a.OffReady != nil {
			if err := a.OffReady(off); err != nil {
				return fmt.Errorf("%w. Nothing was changed", err)
			}
		}
		if undoRights, err = a.manageOn(ctx, rbac, agentMode, w); err != nil {
			return err
		}
	} else {
		for _, o := range manageObjs {
			e, there := found[rbacKey(o.Namespace, o.Kind)]
			if !there {
				continue
			}
			if err := a.removeObject(ctx, e, w); err != nil {
				return fmt.Errorf("deleting %s: %w. The agent's Deployment was not changed: the agent stays in the manage mode, and what of the manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding was not deleted remains. Run \"minosctl manage off\" again", o.ref(), err)
			}
			fmt.Fprintf(w, "deleted %s\n", o.ref())
		}
		for _, o := range ClusterWide {
			e, there := found[rbacKey(o.Namespace, o.Kind)]
			if !there {
				continue
			}
			if err := a.removeClusterWide(ctx, e); err != nil {
				return fmt.Errorf("deleting %s: %w. The agent's Deployment was not changed: the agent stays in the manage mode, and what of the manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding was not deleted remains. Run \"minosctl manage off\" again", o.ref(), err)
			}
			fmt.Fprintf(w, "deleted %s\n", o.ref())
		}
	}
	if err := apply(deployment); err != nil {
		if manage {
			now, rerr := a.readRunningAgent(ctx)
			return undoRights(fmt.Errorf("applying the agent's Deployment for the manage mode: %w", err), agentNow(now, rerr))
		}
		return fmt.Errorf("applying the agent's Deployment for the observe mode: %w. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding are deleted, and the agent still runs the manage image, now without its rights: run \"minosctl manage off\" again", err)
	}
	now, err := a.readRunningAgent(ctx)
	if err != nil {
		if manage {
			// Whether the agent runs the manage mode is not known: its
			// rights are not left behind on a guess.
			return undoRights(fmt.Errorf("reading back the agent's Deployment: %w", err), agentNow(nil, err))
		}
		return fmt.Errorf("reading back the agent's Deployment: %w", err)
	}
	if now.image != image || now.manage != manage || now.clusterID != clusterID {
		if manage {
			return undoRights(errors.New("the agent's Deployment was applied for the manage mode, and read back it does not say so (its image or its mode differs)"), agentNow(now, nil))
		}
		return fmt.Errorf("the agent's Deployment was applied for the %s mode, and read back it does not say so (its image or its mode differs): look at it", mode)
	}
	// The pod of both modes tolerates a control plane's taint; the manage
	// mode's also a cordoned node, the observe mode's not: one left behind
	// would let the observe agent sit on a node someone cordoned.
	var tolerations error
	if now.toleratesCordon != manage || !now.toleratesControlPlane || now.otherTolerations {
		tolerations = fmt.Errorf("the agent's Deployment was applied for the %s mode, and read back its pod's tolerations are not that mode's (both modes tolerate %s, the manage mode also %s, and nothing else): look at it", mode, controlPlaneTaint, cordonTaint)
		if manage {
			return undoRights(tolerations, agentNow(now, nil))
		}
	} else {
		fmt.Fprintf(w, "applied the agent's Deployment for the %s mode, with the image %s, and read it back\n", mode, image)
	}
	if manage {
		// The switch is done only when the pods run what it wrote; until
		// then a pod of the observe mode may hold the agent's Lease.
		return a.waitRollout(ctx, mode, "The manage mode's rights are granted and the agent's Deployment is written for the manage mode; until its pods run, the agent may still run the observe mode, or not run at all. \"minosctl manage off\" takes the rights back", w)
	}
	// Until every pod runs the observe template, a pod of the manage mode
	// may still hold the agent's Lease: the switch is not done before.
	rolled := a.waitRollout(ctx, mode, "The manage mode's rights are deleted and the agent's Deployment is written for the observe mode. A pod of the manage mode that is left holds none of those rights, and an agent of this release in it stops acting in the manage mode within about 30 seconds of reading its Deployment changed and gives the agent's Lease up", w)
	// Nothing else may give the agent's account the manage mode's rights.
	// A grant found is said loudly, and the switch ends with an error; so
	// is a toleration left on the Deployment and a rollout not done, all
	// of them when several are found.
	runs := "The agent runs the observe image now"
	if rolled != nil {
		runs = "The agent's Deployment is written for the observe image"
	}
	if err := a.refuseDrainRights(ctx, runs+", and attach's Role, RoleBinding, ClusterRole and ClusterRoleBinding of the manage mode are deleted; the grant found is not attach's and was not touched"); err != nil {
		return errors.Join(tolerations, rolled, err)
	}
	fmt.Fprintln(w, "asked the cluster: the agent's account may not patch Nodes, evict Pods or create ClusterRoleBindings")
	return errors.Join(tolerations, rolled)
}

// agentNow says what the agent's Deployment holds, as read back: its
// image, its mode and its pod's tolerations, or that it is not known.
func agentNow(now *runningAgent, err error) string {
	if err != nil || now == nil {
		return "What the agent's Deployment holds now is not known: it could not be read back"
	}
	mode := "observe"
	if now.manage {
		mode = "manage"
	}
	tol := "tolerates nothing"
	switch {
	case now.otherTolerations:
		tol = "tolerates more than a control plane's taint and a cordoned node"
	case now.toleratesCordon && now.toleratesControlPlane:
		tol = "tolerates a control plane's taint and a cordoned node"
	case now.toleratesCordon:
		tol = "tolerates a cordoned node"
	case now.toleratesControlPlane:
		tol = "tolerates a control plane's taint"
	}
	return fmt.Sprintf("The agent's Deployment, read back, runs the image %s in the %s mode, and its pod %s", now.image, mode, tol)
}

// manageCreateRefused are the kinds of createRefused the agent's account
// must still not be able to create in its namespace in the manage mode:
// Secrets and Leases (the manage mode lets it create Secrets in
// kube-system alone, for the sync of the bootstrap manifests).
var manageCreateRefused = []struct{ group, resource string }{{"", "secrets"}, {"coordination.k8s.io", "leases"}}

// manageOnControlPlanes says where the manage agent may run.
const manageOnControlPlanes = "The agent's pods may run on control-plane nodes (they tolerate the control plane's taint and prefer those nodes), there too with the rights below."

// manageGrant is what the owner is told, before saying yes to the manage
// mode, of the rights it grants.
const manageGrant = "THE MANAGE MODE GRANTS RIGHTS CLOSE TO CLUSTER-ADMIN: besides changing the machines' configuration through Talos, the agent's account may write ClusterRoles and ClusterRoleBindings with escalate and bind (so it can grant itself any right), create, change and delete ConfigMaps, Secrets, ServiceAccounts, Services, Deployments and DaemonSets in kube-system and read any Secret there by its name, write CustomResourceDefinitions, patch every Node, and list, evict and delete any Pod (a delete passes by disruption budgets, which hold an eviction; the agent deletes only a Pod picked when an upgrade that paused on it is resumed). It needs them to drain machines and to end a Kubernetes upgrade with the bootstrap manifests as talosctl upgrade-k8s does. Whoever controls minosd can then change this cluster; \"minosctl manage off\" takes the rights back."

// rbacKey tells the manage mode's objects apart: by namespace (empty for
// attach's own and for a kind of no namespace) and kind.
func rbacKey(ns, kind string) string {
	if ns == Namespace {
		ns = ""
	}
	return ns + "/" + kind
}

// undoFor bounds the undo of a switch to the manage mode, which goes on
// after the switch itself was interrupted.
const undoFor = time.Minute

// restoreKeys are the manage mode's objects in the order an undo puts
// back those it changed: the roles first.
var restoreKeys = []string{"/Role", "/ClusterRole", OutsideNamespace + "/Role", "/RoleBinding", "/ClusterRoleBinding", OutsideNamespace + "/RoleBinding"}

// sameBody says whether two reads of an object hold the same fields.
func sameBody(a, b map[string]json.RawMessage) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		w, ok := b[k]
		if !ok {
			return false
		}
		var x, y any
		if json.Unmarshal(v, &x) != nil || json.Unmarshal(w, &y) != nil || !reflect.DeepEqual(x, y) {
			return false
		}
	}
	return true
}

// restore applies e as it was read: its labels and every field besides
// its kind and metadata, forced, so that the lists it holds (a role's
// rules, a binding's subjects) are what they were.
func (a *Access) restore(ctx context.Context, e Entry) error {
	ns := e.Namespace
	if ns == "" && (e.Kind == "Role" || e.Kind == "RoleBinding") {
		ns = Namespace
	}
	meta := map[string]any{"name": e.Name, "labels": e.Labels}
	if ns != "" {
		meta["namespace"] = ns
	}
	obj := map[string]any{"apiVersion": e.APIVersion, "kind": e.Kind, "metadata": meta}
	for k, v := range e.Body {
		obj[k] = v
	}
	// A list the object did not hold (read back, an empty list is no key)
	// is sent empty: the forced apply of this run set it, and an apply
	// that leaves it out would keep what this run set.
	list := map[string]string{"Role": "rules", "ClusterRole": "rules", "RoleBinding": "subjects", "ClusterRoleBinding": "subjects"}[e.Kind]
	if _, ok := obj[list]; list != "" && !ok {
		obj[list] = []any{}
	}
	doc, err := json.Marshal(obj)
	if err != nil {
		return err
	}
	_, err = a.kubectl(ctx, doc, "apply", "--server-side", "--field-manager="+FieldManager, "--force-conflicts", "-f", "-")
	return err
}

// manageKeys are the manage mode's objects in the order an undo deletes
// them: the bindings first.
var manageKeys = []string{"/RoleBinding", "/ClusterRoleBinding", OutsideNamespace + "/RoleBinding", "/Role", "/ClusterRole", OutsideNamespace + "/Role"}

// manageOn applies the manage mode's rights of rbac: first the Roles and
// the ClusterRole, read back and checked, then the bindings, read back and
// checked, so that no binding ever names a role that holds more than
// manage.yaml says; then it asks the cluster that the agent's account still
// may not create Secrets or Leases in its namespace. The six objects are
// read once more right before the first apply, after the owner's yes: when
// anything fails, only what this run created (absent then, and carrying
// attach's mark now) is asked to be deleted, the bindings first; what was
// there before stays, and the error says so. mode is the agent's mode,
// which stays as it was. It returns that undo, for a failure after it.
func (a *Access) manageOn(ctx context.Context, rbac []byte, mode string, w io.Writer) (func(cause error, deployment string) error, error) {
	roles, bindings, err := splitBindings(rbac)
	if err != nil {
		return nil, err
	}
	stays := fmt.Sprintf("The agent's Deployment was not changed: the agent stays in the %s mode", mode)
	var undoSaying func(cause error, stays string) error
	present := func(ctx context.Context) (map[string]Entry, error) {
		st, err := a.readNamespace(ctx)
		if err != nil {
			return nil, err
		}
		cw, err := a.readClusterWide(ctx)
		if err != nil {
			return nil, err
		}
		out := map[string]Entry{}
		for _, e := range st.Entries {
			if e.Name == ManageRBAC && e.APIVersion == "rbac.authorization.k8s.io/v1" && (e.Kind == "Role" || e.Kind == "RoleBinding") {
				out[rbacKey(e.Namespace, e.Kind)] = e
			}
		}
		for _, e := range cw {
			if _, ok := clusterWideOf(e); ok {
				out[rbacKey(e.Namespace, e.Kind)] = e
			}
		}
		return out, nil
	}
	before, err := present(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the manage mode's Roles, RoleBindings, ClusterRole and ClusterRoleBinding: %w. Nothing was changed", err)
	}
	undo := func(cause error) error {
		return undoSaying(cause, stays)
	}
	undoSaying = func(cause error, stays string) error {
		// What ended ctx, an interrupt or a deadline, does not keep the
		// rights this run created with the agent.
		if ctx.Err() != nil {
			fmt.Fprintf(a.notices(w), "Interrupted: taking back the rights this run gave the agent. This takes at most %s; let it end.\n", undoFor)
		}
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), undoFor)
		defer cancel()
		now, err := present(ctx)
		if err != nil {
			return fmt.Errorf("%v. %s. Whether this run created or changed any of the manage mode's rights could not be read, and none was deleted or put back: \"minosctl manage off\" takes them away", cause, stays)
		}
		var asked, left, kept, putBack, notBack []string
		// What was there before and this run changed (a manage mode of an
		// earlier minosctl, whose roles held fewer rules) is put back as
		// it was read before the first apply, the roles first, so that no
		// binding outlives the run naming the wider rules.
		for _, key := range restoreKeys {
			was, had := before[key]
			e, there := now[key]
			if !had || !there || sameBody(was.Body, e.Body) {
				continue
			}
			if err := a.restore(ctx, was); err != nil {
				notBack = append(notBack, e.ref())
			} else {
				putBack = append(putBack, e.ref())
			}
		}
		for _, key := range manageKeys {
			e, there := now[key]
			if !there {
				continue
			}
			if _, was := before[key]; was || !e.marked() {
				if !slices.Contains(putBack, e.ref()) && !slices.Contains(notBack, e.ref()) {
					kept = append(kept, e.ref())
				}
				continue
			}
			var t []string
			if _, outside := clusterWideOf(e); outside {
				t, err = clusterWideTarget(e)
			} else {
				t, err = target(e)
			}
			if err == nil {
				_, err = a.kubectl(ctx, nil, append(append([]string{"delete"}, t...), "--ignore-not-found", "--wait=false")...)
			}
			if err != nil {
				left = append(left, e.ref())
			} else {
				asked = append(asked, e.ref())
			}
		}
		msg := fmt.Sprintf("%v. %s", cause, stays)
		if len(asked) > 0 {
			msg += fmt.Sprintf(". What this run created was asked to be deleted again: %s", strings.Join(asked, ", "))
		}
		if len(left) > 0 {
			msg += fmt.Sprintf(". %s could not be asked to be deleted: \"minosctl manage off\" takes it away", strings.Join(left, ", "))
		}
		if len(putBack) > 0 {
			msg += fmt.Sprintf(". What this run changed was put back as it was before: %s", strings.Join(putBack, ", "))
		}
		if len(notBack) > 0 {
			msg += fmt.Sprintf(". %s was changed by this run and could not be put back: it holds the rules of this minosctl's manage.yaml; \"minosctl manage off\" takes it away", strings.Join(notBack, ", "))
		}
		if len(kept) > 0 {
			msg += fmt.Sprintf(". %s was there before this run, or is not attach's, and stays unchanged: \"minosctl manage off\" takes attach's away", strings.Join(kept, ", "))
		}
		return errors.New(msg)
	}
	apply := func(manifest []byte) error {
		_, err := a.kubectl(ctx, manifest, "apply", "--server-side", "--field-manager="+FieldManager, "--force-conflicts", "-f", "-")
		return err
	}
	check := func(manifest []byte) error {
		back, err := a.readNamespace(ctx)
		if err != nil {
			return fmt.Errorf("reading back the manage mode's Role and RoleBinding: %w", err)
		}
		backCluster, err := a.readClusterWide(ctx)
		if err != nil {
			return fmt.Errorf("reading back the manage mode's ClusterRole, ClusterRoleBinding, and Role and RoleBinding in %s: %w", OutsideNamespace, err)
		}
		return checkBounds(manifest, append(append([]Entry{}, back.Entries...), backCluster...))
	}
	for _, step := range []struct {
		manifest []byte
		what     string
	}{{roles, "Roles and ClusterRole"}, {bindings, "RoleBindings and ClusterRoleBinding"}} {
		if err := apply(step.manifest); err != nil {
			return nil, undo(fmt.Errorf("applying the manage mode's %s: %w", step.what, err))
		}
		if err := check(step.manifest); err != nil {
			return nil, undo(err)
		}
	}
	for _, q := range manageCreateRefused {
		may, err := a.agentMay(ctx, "create", q.group, q.resource)
		if err != nil {
			return nil, undo(fmt.Errorf("asking the cluster whether the agent's account may create %s in %s: %w", q.resource, Namespace, err))
		}
		if may {
			return nil, undo(fmt.Errorf("the agent's account may create %s in %s: something other than what attach writes gives it that right. Find it and remove it, then switch again", q.resource, Namespace))
		}
	}
	fmt.Fprintf(w, "applied the Roles %s/%s and %s/%s and the ClusterRole %s, then their bindings, and read each back: each holds what manage.yaml says and nothing else\n", Namespace, ManageRBAC, OutsideNamespace, ManageRBAC, ManageRBAC)
	return func(cause error, deployment string) error {
		return undoSaying(cause, deployment+". The manage mode's rights are not left to an agent not known to run the manage mode as asked: what this run created is taken back and what it changed put back. \"minosctl manage off\", or \"minosctl manage on\" again, settles the mode")
	}, nil
}

// splitBindings parts the manage mode's rights into the roles and the
// bindings, each a manifest of its own.
func splitBindings(rbac []byte) (roles, bindings []byte, err error) {
	var r, b bytes.Buffer
	for _, doc := range strings.Split("\n"+string(rbac), "\n---\n") {
		if strings.TrimSpace(doc) == "" || strings.TrimSpace(doc) == "---" {
			continue
		}
		var head struct {
			Kind string `yaml:"kind"`
		}
		if err := yaml.Unmarshal([]byte(doc), &head); err != nil {
			return nil, nil, errors.New("attach: the manage mode's rights cannot be read")
		}
		into := &r
		switch head.Kind {
		case "Role", "ClusterRole":
		case "RoleBinding", "ClusterRoleBinding":
			into = &b
		default:
			return nil, nil, errors.New("attach: the manage mode's rights hold another kind")
		}
		into.WriteString("---\n" + strings.TrimLeft(strings.TrimPrefix(doc, "---\n"), "\n") + "\n")
	}
	if r.Len() == 0 || b.Len() == 0 {
		return nil, nil, errors.New("attach: the manage mode's rights hold no role or no binding")
	}
	return r.Bytes(), b.Bytes(), nil
}
