package nodes

import (
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
	"golang.org/x/tools/go/packages"
)

const module = "github.com/minosfleet/minosd"

// kubeCalls are this package's uses of client-go: the reads and the two
// writes the manage mode's ClusterRole allows, and nothing else. The verbs
// of the ClusterRole (internal/attach, TestTheManageSwitch) are the verbs
// of this list: nodes list and patch, pods list and delete, pods/eviction
// create, poddisruptionbudgets list.
var kubeCalls = map[string]string{
	"(k8s.io/client-go/kubernetes.Interface).CoreV1":                                                  "selects the core group; no request",
	"(k8s.io/client-go/kubernetes.Interface).PolicyV1":                                                "selects the policy group; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodesGetter).Nodes":                                   "selects Nodes; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PodsGetter).Pods":                                     "selects the Pods of a namespace (all); no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).List":                                  "nodes list: finds the machine's node by its address",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).Patch":                                 "WRITE nodes patch: spec.unschedulable only",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PodInterface).List":                                   "pods list: the pods of the node",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.EvictionsGetter).Evictions":                         "selects the evictions of a namespace; no request",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.EvictionExpansion).Evict":                           "WRITE pods/eviction create: one pod, by its UID",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PodInterface).Delete":                                 "WRITE pods delete: one pod a person picked past its budgets, by its UID",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.PodDisruptionBudgetsGetter).PodDisruptionBudgets":   "selects the budgets of a namespace (all); no request",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.PodDisruptionBudgetInterface).List":                 "poddisruptionbudgets list: the budgets that hold a drain",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PersistentVolumesGetter).PersistentVolumes":           "selects PersistentVolumes; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PersistentVolumeInterface).List":                      "persistentvolumes list: the volumes a node alone can mount",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PersistentVolumeClaimsGetter).PersistentVolumeClaims": "selects the claims of a namespace; no request",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PersistentVolumeClaimInterface).List":                 "persistentvolumeclaims list: the claims bound to such volumes",
	// What runs upgrade requests asks before the agent says it does
	// (ready.go): the client of the pod's account, the rights it has, the
	// node its pod runs on.
	"k8s.io/client-go/rest.InClusterConfig":                                                                        "the pod's service account; no request",
	"k8s.io/client-go/kubernetes.NewForConfig":                                                                     "the typed client; no request",
	"(k8s.io/client-go/kubernetes.Interface).AuthorizationV1":                                                      "selects the authorization group; no request",
	"(k8s.io/client-go/kubernetes/typed/authorization/v1.SelfSubjectAccessReviewsGetter).SelfSubjectAccessReviews": "selects the reviews; no request",
	"(k8s.io/client-go/kubernetes/typed/authorization/v1.SelfSubjectAccessReviewInterface).Create":                 "ASK selfsubjectaccessreviews create: whether the account has a right; the API server keeps nothing",
}

// askAboutSelf are the requests every authenticated account may make of
// itself (the cluster's own role system:basic-user): they need no right of
// the manage mode's ClusterRole.
var askAboutSelf = map[string]bool{
	"(k8s.io/client-go/kubernetes/typed/authorization/v1.SelfSubjectAccessReviewInterface).Create": true,
}

// writes are the calls of kubeCalls that change the cluster, each used
// once, in nodes.go.
var writes = []string{
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).Patch",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.EvictionExpansion).Evict",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PodInterface).Delete",
}

