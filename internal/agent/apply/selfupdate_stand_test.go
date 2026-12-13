//go:build stand

package apply

// The agent update against a real Kubernetes API server, run by hand on a
// throwaway cluster of the project (a kind cluster named kind-minosd-*):
//
//	MINOSD_SELFUPDATE_KUBECONFIG=<file> MINOSD_SELFUPDATE_CONTEXT=kind-minosd-<name> \
//	  go test -tags stand -count=1 -v -run '^TestStandSelfUpdate$' ./internal/agent/apply/
//
// It creates the namespace minosd-system (and refuses a cluster that has
// one), the agent's ServiceAccount, its Deployment as attach writes it in
// the parts the update reads (a pause image in place of the agent), and the
// Roles: the observe Role's read of the Deployment, and the manage Role,
// first in the form an older minosctl wrote (Events only), then with the
// rule of the update. Every call of the update is made as the agent's
// ServiceAccount (impersonated). What it holds:
//   - without the rule the dry run is refused (noRight), and nothing changed;
//   - a Deployment changed between the read and the apply is refused by the
//     API server for its resource version (deploymentChanged), and kept;
//   - an image last written by another manager is not taken over
//     (ownedElsewhere);
//   - with the rule the image changes, nothing else, the image stays
//     minosctl's, and pods of the new image run (the Deployment's rolling
//     update);
//   - the way back, minosctl's apply of the previous Deployment without
//     force, meets no conflict;
//   - the rule reaches no other Deployment.
// The signature check is a fake here: its own tests use the real bundles.
// It deletes the namespace at the end.

