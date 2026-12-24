package msync

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/siderolabs/go-kubernetes/kubernetes/ssa"
	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/rest"

	"github.com/minosfleet/minosd/internal/agent/nodes"
)

// call is one request the sync made of the Kubernetes API, as RBAC sees
// it: a verb of a resource, in a namespace or none, of an object by name
// or of none (a list, or a create by POST).
type call struct{ verb, group, resource, namespace, name string }

// fakeAPI is a Kubernetes API server of the kinds the sync applies, enough
// for the library: discovery, get, list, server-side apply (with its dry
// run), update, create and delete, each object ready as soon as it is
// written. It records every request as a call.
type fakeAPI struct {
	mu    sync.Mutex
	objs  map[string]map[string]any // by group/resource/namespace/name
	calls []call
	wrote []call // those of calls that write and are no dry run
}

// resources is the discovery the fake serves: group/version, resource,
// kind, namespaced.
var fakeResources = []struct {
	gv, resource, kind string
	namespaced         bool
}{
	{"v1", "configmaps", "ConfigMap", true}, {"v1", "secrets", "Secret", true}, {"v1", "serviceaccounts", "ServiceAccount", true},
	{"v1", "services", "Service", true}, {"v1", "pods", "Pod", true}, {"v1", "namespaces", "Namespace", false},
	{"apps/v1", "deployments", "Deployment", true}, {"apps/v1", "daemonsets", "DaemonSet", true}, {"apps/v1", "replicasets", "ReplicaSet", true},
	{"rbac.authorization.k8s.io/v1", "clusterroles", "ClusterRole", false},
	{"rbac.authorization.k8s.io/v1", "clusterrolebindings", "ClusterRoleBinding", false},
	{"apiextensions.k8s.io/v1", "customresourcedefinitions", "CustomResourceDefinition", false},
}

func (f *fakeAPI) record(c call) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
}

func (f *fakeAPI) key(group, resource, ns, name string) string {
	return group + "/" + resource + "/" + ns + "/" + name
}

// ready gives an object written the status of one that is ready.
func ready(o map[string]any) {
	meta, _ := o["metadata"].(map[string]any)
	if meta == nil {
		meta = map[string]any{}
		o["metadata"] = meta
	}
	meta["generation"] = 1
	meta["resourceVersion"] = "1"
	if meta["uid"] == nil {
		meta["uid"] = "u-" + strings.ReplaceAll(meta["name"].(string), ":", "-")
	}
	switch o["kind"] {
	case "Deployment":
		o["status"] = map[string]any{"observedGeneration": 1, "replicas": 1, "updatedReplicas": 1, "readyReplicas": 1, "availableReplicas": 1,
			"conditions": []any{map[string]any{"type": "Available", "status": "True"},
				map[string]any{"type": "Progressing", "status": "True", "reason": "NewReplicaSetAvailable"}}}
	case "DaemonSet":
		o["status"] = map[string]any{"observedGeneration": 1, "desiredNumberScheduled": 1, "currentNumberScheduled": 1,
			"updatedNumberScheduled": 1, "numberAvailable": 1, "numberReady": 1}
	case "CustomResourceDefinition":
		o["status"] = map[string]any{"conditions": []any{map[string]any{"type": "Established", "status": "True"},
			map[string]any{"type": "NamesAccepted", "status": "True"}}}
	}
}