// The package reaches Kubernetes through the calls on its list only, and
// its three writes once each, in nodes.go: no update, no create of
// anything but an eviction, no delete but of a pod a person picked. A new call, a read or a write, is read
// before it is added, together with the ClusterRole that would allow it.
func TestTheNodesUseTheListedKubernetesCalls(t *testing.T) {
	pkgs, err := packages.Load(&packages.Config{Mode: packages.NeedName | packages.NeedFiles | packages.NeedSyntax | packages.NeedTypes | packages.NeedTypesInfo, Dir: "."}, ".")
	if err != nil || len(pkgs) != 1 {
		t.Fatalf("load: %v %v", err, pkgs)
	}
	if len(pkgs[0].Errors) > 0 {
		t.Fatalf("%s did not load: %v", pkgs[0].PkgPath, pkgs[0].Errors)
	}
	p := pkgs[0]
	used := map[string]int{}
	for id, obj := range p.TypesInfo.Uses {
		fn, ok := obj.(*types.Func)
		if !ok || fn.Pkg() == nil || !strings.HasPrefix(fn.Pkg().Path(), "k8s.io/client-go/") {
			continue
		}
		name, file := fn.Origin().FullName(), filepath.Base(p.Fset.Position(id.Pos()).Filename)
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		used[name]++
		if _, ok := kubeCalls[name]; !ok {
			t.Errorf("%s uses %s, which is not on the list", file, name)
		}
		if slices.Contains(writes, name) && file != "nodes.go" {
			t.Errorf("the write %s is in %s, not nodes.go", name, file)
		}
	}
	for _, w := range writes {
		if used[w] != 1 {
			t.Errorf("%s is used %d times, want once", w, used[w])
		}
	}
	var unused []string
	for name := range kubeCalls {
		if used[name] == 0 {
			unused = append(unused, name)
		}
	}
	sort.Strings(unused)
	if len(unused) > 0 {
		t.Errorf("on the list and not used: %v", unused)
	}
	// No other way to the network, a file or a process.
	for _, imp := range p.Types.Imports() {
		switch imp.Path() {
		// k8s.io/client-go/rest gives the pod's own configuration only
		// (rest.InClusterConfig, on the list above).
		case "net", "net/http", "os", "os/exec", "syscall", "unsafe", "reflect", "k8s.io/client-go/dynamic":
			t.Errorf("the package imports %s", imp.Path())
		}
	}
}

// The observe build of the agent never reaches this package, whatever the
// manage build does: its code changes nodes. Only the manage build's
// command imports it (cmd/minosd-agent, upgrade_on.go), and nothing else
// of the module.
func TestTheObserveBuildNeverReachesTheNodes(t *testing.T) {
	const self = module + "/internal/agent/nodes"
	for _, tags := range []string{"", "manage"} {
		cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports, Dir: "../../.."}
		if tags != "" {
			cfg.BuildFlags = []string{"-tags=" + tags}
		}
		pkgs, err := packages.Load(cfg, module+"/...")
		if err != nil {
			t.Fatalf("load: %v", err)
		}
		if len(pkgs) < 20 {
			t.Fatalf("only %d packages loaded: the check is not looking", len(pkgs))
		}
		importers := 0
		for _, p := range pkgs {
			if _, ok := p.Imports[self]; ok {
				if tags == "manage" && p.PkgPath == module+"/cmd/minosd-agent" {
					importers++
					continue
				}
				t.Errorf("with tags %q, %s imports the nodes package", tags, p.PkgPath)
			}
		}
		if tags == "manage" && importers != 1 {
			t.Errorf("the manage build's command does not import the nodes package: the check is not looking")
		}
	}
	// The observe command, with everything it reaches.
	cfg := &packages.Config{Mode: packages.NeedName | packages.NeedImports | packages.NeedDeps, Dir: "../../../cmd/minosd-agent"}
	roots, err := packages.Load(cfg, ".")
	if err != nil || len(roots) != 1 {
		t.Fatalf("load the agent: %v", err)
	}
	seen := 0
	packages.Visit(roots, func(p *packages.Package) bool {
		seen++
		if p.PkgPath == self || p.PkgPath == module+"/internal/agent/upgrade" {
			t.Errorf("the observe build of the agent reaches %s", p.PkgPath)
		}
		return true
	}, nil)
	if seen < 50 {
		t.Fatalf("only %d packages reached from the agent: the check is not looking", seen)
	}
}

// rightOf is the right of the cluster each request of kubeCalls needs, as
// resource and verb; the calls that make no request need none.
var rightOf = map[string]string{
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).List":                  "nodes list",
	"(k8s.io/client-go/kubernetes/typed/core/v1.NodeInterface).Patch":                 "nodes patch",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PodInterface).List":                   "pods list",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.EvictionExpansion).Evict":           "pods/eviction create",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PodInterface).Delete":                 "pods delete",
	"(k8s.io/client-go/kubernetes/typed/policy/v1.PodDisruptionBudgetInterface).List": "poddisruptionbudgets list",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PersistentVolumeInterface).List":      "persistentvolumes list",
	"(k8s.io/client-go/kubernetes/typed/core/v1.PersistentVolumeClaimInterface).List": "persistentvolumeclaims list",
}

