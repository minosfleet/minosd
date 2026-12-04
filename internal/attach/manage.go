package attach

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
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
}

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
		if !e.marked() {
			return fmt.Errorf("%s is in the cluster without attach's mark (%s=%s): it is not attach's, and the mode is not switched over it. Nothing was changed", e.ref(), LabelManagedBy, ManagedBy)
		}
		if e.Terminating {
			return fmt.Errorf("%s is being deleted. Nothing was changed", e.ref())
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
		if err := apply(rbac); err != nil {
			return fmt.Errorf("applying the manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding: %w. The agent's Deployment was not changed: the agent stays in the observe mode. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding may be in the cluster now; \"minosctl manage off\" takes them away", err)
		}
		back, err := a.readNamespace(ctx)
		if err != nil {
			return fmt.Errorf("reading back the manage mode's Role and RoleBinding: %w. The agent's Deployment was not changed: the agent stays in the observe mode. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding may be in the cluster now; \"minosctl manage off\" takes them away", err)
		}
		backCluster, err := a.readClusterWide(ctx)
		if err != nil {
			return fmt.Errorf("reading back the manage mode's ClusterRole and ClusterRoleBinding: %w. The agent's Deployment was not changed: the agent stays in the observe mode. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding may be in the cluster now; \"minosctl manage off\" takes them away", err)
		}
		if err := checkBounds(rbac, append(append([]Entry{}, back.Entries...), backCluster...)); err != nil {
			return fmt.Errorf("%w. The agent's Deployment was not changed: the agent stays in the observe mode. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding may be in the cluster now; \"minosctl manage off\" takes them away", err)
		}
		for _, q := range createRefused {
			may, err := a.agentMay(ctx, "create", q.group, q.resource)
			if err != nil {
				return fmt.Errorf("asking the cluster whether the agent's account may create %s in %s: %w. The agent's Deployment was not changed: the agent stays in the observe mode. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding may be in the cluster now; \"minosctl manage off\" takes them away", q.resource, Namespace, err)
			}
			if may {
				return fmt.Errorf("the agent's account may create %s in %s: something other than what attach writes gives it that right. Find it and remove it, then switch again. The agent's Deployment was not changed: the agent stays in the observe mode. The manage mode's Role, RoleBinding, ClusterRole and ClusterRoleBinding may be in the cluster now; \"minosctl manage off\" takes them away", q.resource, Namespace)
			}
		}
		fmt.Fprintf(w, "applied the Role and RoleBinding %s/%s and the ClusterRole and ClusterRoleBinding %s, and read them back: each holds what manage.yaml says and nothing else\n", Namespace, ManageRBAC, ManageRBAC)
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
	fmt.Fprintf(w, "applied the agent's Deployment for the %s mode, with the image %s, and read it back\n", mode, image)
	return nil
}
