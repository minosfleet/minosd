package msync

import (
	"os"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/minosfleet/minosd/internal/agent/nodes"
)

// The manage mode's ClusterRole, as the template minosctl applies holds
// it, grants exactly the rights of the drain and the cordon
// (nodes.Rights) and of the manifests sync (Rights): one more is a right
// nothing uses, one fewer a request the cluster refuses. No rule names an
// object, none aggregates others.
func TestTheClusterRoleIsTheRightsOfTheSyncAndTheDrain(t *testing.T) {
	want := map[string]bool{}
	for _, r := range append(append(Rights[:0:0], Rights...), nodes.Rights...) {
		res := r.Resource
		if r.Subresource != "" {
			res += "/" + r.Subresource
		}
		want[r.Group+" "+res+" "+r.Verb] = true
	}
	b, err := os.ReadFile("../../attach/templates/manage.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	found := 0
	for _, doc := range strings.Split(string(b), "\n---\n") {
		if !strings.Contains(doc, "\nkind: ClusterRole\n") {
			continue
		}
		found++
		var role struct {
			Rules []struct {
				APIGroups     []string `yaml:"apiGroups"`
				Resources     []string `yaml:"resources"`
				ResourceNames []string `yaml:"resourceNames"`
				NonResource   []string `yaml:"nonResourceURLs"`
				Verbs         []string `yaml:"verbs"`
			} `yaml:"rules"`
			AggregationRule any `yaml:"aggregationRule"`
		}
		if err := yaml.Unmarshal([]byte(doc), &role); err != nil {
			t.Fatalf("the ClusterRole cannot be read: %v", err)
		}
		if role.AggregationRule != nil {
			t.Error("the ClusterRole aggregates others")
		}
		for _, r := range role.Rules {
			if len(r.ResourceNames) != 0 || len(r.NonResource) != 0 {
				t.Errorf("a rule by name or of a URL: %+v", r)
			}
			for _, g := range r.APIGroups {
				for _, res := range r.Resources {
					for _, v := range r.Verbs {
						if g == "*" || res == "*" || v == "*" {
							t.Errorf("a rule with a wildcard: %+v", r)
						}
						got[g+" "+res+" "+v] = true
					}
				}
			}
		}
	}
	if found != 1 {
		t.Fatalf("%d ClusterRoles in the template, want one", found)
	}
	for r := range want {
		if !got[r] {
			t.Errorf("the ClusterRole does not grant %q, which the agent asks for", r)
		}
	}
	for r := range got {
		if !want[r] {
			t.Errorf("the ClusterRole grants %q, which nothing of the agent asks for", r)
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
		for _, v := range writeVerbs {
			if !have[k.gk.Group+" "+res+" "+v] {
				t.Errorf("%s: no right %s", k.gk, v)
			}
		}
	}
}