import (
	"context"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	appsv1ac "k8s.io/client-go/applyconfigurations/apps/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Two pinned images of one repository (registry.k8s.io/pause 3.9 and 3.10,
// their index digests on 2026-12-02).
const (
	standFrom = "registry.k8s.io/pause:3.9@sha256:7031c1b283388d2c2e09b57badb803c05ebed362dc88d84b480cc47f72a21097"
	standTo   = "registry.k8s.io/pause:3.10@sha256:ee6521f290b2168b6e0935a181d4cff9be1ac3f505666ef0e3c98fae8199917a"
)

func TestStandSelfUpdate(t *testing.T) {
	file, name := os.Getenv("MINOSD_SELFUPDATE_KUBECONFIG"), os.Getenv("MINOSD_SELFUPDATE_CONTEXT")
	if file == "" || name == "" {
		t.Skip("MINOSD_SELFUPDATE_KUBECONFIG and MINOSD_SELFUPDATE_CONTEXT name the cluster")
	}
	if !strings.HasPrefix(name, "kind-minosd") {
		t.Fatalf("the context %q is not a throwaway cluster of the project (kind-minosd*)", name)
	}
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		&clientcmd.ClientConfigLoadingRules{ExplicitPath: file}, &clientcmd.ConfigOverrides{CurrentContext: name}).ClientConfig()
	if err != nil {
		t.Fatal(err)
	}
	cfg.Timeout = 30 * time.Second
	admin := kubernetes.NewForConfigOrDie(cfg)
	as := rest.CopyConfig(cfg)
	as.Impersonate = rest.ImpersonationConfig{UserName: "system:serviceaccount:" + namespace + ":minosd-agent"}
	agent := kubernetes.NewForConfigOrDie(as)
	ctx := context.Background()

	if _, err := admin.CoreV1().Namespaces().Get(ctx, namespace, metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Fatalf("the cluster has a namespace %s already (or cannot be read: %v): not a throwaway cluster", namespace, err)
	}
	must := func(_ any, err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(admin.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: namespace}}, metav1.CreateOptions{}))
	t.Cleanup(func() {
		_ = admin.CoreV1().Namespaces().Delete(context.Background(), namespace, metav1.DeleteOptions{})
	})
	must(admin.CoreV1().ServiceAccounts(namespace).Create(ctx, &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: "minosd-agent"}}, metav1.CreateOptions{}))
	// The agent's Deployment as attach writes it: applied server-side by
	// minosctl.
	dep := agentDeployment(standFrom)
	dep.Spec.Template.Spec.Containers[0].Args = nil
	applyAsMinosctl := func(d *appsv1.Deployment, force bool) error {
		_, err := admin.AppsV1().Deployments(namespace).Apply(ctx, applyConfig(t, d), metav1.ApplyOptions{FieldManager: "minosctl", Force: force})
		return err
	}
	if err := applyAsMinosctl(dep, true); err != nil {
		t.Fatal(err)
	}
	other := agentDeployment(standFrom)
	other.Name = "other"
	other.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "other"}}
	other.Spec.Template.Labels = map[string]string{"app": "other"}
	other.Spec.Template.Spec.Containers[0].Args = nil
	if _, err := admin.AppsV1().Deployments(namespace).Create(ctx, other, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	bind := func(role string, rules []rbacv1.PolicyRule) {
		t.Helper()
		r := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: role, Namespace: namespace}, Rules: rules}
		if _, err := admin.RbacV1().Roles(namespace).Get(ctx, role, metav1.GetOptions{}); err == nil {
			must(admin.RbacV1().Roles(namespace).Update(ctx, r, metav1.UpdateOptions{}))
			return
		}
		must(admin.RbacV1().Roles(namespace).Create(ctx, r, metav1.CreateOptions{}))
		must(admin.RbacV1().RoleBindings(namespace).Create(ctx, &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: role, Namespace: namespace},
			RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "Role", Name: role},
			Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "minosd-agent", Namespace: namespace}},
		}, metav1.CreateOptions{}))
	}
	// The observe Role's read of the agent's own Deployment (agent.yaml).
	bind("minosd-agent", []rbacv1.PolicyRule{{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, ResourceNames: []string{"minosd-agent"}, Verbs: []string{"get"}}})
	events := rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"events"}, Verbs: []string{"create"}}
	// The manage Role as an older minosctl wrote it.
	bind("minosd-agent-manage", []rbacv1.PolicyRule{events})
	time.Sleep(2 * time.Second) // the authorizer's cache

	sig := &sigs{version: "v9.9.9"}
	u := &SelfUpdate{Manage: true, Deployments: agent.AppsV1().Deployments(namespace), Events: agent.CoreV1().Events(namespace), Signatures: sig, Version: "v0.2.0", Now: time.Now,
		// The pod's own image is read by OwnPodImage, held by its own test;
		// here the Deployment's alone is under test.
		PodImage: func(context.Context) (string, error) { return standFrom, nil }}
	current := func() *appsv1.Deployment {
		t.Helper()
		d, err := admin.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	image := func() string { t.Helper(); return current().Spec.Template.Spec.Containers[0].Image }
	// edit changes the Deployment as another writer would, again on a
	// conflict with the Deployment controller's own writes.
	edit := func(manager string, change func(*appsv1.Deployment)) {
		t.Helper()
		for try := 0; ; try++ {
			d := current()
			change(d)
			_, err := admin.AppsV1().Deployments(namespace).Update(ctx, d, metav1.UpdateOptions{FieldManager: manager})
			if err == nil {
				return
			}
			if !apierrors.IsConflict(err) || try == 10 {
				t.Fatal(err)
			}
		}
	}
	update := func(u *SelfUpdate) string { return u.Update(ctx, standTo, []byte("bundle")) }

	if got, err := u.Image(ctx); err != nil || got != standFrom {
		t.Fatalf("the agent reads its image: %q, %v", got, err)
	}
	// Without the rule the dry run is refused, before the Event.
	if got := update(u); got != UpdateNoRight {
		t.Errorf("without the rule: refused %q, want %q", got, UpdateNoRight)
	}
	if got := image(); got != standFrom {
		t.Fatalf("without the rule the image is %s", got)
	}

	// The manage Role as this version writes it.
	bind("minosd-agent-manage", []rbacv1.PolicyRule{events,
		{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, ResourceNames: []string{"minosd-agent"}, Verbs: []string{"get", "patch"}}})
	time.Sleep(2 * time.Second)

	// The rule reaches no other Deployment.
	_, err = agent.AppsV1().Deployments(namespace).Patch(ctx, "other", types.JSONPatchType,
		[]byte(`[{"op":"replace","path":"/spec/template/spec/containers/0/image","value":"`+standTo+`"}]`), metav1.PatchOptions{})
	if !apierrors.IsForbidden(err) {
		t.Errorf("a patch of another Deployment as the agent: %v; want forbidden", err)
	}

	// Changed between the read and the apply: the resource version the
	// apply holds is refused by the API server, and nothing is overwritten.
	changed := &racing{DeploymentApplier: u.Deployments, before: func() {
		edit("minosctl-edit", func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Args = []string{"--period=2m"} })
	}}
	ur := *u
	ur.Deployments = changed
	if got := update(&ur); got != UpdateDeploymentChanged {
		t.Errorf("a Deployment changed meanwhile: refused %q, want %q", got, UpdateDeploymentChanged)
	}
	if got := current(); got.Spec.Template.Spec.Containers[0].Image != standFrom || len(got.Spec.Template.Spec.Containers[0].Args) != 1 {
		t.Errorf("the owner's change was overwritten: %+v", got.Spec.Template.Spec.Containers[0])
	}
	// Back to attach's Deployment.
	if err := applyAsMinosctl(dep, true); err != nil {
		t.Fatal(err)
	}

	// An image another manager wrote last is not taken over.
	owners := strings.Replace(standFrom, ":3.9@", ":3.9-owner@", 1)
	edit("kubectl-edit", func(d *appsv1.Deployment) { d.Spec.Template.Spec.Containers[0].Image = owners })
	if got := update(u); got != UpdateOwnedElsewhere {
		t.Errorf("an image written by another: refused %q, want %q", got, UpdateOwnedElsewhere)
	}
	if got := image(); got != owners {
		t.Errorf("an image written by another was changed: %s", got)
	}
	if err := applyAsMinosctl(dep, true); err != nil {
		t.Fatal(err)
	}

	before := current()
	if got := update(u); got != "" {
		t.Fatalf("with the rule: refused %q", got)
	}
	after := current()
	if got := after.Spec.Template.Spec.Containers[0].Image; got != standTo {
		t.Fatalf("after the update the image is %s", got)
	}
	b, a := before.Spec.DeepCopy(), after.Spec.DeepCopy()
	a.Template.Spec.Containers[0].Image = b.Template.Spec.Containers[0].Image
	if !reflect.DeepEqual(b, a) || !reflect.DeepEqual(before.Labels, after.Labels) || !reflect.DeepEqual(before.Annotations, after.Annotations) {
		t.Errorf("the update changed more than the image:\n%+v\n%+v", b, a)
	}
	// The image is still minosctl's own: only minosctl's apply holds it.
	holders := 0
	for _, m := range after.ManagedFields {
		if m.FieldsV1 == nil || !strings.Contains(string(m.FieldsV1.Raw), `"f:image"`) {
			continue
		}
		holders++
		if m.Manager != "minosctl" || m.Operation != metav1.ManagedFieldsOperationApply {
			t.Errorf("after the update the manager %s (%s) holds the image", m.Manager, m.Operation)
		}
	}
	if holders != 1 {
		t.Errorf("after the update %d managers hold the image", holders)
	}
	evs, err := admin.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs.Items {
		found = found || (e.Reason == "AgentUpdate" && e.Message == UpdateMessage(standFrom, standTo, "v9.9.9"))
	}
	if !found {
		t.Error("no Event of the update")
	}
	// A pod of the new image runs: the Deployment rolls to it.
	waitPod := func(want string) {
		t.Helper()
		deadline := time.Now().Add(3 * time.Minute)
		for {
			pods, err := admin.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=minosd-agent"})
			if err != nil {
				t.Fatal(err)
			}
			ready := 0
			for _, p := range pods.Items {
				if p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil && p.Spec.Containers[0].Image == want {
					ready++
				}
			}
			if ready == 1 && len(pods.Items) == 1 {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("no pod of %s runs alone: %d pods", want, len(pods.Items))
			}
			time.Sleep(2 * time.Second)
		}
	}
	waitPod(standTo)
	// The same image again: refused, nothing sent.
	if got := update(u); got != UpdateSameImage {
		t.Errorf("the same image again: refused %q", got)
	}
	// The way back, as the documentation says it: agent.yaml (here the
	// same Deployment) applied again as minosctl, without force, meets no
	// conflict and puts the previous image back.
	if err := applyAsMinosctl(dep, false); err != nil {
		t.Fatalf("the way back without --force-conflicts: %v", err)
	}
	if got := image(); got != standFrom {
		t.Errorf("after the way back the image is %s", got)
	}
	waitPod(standFrom)
}

// racing runs before once, at the first apply: after the read and before
// the dry run.
type racing struct {
	DeploymentApplier
	before func()
	done   bool
}

func (r *racing) Apply(ctx context.Context, d *appsv1ac.DeploymentApplyConfiguration, opts metav1.ApplyOptions) (*appsv1.Deployment, error) {
	if !r.done {
		r.done = true
		r.before()
	}
	return r.DeploymentApplier.Apply(ctx, d, opts)
}