func (f *fakeAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	write := func(code int, v any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	notFound := func() {
		write(http.StatusNotFound, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	switch path {
	case "/api":
		write(200, map[string]any{"kind": "APIVersions", "versions": []string{"v1"}})
		return
	case "/apis":
		var groups []any
		for _, g := range []string{"apps", "rbac.authorization.k8s.io", "apiextensions.k8s.io"} {
			gv := g + "/v1"
			groups = append(groups, map[string]any{"name": g, "versions": []any{map[string]any{"groupVersion": gv, "version": "v1"}},
				"preferredVersion": map[string]any{"groupVersion": gv, "version": "v1"}})
		}
		write(200, map[string]any{"kind": "APIGroupList", "apiVersion": "v1", "groups": groups})
		return
	}
	// Discovery of one group version.
	for _, gv := range []string{"v1", "apps/v1", "rbac.authorization.k8s.io/v1", "apiextensions.k8s.io/v1"} {
		prefix := "/apis/" + gv
		if gv == "v1" {
			prefix = "/api/v1"
		}
		if path != prefix {
			continue
		}
		var rs []any
		for _, x := range fakeResources {
			if x.gv == gv {
				rs = append(rs, map[string]any{"name": x.resource, "singularName": strings.ToLower(x.kind), "namespaced": x.namespaced, "kind": x.kind,
					"verbs": []string{"get", "list", "watch", "create", "update", "patch", "delete"}})
			}
		}
		write(200, map[string]any{"kind": "APIResourceList", "apiVersion": "v1", "groupVersion": gv, "resources": rs})
		return
	}
	// An object or a collection.
	var group, rest string
	switch {
	case strings.HasPrefix(path, "/api/v1/"):
		rest = strings.TrimPrefix(path, "/api/v1/")
	case strings.HasPrefix(path, "/apis/"):
		parts := strings.SplitN(strings.TrimPrefix(path, "/apis/"), "/", 3)
		if len(parts) < 3 {
			notFound()
			return
		}
		group, rest = parts[0], parts[2]
	default:
		notFound()
		return
	}
	parts := strings.Split(rest, "/")
	var ns, resource, name string
	switch {
	case len(parts) >= 3 && parts[0] == "namespaces":
		ns, resource = parts[1], parts[2]
		if len(parts) == 4 {
			name = parts[3]
		}
	case len(parts) <= 2:
		resource = parts[0]
		if len(parts) == 2 {
			name = parts[1]
		}
	default:
		notFound()
		return
	}
	var kind, gv string
	for _, x := range fakeResources {
		g, _, _ := strings.Cut(x.gv, "/")
		if x.gv == "v1" {
			g = ""
		}
		if g == group && x.resource == resource {
			kind, gv = x.kind, x.gv
		}
	}
	if kind == "" {
		notFound()
		return
	}
	body, _ := io.ReadAll(r.Body)
	dry := r.URL.Query().Get("dryRun") != ""
	f.mu.Lock()
	k := f.key(group, resource, ns, name)
	have, exists := f.objs[k]
	f.mu.Unlock()
	rec := func(verb string) { f.record(call{verb, group, resource, ns, name}) }
	if r.Method != http.MethodGet && !dry {
		f.mu.Lock()
		f.wrote = append(f.wrote, call{r.Method, group, resource, ns, name})
		f.mu.Unlock()
	}
	switch r.Method {
	case http.MethodGet:
		if name == "" {
			rec("list")
			var items []any
			f.mu.Lock()
			for key, o := range f.objs {
				if strings.HasPrefix(key, f.key(group, resource, ns, "")) || (ns == "" && strings.HasPrefix(key, group+"/"+resource+"/")) {
					items = append(items, o)
				}
			}
			f.mu.Unlock()
			write(200, map[string]any{"apiVersion": gv, "kind": kind + "List", "metadata": map[string]any{"resourceVersion": "1"}, "items": items})
			return
		}
		rec("get")
		if !exists {
			notFound()
			return
		}
		write(200, have)
	case http.MethodPatch:
		rec("patch")
		if !exists {
			// A server-side apply that creates the object is authorized
			// as a create as well.
			rec("create")
		}
		o := map[string]any{}
		if err := json.Unmarshal(body, &o); err != nil {
			write(http.StatusBadRequest, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "code": 400})
			return
		}
		o["apiVersion"], o["kind"] = gv, kind
		ready(o)
		if !dry {
			f.mu.Lock()
			f.objs[k] = o
			f.mu.Unlock()
		}
		write(200, o)
	case http.MethodPut, http.MethodPost:
		verb := "update"
		if r.Method == http.MethodPost {
			verb = "create"
		}
		o := map[string]any{}
		if err := json.Unmarshal(body, &o); err != nil {
			write(http.StatusBadRequest, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "code": 400})
			return
		}
		o["apiVersion"], o["kind"] = gv, kind
		meta, _ := o["metadata"].(map[string]any)
		if name == "" && meta != nil {
			name, _ = meta["name"].(string)
		}
		if r.Method == http.MethodPost {
			f.record(call{verb, group, resource, ns, ""})
		} else {
			rec(verb)
		}
		ready(o)
		if !dry {
			f.mu.Lock()
			f.objs[f.key(group, resource, ns, name)] = o
			f.mu.Unlock()
		}
		write(map[bool]int{true: 201, false: 200}[r.Method == http.MethodPost], o)
	case http.MethodDelete:
		rec("delete")
		f.mu.Lock()
		delete(f.objs, k)
		f.mu.Unlock()
		write(200, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Success"})
	default:
		write(http.StatusMethodNotAllowed, map[string]any{"kind": "Status", "apiVersion": "v1", "status": "Failure", "code": 405})
	}
}

// stale are objects an older Talos rendered and the inventory lists, one
// of every kind the sync may prune (a CRD it never prunes).
var stale = []struct{ group, resource, kind, ns, name string }{
	{"", "configmaps", "ConfigMap", "kube-system", "old-cm"},
	{"", "secrets", "Secret", "kube-system", "bootstrap-token-0ld000"},
	{"", "serviceaccounts", "ServiceAccount", "kube-system", "old-sa"},
	{"", "services", "Service", "kube-system", "old-svc"},
	{"apps", "deployments", "Deployment", "kube-system", "old-deploy"},
	{"apps", "daemonsets", "DaemonSet", "kube-system", "old-ds"},
	{"rbac.authorization.k8s.io", "clusterroles", "ClusterRole", "", "old-role"},
	{"rbac.authorization.k8s.io", "clusterrolebindings", "ClusterRoleBinding", "", "old-binding"},
}

// The calls the sync makes of the Kubernetes API through the library, as
// New makes it, are exactly the rights it holds for them (SyncRights):
// every call is covered by a right of its namespace (kube-system, or none
// for a cluster-wide kind), one that names an object covers that object
// alone, and every right is used by some call. A right nobody uses, or a
// call no right covers, goes red. The drain's cluster-wide rights
// (nodes.Rights) cover their calls in any namespace, as a ClusterRole
// does. Escalate and bind are asked by the API server of itself, not
// called: they are left out of "used". Two syncs run: one on a cluster
// with no inventory yet (the library creates it), then one whose
// inventory lists an object of every kind the sync may prune.
func TestTheSyncCallsAreItsRights(t *testing.T) {
	api := &fakeAPI{objs: map[string]map[string]any{}}
	api.objs[api.key("", "namespaces", "", "kube-system")] = map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "kube-system"}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	s, err := New(Config{TalosConfig: "/nonexistent/talosconfig", Kube: &rest.Config{Host: srv.URL, ContentType: "application/json"},
		Log: slog.New(slog.DiscardHandler), Wide: func(context.Context) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	// Every kind the sync applies, as a control plane renders it.
	objs := append(rendered("v1.37.2"),
		obj("v1", "Service", "kube-system", "kube-dns", map[string]any{"spec": map[string]any{"ports": []any{map[string]any{"port": int64(53)}}}}),
		obj("apps/v1", "Deployment", "kube-system", "coredns", map[string]any{"spec": map[string]any{"replicas": int64(1),
			"selector": map[string]any{"matchLabels": map[string]any{"k8s-app": "kube-dns"}}}}),
		obj("rbac.authorization.k8s.io/v1", "ClusterRoleBinding", "", "system:flannel", map[string]any{
			"roleRef":  map[string]any{"apiGroup": "rbac.authorization.k8s.io", "kind": "ClusterRole", "name": "system:flannel"},
			"subjects": []any{}}),
	)
	s.read = func(context.Context, string) ([]*unstructured.Unstructured, error) {
		out := make([]*unstructured.Unstructured, 0, len(objs))
		for _, o := range objs {
			out = append(out, o.DeepCopy())
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if why := s.Sync(ctx, "10.0.0.10", "v1.37.2", nil, 1, testProxies); why != "" {
		t.Fatalf("the first sync against the fake API: %q", why)
	}
	inv := api.key("", "configmaps", "kube-system", InventoryName)
	api.mu.Lock()
	data, _ := api.objs[inv]["data"].(map[string]any)
	if data == nil {
		data = map[string]any{}
		api.objs[inv]["data"] = data
	}
	for _, o := range stale {
		gk := o.kind
		data[o.ns+"_"+o.name+"_"+o.group+"_"+gk] = ""
		m := map[string]any{"name": o.name, "annotations": map[string]any{"config.k8s.io/owning-inventory": InventoryName}}
		if o.ns != "" {
			m["namespace"] = o.ns
		}
		gv := "v1"
		if o.group != "" {
			gv = o.group + "/v1"
		}
		api.objs[api.key(o.group, o.resource, o.ns, o.name)] = map[string]any{"apiVersion": gv, "kind": o.kind, "metadata": m}
	}
	api.mu.Unlock()
	if why := s.Sync(ctx, "10.0.0.10", "v1.37.2", nil, 1, testProxies); why != "" {
		t.Fatalf("the second sync against the fake API: %q", why)
	}
	api.mu.Lock()
	calls := slices.Clone(api.calls)
	for _, o := range stale {
		if _, ok := api.objs[api.key(o.group, o.resource, o.ns, o.name)]; ok {
			t.Errorf("the sync did not prune %s %s", o.kind, o.name)
		}
	}
	api.mu.Unlock()
	seen := map[call]bool{}
	for _, c := range calls {
		if !seen[c] {
			seen[c] = true
			t.Logf("call: %s %s/%s ns=%q name=%q", c.verb, c.group, c.resource, c.namespace, c.name)
		}
	}
	covers := func(r authorizationv1.ResourceAttributes, c call, anyNamespace bool) bool {
		return r.Verb == c.verb && r.Group == c.group && r.Resource == c.resource && r.Subresource == "" &&
			(r.Namespace == c.namespace || anyNamespace && r.Namespace == "") && (r.Name == "" || r.Name == c.name)
	}
	used := map[authorizationv1.ResourceAttributes]bool{}
	for _, c := range calls {
		found := false
		for _, r := range SyncRights {
			if covers(r, c, false) {
				found, used[r] = true, true
			}
		}
		for _, r := range nodes.Rights {
			found = found || covers(r, c, true)
		}
		if !found {
			t.Errorf("a call no right of the sync covers: %s %s/%s in %q named %q", c.verb, c.group, c.resource, c.namespace, c.name)
		}
	}
	for _, r := range SyncRights {
		if !used[r] && r.Verb != "escalate" && r.Verb != "bind" {
			t.Errorf("a right of the sync that no call used: %+v", r)
		}
	}
}

// The dry run writes nothing at all, the inventory included, which the
// library makes for a sync where the cluster has none: through the Syncer
// New makes, on a cluster that never had one.
func TestThePreviewNewMakesWritesNothing(t *testing.T) {
	api := &fakeAPI{objs: map[string]map[string]any{}}
	api.objs[api.key("", "namespaces", "", "kube-system")] = map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "kube-system"}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	s, err := New(Config{TalosConfig: "/nonexistent/talosconfig", Kube: &rest.Config{Host: srv.URL, ContentType: "application/json"},
		Log: slog.New(slog.DiscardHandler), Wide: func(context.Context) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	s.read = func(context.Context, string) ([]*unstructured.Unstructured, error) { return rendered("v1.37.2"), nil }
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	got, read := s.Preview(ctx, "v1.37.2", []string{"10.0.0.10"})
	if !read || len(got) == 0 {
		t.Fatalf("the preview: %v %v", got, read)
	}
	if len(api.objs) != 1 {
		t.Errorf("the preview left %d objects in a cluster that had one: %v", len(api.objs), slices.Collect(maps.Keys(api.objs)))
	}
	if len(api.wrote) != 0 {
		t.Errorf("the preview made calls that are no dry run: %v", api.wrote)
	}
}

// The guard on deletes is wired into the manager New makes, not only into
// the test's: through it, the library's prune deletes, of the stale
// objects an inventory lists, only one that carries Talos's mark and is
// neither a CRD nor a Namespace. One of each of those two (marked, so that
// only the kind refuses them) and an unmarked ConfigMap stay; the sync says
// the last with its own word.
func TestNewHoldsTheLibrarysDeletes(t *testing.T) {
	api := &fakeAPI{objs: map[string]map[string]any{}}
	api.objs[api.key("", "namespaces", "", "kube-system")] = map[string]any{"apiVersion": "v1", "kind": "Namespace", "metadata": map[string]any{"name": "kube-system"}}
	srv := httptest.NewServer(api)
	defer srv.Close()
	s, err := New(Config{TalosConfig: "/nonexistent/talosconfig", Kube: &rest.Config{Host: srv.URL, ContentType: "application/json"},
		Log: slog.New(slog.DiscardHandler), Wide: func(context.Context) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	objs := rendered("v1.37.2")
	s.read = func(context.Context, string) ([]*unstructured.Unstructured, error) {
		out := make([]*unstructured.Unstructured, 0, len(objs))
		for _, o := range objs {
			out = append(out, o.DeepCopy())
		}
		return out, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	if why := s.Sync(ctx, "10.0.0.10", "v1.37.2", nil, 1, testProxies); why != "" {
		t.Fatalf("the first sync against the fake API: %q", why)
	}
	type st struct{ group, resource, kind, ns, name, mark string }
	add := func(list ...st) {
		api.mu.Lock()
		defer api.mu.Unlock()
		inv := api.key("", "configmaps", "kube-system", InventoryName)
		data, _ := api.objs[inv]["data"].(map[string]any)
		if data == nil {
			data = map[string]any{}
			api.objs[inv]["data"] = data
		}
		for _, o := range list {
			data[o.ns+"_"+o.name+"_"+o.group+"_"+o.kind] = ""
			m := map[string]any{"name": o.name}
			if o.mark != "" {
				m["annotations"] = map[string]any{"config.k8s.io/owning-inventory": o.mark}
			}
			if o.ns != "" {
				m["namespace"] = o.ns
			}
			gv := "v1"
			if o.group != "" {
				gv = o.group + "/v1"
			}
			api.objs[api.key(o.group, o.resource, o.ns, o.name)] = map[string]any{"apiVersion": gv, "kind": o.kind, "metadata": m}
		}
	}
	there := func(o st) bool {
		api.mu.Lock()
		defer api.mu.Unlock()
		_, ok := api.objs[api.key(o.group, o.resource, o.ns, o.name)]
		return ok
	}
	crdStale := st{"apiextensions.k8s.io", "customresourcedefinitions", "CustomResourceDefinition", "", "olds.example.com", InventoryName}
	prod := st{"", "namespaces", "Namespace", "", "prod", InventoryName}
	unmarked := st{"", "configmaps", "ConfigMap", "kube-system", "owners-own", ""}
	talos := st{"", "configmaps", "ConfigMap", "kube-system", "talos-stale", InventoryName}
	add(crdStale, prod, unmarked, talos)

	// The manager New makes, called as the sync calls it, past the checks
	// that refuse the first two before any apply.
	m, err := s.manager(ctx)
	if err != nil {
		t.Fatal(err)
	}
	in, err := s.read(ctx, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Apply(ctx, in, ssa.ApplyOptions{InventoryPolicy: ssa.InventoryPolicyAdoptIfNoInventory}); err == nil {
		t.Error("the apply refused a delete and said nothing")
	}
	for _, o := range []st{crdStale, prod, unmarked} {
		if !there(o) {
			t.Errorf("the manager New makes deleted %s %s", o.kind, o.name)
		}
	}
	if there(talos) {
		t.Error("Talos's own stale ConfigMap was not deleted")
	}

	// The sync itself, with only the unmarked object stale: its own word.
	api.mu.Lock()
	inv := api.key("", "configmaps", "kube-system", InventoryName)
	api.objs[inv]["data"] = map[string]any{}
	api.mu.Unlock()
	add(unmarked)
	if why := s.Sync(ctx, "10.0.0.10", "v1.37.2", nil, 1, testProxies); why != "manifestsNotOwned" {
		t.Errorf("the sync, an unmarked stale object: %q", why)
	}
	if !there(unmarked) {
		t.Error("the sync deleted an object of the inventory that carries no inventory annotation")
	}
}
