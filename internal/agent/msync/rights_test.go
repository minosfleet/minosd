package msync

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/minosfleet/minosd/internal/agent/nodes"
)

// The manage mode's ClusterRole and its Role in kube-system, as the
// template minosctl applies holds them, grant exactly the rights of the
// drain and the cordon (nodes.Rights, nodes.HoldRights and nodes.PinnedRights, cluster-wide) and of the manifests
// sync and its checks (Rights: a right with a namespace in the Role of
// that namespace, one without in the ClusterRole; one that names an object
// by a rule that names that object alone): one more is a right nothing
// uses, one fewer a request the cluster refuses. The one wildcard is of the
// owner's manifests (WideRights), its verbs named; no rule has a URL, none
// aggregates others.
func TestTheRolesAreTheRightsOfTheSyncAndTheDrain(t *testing.T) {
	key := func(ns, group, res, verb, name string) string {
		return ns + " " + group + " " + res + " " + verb + " " + name
	}
	want := map[string]bool{}
	for _, r := range append(append(append(append(Rights[:0:0], Rights...), nodes.Rights...), nodes.HoldRights...), append(nodes.PinnedRights[:len(nodes.PinnedRights):len(nodes.PinnedRights)], WideRights...)...) {
		res := r.Resource
		if r.Subresource != "" {
			res += "/" + r.Subresource
		}
		want[key(r.Namespace, r.Group, res, r.Verb, r.Name)] = true
	}
	b, err := os.ReadFile("../../attach/templates/manage.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	clusterRoles, kubeSystemRoles := 0, 0
	for _, doc := range strings.Split(string(b), "\n---\n") {
		var role struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Namespace string `yaml:"namespace"`
			} `yaml:"metadata"`
			Rules []struct {
				APIGroups     []string `yaml:"apiGroups"`
				Resources     []string `yaml:"resources"`
				ResourceNames []string `yaml:"resourceNames"`
				NonResource   []string `yaml:"nonResourceURLs"`
				Verbs         []string `yaml:"verbs"`
			} `yaml:"rules"`
			AggregationRule any `yaml:"aggregationRule"`
		}
		if !strings.Contains(doc, "\nkind: ClusterRole\n") && !strings.Contains(doc, "\nkind: Role\n") {
			continue
		}
		if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
			t.Fatalf("a role cannot be read: %v", err)
		}
		ns := ""
		switch {
		case role.Kind == "ClusterRole":
			clusterRoles++
		case role.Kind == "Role" && role.Metadata.Namespace == InventoryNamespace:
			kubeSystemRoles++
			ns = InventoryNamespace
		default:
			continue // the Role of the agent's own namespace: not the sync's
		}
		if role.AggregationRule != nil {
			t.Errorf("the %s aggregates others", role.Kind)
		}
		for _, r := range role.Rules {
			if len(r.NonResource) != 0 {
				t.Errorf("a rule of a URL: %+v", r)
			}
			names := r.ResourceNames
			if len(names) == 0 {
				names = []string{""}
			}
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					for _, v := range r.Verbs {
						for _, n := range names {
							if (g == "*") != (res == "*") || v == "*" || n == "*" {
								t.Errorf("a rule with a wildcard: %+v", r)
							}
							got[key(ns, g, res, v, n)] = true
						}
					}
				}
			}
		}
	}
	if clusterRoles != 1 || kubeSystemRoles != 1 {
		t.Fatalf("%d ClusterRoles and %d Roles in %s in the template, want one of each", clusterRoles, kubeSystemRoles, InventoryNamespace)
	}
	for r := range want {
		if !got[r] {
			t.Errorf("the roles do not grant %q, which the agent asks for", r)
		}
	}
	for r := range got {
		if !want[r] {
			t.Errorf("the roles grant %q, which nothing of the agent asks for", r)
		}
	}
}

// Every kind the sync applies has its rights, under its resource's name.
func TestEveryKindHasItsRights(t *testing.T) {
	resource := map[schema.GroupKind]string{
		{Kind: "ConfigMap"}: "configmaps", {Kind: "Secret"}: "secrets", {Kind: "ServiceAccount"}: "serviceaccounts",
		{Kind: "Service"}: "services", {Group: "apps", Kind: "Deployment"}: "deployments", {Group: "apps", Kind: "DaemonSet"}: "daemonsets",
		{Group: "rbac.authorization.k8s.io", Kind: "ClusterRole"}:         "clusterroles",
		{Group: "rbac.authorization.k8s.io", Kind: "ClusterRoleBinding"}:  "clusterrolebindings",
		{Group: "apiextensions.k8s.io", Kind: "CustomResourceDefinition"}: "customresourcedefinitions",
	}
	have := map[string]bool{}
	for _, r := range Rights {
		have[r.Group+" "+r.Resource+" "+r.Verb] = true
	}
	for _, k := range Kinds {
		res, ok := resource[k.gk]
		if !ok {
			t.Errorf("the kind %s has no resource in this test", k.gk)
			continue
		}
		verbs := []string{"get", "create", "patch", "delete"}
		if k.gk == crd {
			verbs = verbs[:3] // the sync never deletes a CRD
		}
		for _, v := range verbs {
			if !have[k.gk.Group+" "+res+" "+v] {
				t.Errorf("%s: no right %s", k.gk, v)
			}
		}
	}
}