// The manage mode's ClusterRole, as the template minosctl applies holds
// it, grants every right of this package's requests, and on Nodes, Pods,
// their eviction, budgets, volumes and claims nothing more: one verb more is a right nothing uses,
// one fewer a request the cluster refuses. Its other rules are the
// manifests sync's (internal/agent/msync), whose test holds the whole
// ClusterRole to the two packages' rights.
func TestTheClusterRoleIsTheRightsOfTheCalls(t *testing.T) {
	want := map[string]bool{}
	for call, right := range rightOf {
		if _, ok := kubeCalls[call]; !ok {
			t.Errorf("%s is not a call of the package", call)
		}
		want[right] = true
	}
	for call, what := range kubeCalls {
		if _, ok := rightOf[call]; !ok && !strings.Contains(what, "no request") && !askAboutSelf[call] {
			t.Errorf("%s makes a request and needs a right that rightOf does not name", call)
		}
	}
	b, err := os.ReadFile("../../attach/templates/manage.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	found := 0
	got := map[string]bool{}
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
			if len(r.APIGroups) != 1 {
				t.Errorf("a rule of the ClusterRole of several groups: %+v", r)
				continue
			}
			if r.APIGroups[0] != "" && r.APIGroups[0] != "policy" {
				continue
			}
			for _, res := range r.Resources {
				if res != "nodes" && res != "pods" && res != "pods/eviction" && res != "poddisruptionbudgets" && res != "persistentvolumes" && res != "persistentvolumeclaims" {
					continue
				}
				if len(r.ResourceNames) != 0 {
					// A rule by name on this package's kinds would grant
					// less than its requests need (other rules by name
					// are the manifests sync's, held by its own test).
					t.Errorf("a rule of the ClusterRole on %s by name: %+v", res, r)
					continue
				}
				for _, v := range r.Verbs {
					got[res+" "+v] = true
				}
			}
		}
	}
	if found != 1 {
		t.Fatalf("%d ClusterRoles in the template, want one", found)
	}
	for r := range want {
		if !got[r] {
			t.Errorf("the ClusterRole does not grant %q, which the package asks for", r)
		}
	}
	for r := range got {
		if !want[r] {
			t.Errorf("the ClusterRole grants %q, which nothing of the package asks for", r)
		}
	}
}

// The manage agent's Deployment gives the container its own pod from the
// Downward API, under the names this package declares; the observe
// Deployment does not (it is behind the template's manage condition).
func TestTheManageDeploymentCarriesTheOwnPod(t *testing.T) {
	b, err := os.ReadFile("../../attach/templates/deployment.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	s := string(b)
	i := strings.Index(s, "          env:\n")
	if i < 0 || !strings.Contains(s[strings.LastIndex(s[:i], "{{"):i], "{{- if .ManageMode}}") {
		t.Fatal("the Deployment template has no env behind the manage condition")
	}
	for name, path := range map[string]string{EnvPodName: "metadata.name", EnvPodNamespace: "metadata.namespace", EnvPodUID: "metadata.uid"} {
		want := "- name: " + name + "\n              valueFrom:\n                fieldRef:\n                  fieldPath: " + path + "\n"
		if !strings.Contains(s[i:], want) {
			t.Errorf("the manage Deployment does not give %s from %s", name, path)
		}
	}
}

// Rights, which the agent asks the API server about before it says that it
// runs upgrade requests, are the rights of this package's requests: a
// right asked and not used would turn upgrade requests off for nothing, a
// right used and not asked would let the agent say it runs them without
// it.
func TestTheRightsAskedAreTheRightsOfTheCalls(t *testing.T) {
	want := map[string]bool{}
	for _, r := range rightOf {
		want[r] = true
	}
	got := map[string]bool{}
	// The drain's rights, and the rights of a held drain, which the agent
	// asks apart: without them it drains and says nothing of holds; and
	// the rights of the pinned pods' reading, which no question asks: the
	// reading itself is refused without them and says so.
	asked := append(append(slices.Clone(Rights), HoldRights...), PinnedRights...)
	for _, r := range asked {
		if (r.Group != "" && !(r.Group == "policy" && r.Resource == "poddisruptionbudgets")) || r.Namespace != "" || r.Name != "" {
			t.Errorf("a right asked outside the core group, in one namespace or by name: %+v", r)
		}
		res := r.Resource
		if r.Subresource != "" {
			res += "/" + r.Subresource
		}
		got[res+" "+r.Verb] = true
	}
	if len(got) != len(asked) {
		t.Errorf("a right is asked twice: %+v", asked)
	}
	for r := range want {
		if !got[r] {
			t.Errorf("%q is used and not asked", r)
		}
	}
	for r := range got {
		if !want[r] {
			t.Errorf("%q is asked and not used", r)
		}
	}
}
