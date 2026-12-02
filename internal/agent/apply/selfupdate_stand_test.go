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
//   - without the rule the patch is refused (noRight), and nothing changed;
//   - with it the image changes, nothing else, and a pod of the new image
//     runs (the Deployment is Recreate);
//   - a Deployment changed between the read and the patch is refused by the
//     API server's test of the image (deploymentChanged), and kept;
//   - the rule reaches no other Deployment.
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
	dep := agentDeployment(standFrom)
	dep.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "minosd-agent"}}
	dep.Spec.Template.Labels = map[string]string{"app.kubernetes.io/name": "minosd-agent"}
	dep.Spec.Template.Spec.Containers[0].Args = nil
	must(admin.AppsV1().Deployments(namespace).Create(ctx, dep, metav1.CreateOptions{}))
	other := agentDeployment(standFrom)
	other.Name = "other"
	other.Spec.Selector = &metav1.LabelSelector{MatchLabels: map[string]string{"app": "other"}}
	other.Spec.Template.Labels = map[string]string{"app": "other"}
	other.Spec.Template.Spec.Containers[0].Args = nil
	must(admin.AppsV1().Deployments(namespace).Create(ctx, other, metav1.CreateOptions{}))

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

	u := &SelfUpdate{Manage: true, Deployments: agent.AppsV1().Deployments(namespace), Events: agent.CoreV1().Events(namespace), Now: time.Now}
	image := func() string {
		t.Helper()
		d, err := admin.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		return d.Spec.Template.Spec.Containers[0].Image
	}

	if got, err := u.Image(ctx); err != nil || got != standFrom {
		t.Fatalf("the agent reads its image: %q, %v", got, err)
	}
	if got := u.Update(ctx, standTo); got != UpdateNoRight {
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

	// Changed between the read and the patch: the API server's test fails.
	third := strings.Replace(standFrom, ":3.9@", ":3.9-owner@", 1)
	changed := &racing{DeploymentPatcher: u.Deployments, before: func() {
		d, err := admin.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		d.Spec.Template.Spec.Containers[0].Image = third
		must(admin.AppsV1().Deployments(namespace).Update(ctx, d, metav1.UpdateOptions{}))
	}}
	ur := *u
	ur.Deployments = changed
	if got := ur.Update(ctx, standTo); got != UpdateDeploymentChanged {
		t.Errorf("a Deployment changed meanwhile: refused %q, want %q", got, UpdateDeploymentChanged)
	}
	if got := image(); got != third {
		t.Errorf("the owner's change was overwritten: %s", got)
	}
	// Back to the image the agent runs.
	d, err := admin.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	d.Spec.Template.Spec.Containers[0].Image = standFrom
	must(admin.AppsV1().Deployments(namespace).Update(ctx, d, metav1.UpdateOptions{}))

	before, err := admin.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := u.Update(ctx, standTo); got != "" {
		t.Fatalf("with the rule: refused %q", got)
	}
	after, err := admin.AppsV1().Deployments(namespace).Get(ctx, deployment, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := after.Spec.Template.Spec.Containers[0].Image; got != standTo {
		t.Fatalf("after the update the image is %s", got)
	}
	b, a := before.Spec.DeepCopy(), after.Spec.DeepCopy()
	a.Template.Spec.Containers[0].Image = b.Template.Spec.Containers[0].Image
	if !reflect.DeepEqual(b, a) || !reflect.DeepEqual(before.Labels, after.Labels) || !reflect.DeepEqual(before.Annotations, after.Annotations) {
		t.Errorf("the update changed more than the image:\n%+v\n%+v", b, a)
	}
	evs, err := admin.CoreV1().Events(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, e := range evs.Items {
		found = found || (e.Reason == "AgentUpdate" && e.Message == UpdateMessage(standFrom, standTo))
	}
	if !found {
		t.Error("no Event of the update")
	}
	// A pod of the new image runs: the Deployment rolls to it.
	deadline := time.Now().Add(3 * time.Minute)
	for {
		pods, err := admin.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/name=minosd-agent"})
		if err != nil {
			t.Fatal(err)
		}
		ready := 0
		for _, p := range pods.Items {
			if p.Status.Phase == corev1.PodRunning && p.DeletionTimestamp == nil && p.Spec.Containers[0].Image == standTo {
				ready++
			}
		}
		if ready == 1 && len(pods.Items) == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("no pod of the new image runs alone: %d pods", len(pods.Items))
		}
		time.Sleep(2 * time.Second)
	}
	// The same image again: refused, nothing sent.
	if got := u.Update(ctx, standTo); got != UpdateSameImage {
		t.Errorf("the same image again: refused %q", got)
	}
}

// racing runs before after the read and before the patch.
type racing struct {
	DeploymentPatcher
	before func()
}

func (r *racing) Patch(ctx context.Context, name string, pt types.PatchType, data []byte, opts metav1.PatchOptions, sub ...string) (*appsv1.Deployment, error) {
	r.before()
	return r.DeploymentPatcher.Patch(ctx, name, pt, data, opts, sub...)
}
