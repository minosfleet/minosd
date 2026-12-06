package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"
)

// The switch of the agent's mode, done by minosctl in the owner's cluster
// with the owner's kubeconfig. On: what manage.yaml holds (the Role and
// RoleBinding minosd-agent-manage, which let the agent create Events in its
// namespace and get and patch its own Deployment by its name, so that it
// can change the image of its own container to the hub's manage image when
// the owner asks through the hub; the ClusterRole and ClusterRoleBinding
// minosd-agent-manage, which let it cordon, drain by eviction and uncordon
// the nodes of the machines an upgrade request reaches; and the agent's
// Deployment with the manage image and --mode=manage). Off: that Role,
// RoleBinding, ClusterRole and ClusterRoleBinding deleted by name, and the
// Deployment as agent.yaml writes it. The hub has no part in it.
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
	// toleratesCordon says that its pod tolerates a cordoned node, as the
	// manage mode's does; otherTolerations that it tolerates anything else.
	toleratesCordon, otherTolerations bool
}

// cordonTaint is the taint of a cordoned node, which the manage mode's pod
// tolerates.
const cordonTaint = "node.kubernetes.io/unschedulable"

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
		if tol.Key == cordonTaint && tol.Operator == "Exists" && tol.Value == "" && tol.Effect == "NoSchedule" {
			r.toleratesCordon = true
		} else {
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
func renderMode(clusterID, hubURL, image string, manage bool) (rbac, deployment []byte, err error) {
	if len(image) > 512 || !imageRE.MatchString(image) {
		return nil, nil, errors.New("the agent's image must be pinned by digest: registry/name[:tag]@sha256:<64 hex digits>, in lower case")
	}
	m := &material{ClusterID: clusterID, HubURL: hubURL, AgentImage: image, AgentManageImage: image}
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
	rbac, deployment, err := renderMode(clusterID, agent.hubURL, image, manage)
	if err != nil {
		return err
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
				found[o.Kind] = e
			}
		}
	}
	// The ClusterRole and ClusterRoleBinding of the manage mode, likewise.
	clusterWide, err := a.readClusterWide(ctx)
	if err != nil {
		return fmt.Errorf("reading the manage mode's ClusterRole and ClusterRoleBinding: %w. Nothing was changed", err)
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
		found[o.Kind] = e
	}

	plan := &ChangePlan{What: "the switch to the observe mode"}
	if manage {
		plan.What = "the switch to the manage mode"
		// A binding names its role: the role goes first.
		all := append(append([]Object{}, manageObjs...), ClusterWide...)
		for _, kind := range []string{"Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding"} {
			for _, o := range all {
				if o.Kind == kind {
					_, there := found[kind]
					plan.Objects = append(plan.Objects, objectChanges([]Object{o}, func(Object) bool { return there })...)
				}
			}
		}
	} else {
		// RoleBinding, Role, ClusterRoleBinding, ClusterRole.
		for _, o := range append(append([]Object{}, manageObjs...), ClusterWide...) {
			if _, there := found[o.Kind]; there {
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
	if manage {
		plan.Texts = append(plan.Texts, PlanText{Name: "the manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding", Body: rbac})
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
	if manage {
		agentMode := "observe"
		if agent.manage {
			agentMode = "manage"
		}
		if err := a.manageOn(ctx, rbac, agentMode, w); err != nil {
			return err
		}
	} else {
		for _, o := range manageObjs {
			e, there := found[o.Kind]
			if !there {
				continue
			}
			if err := a.removeObject(ctx, e, w); err != nil {
				return fmt.Errorf("deleting %s: %w. The agent's Deployment was not changed: the agent stays in the manage mode, and what of the manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding was not deleted remains. Run \"minosctl manage off\" again", o.ref(), err)
			}
			fmt.Fprintf(w, "deleted %s\n", o.ref())
		}
		for _, o := range ClusterWide {
			e, there := found[o.Kind]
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
			return fmt.Errorf("applying the agent's Deployment for the manage mode: %w. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding are in the cluster and the agent stays in the observe mode: run \"minosctl manage on\" again, or \"minosctl manage off\" to take them away", err)
		}
		return fmt.Errorf("applying the agent's Deployment for the observe mode: %w. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding are deleted, and the agent still runs the manage image, now without its rights: run \"minosctl manage off\" again", err)
	}
	now, err := a.readRunningAgent(ctx)
	if err != nil {
		return fmt.Errorf("reading back the agent's Deployment: %w", err)
	}
	if now.image != image || now.manage != manage || now.clusterID != clusterID {
		return fmt.Errorf("the agent's Deployment was applied for the %s mode, and read back it does not say so (its image or its mode differs): look at it", mode)
	}
	// The manage mode's pod tolerates a cordoned node, the observe mode's
	// nothing: one left behind would let the observe agent sit on a node
	// someone cordoned.
	var tolerations error
	if now.toleratesCordon != manage || now.otherTolerations {
		tolerations = fmt.Errorf("the agent's Deployment was applied for the %s mode, and read back its pod's tolerations are not that mode's (the manage mode tolerates only %s, the observe mode nothing): look at it", mode, cordonTaint)
		if manage {
			return tolerations
		}
	} else {
		fmt.Fprintf(w, "applied the agent's Deployment for the %s mode, with the image %s, and read it back\n", mode, image)
	}
	if !manage {
		// The observe agent runs now; nothing else may give its account the
		// manage mode's rights. A grant found is said loudly, and the
		// switch ends with an error; so is a toleration left on the
		// Deployment, both when both are found.
		if err := a.refuseDrainRights(ctx, "The agent runs the observe image now, and attach's Role, RoleBinding, ClusterRole and ClusterRoleBinding of the manage mode are deleted; the grant found is not attach's and was not touched"); err != nil {
			return errors.Join(tolerations, err)
		}
		fmt.Fprintln(w, "asked the cluster: the agent's account may not patch Nodes, evict Pods or create ClusterRoleBindings")
	}
	return tolerations
}

// manageCreateRefused are the kinds of createRefused the agent's account
// must still not be able to create in its namespace in the manage mode:
// Leases. Secrets it may: the manage mode's ClusterRole lets it create
// them in every namespace, for the sync of the bootstrap manifests.
var manageCreateRefused = []struct{ group, resource string }{{"coordination.k8s.io", "leases"}}

// manageOn applies the manage mode's rights of rbac: first the Role and
// the ClusterRole, read back and checked, then the bindings, read back and
// checked, so that no binding ever names a role that holds more than
// manage.yaml says; then it asks the cluster that the agent's account still
// may not create Leases (Secrets it may, through the ClusterRole). The four objects are read once more
// right before the first apply, after the owner's yes: when anything
// fails, only what this run created (absent then, and carrying attach's
// mark now) is asked to be deleted, the bindings first; what was there
// before stays, and the error says so. mode is the agent's mode, which
// stays as it was.
func (a *Access) manageOn(ctx context.Context, rbac []byte, mode string, w io.Writer) error {
	roles, bindings, err := splitBindings(rbac)
	if err != nil {
		return err
	}
	stays := fmt.Sprintf("The agent's Deployment was not changed: the agent stays in the %s mode", mode)
	present := func() (map[string]Entry, error) {
		st, err := a.readNamespace(ctx)
		if err != nil {
			return nil, err
		}
		cw, err := a.readClusterWide(ctx)
		if err != nil {
			return nil, err
		}
		out := map[string]Entry{}
		for _, e := range append(append([]Entry{}, st.Entries...), cw...) {
			if e.Name != ManageRBAC {
				continue
			}
			switch e.Kind {
			case "Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding":
				if e.APIVersion == "rbac.authorization.k8s.io/v1" {
					out[e.Kind] = e
				}
			}
		}
		return out, nil
	}
	before, err := present()
	if err != nil {
		return fmt.Errorf("reading the manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding: %w. Nothing was changed", err)
	}
	undo := func(cause error) error {
		now, err := present()
		if err != nil {
			return fmt.Errorf("%v. %s. Whether this run created any of the manage mode's rights could not be read, and none was deleted: \"minosctl manage off\" takes them away", cause, stays)
		}
		var asked, left, kept []string
		for _, kind := range []string{"RoleBinding", "ClusterRoleBinding", "Role", "ClusterRole"} {
			e, there := now[kind]
			if !there {
				continue
			}
			if _, was := before[kind]; was || !e.marked() {
				kept = append(kept, e.ref())
				continue
			}
			var t []string
			if clusterScoped(e.APIVersion, e.Kind) {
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
		if len(kept) > 0 {
			msg += fmt.Sprintf(". %s was there before this run, or is not attach's, and stays: \"minosctl manage off\" takes attach's away", strings.Join(kept, ", "))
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
			return fmt.Errorf("reading back the manage mode's ClusterRole and ClusterRoleBinding: %w", err)
		}
		return checkBounds(manifest, append(append([]Entry{}, back.Entries...), backCluster...))
	}
	for _, step := range []struct {
		manifest []byte
		what     string
	}{{roles, "Role and ClusterRole"}, {bindings, "RoleBinding and ClusterRoleBinding"}} {
		if err := apply(step.manifest); err != nil {
			return undo(fmt.Errorf("applying the manage mode's %s: %w", step.what, err))
		}
		if err := check(step.manifest); err != nil {
			return undo(err)
		}
	}
	for _, q := range manageCreateRefused {
		may, err := a.agentMay(ctx, "create", q.group, q.resource)
		if err != nil {
			return undo(fmt.Errorf("asking the cluster whether the agent's account may create %s in %s: %w", q.resource, Namespace, err))
		}
		if may {
			return undo(fmt.Errorf("the agent's account may create %s in %s: something other than what attach writes gives it that right. Find it and remove it, then switch again", q.resource, Namespace))
		}
	}
	fmt.Fprintf(w, "applied the Role %s/%s and the ClusterRole %s, then their bindings, and read each back: each holds what manage.yaml says and nothing else\n", Namespace, ManageRBAC, ManageRBAC)
	return nil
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
