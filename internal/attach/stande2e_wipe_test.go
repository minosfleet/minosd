//go:build stand

package attach

// The hub loses its store, run by "make stand-wipe": the end-to-end stand
// test of stande2e_test.go, with two losses between the first view and the
// final detach. Each one is what an operator lives through when the hub's
// database file is gone, and is recovered the way the operator's
// documentation says (docs/faq.md, "The hub lost its state"):
//
//  1. the store's files go and the link CA's two files are kept (a lost
//     database volume with the CA backed up): the new hub loads the same CA;
//  2. the store's files and the CA's files go (everything lost): the new
//     hub makes a new CA, which minosctl attach then hands to the agent.
//
// After each: the hub starts on an empty store at the same addresses, the
// person signs in again and makes a new token, the API creates the cluster
// and a join token anew, the owner runs "minosctl detach" with the record
// file of the earlier attach (it needs no hub), then "minosctl attach
// --apply" with the new id and token. The view the API then shows is held
// against the cluster (talosctl and kubectl) and against the view the old
// hub showed just before the loss: the same, except for what is the hub's
// own (wipeHubOwn). Between the detach and the attach the cluster is
// compared with the snapshot taken before the first attach: the detach
// leaves exactly what the inventory says Talos leaves.
//
// Before each loss the store's files and the hub's log are scanned for the
// run's tokens and the cluster's key material, since they are deleted then.

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eWipeTime is the time the two losses add to the body of a line.
const e2eWipeTime = 20 * time.Minute

// wipeHubOwn are the fields of the API's answers that are the hub's own and
// not read from the cluster: the ids it makes, its own times and records,
// and the cursors of its pages. They are left out of the comparison. A
// machine's id is the hub's (derived from the cluster's id): machines are
// named by their hostname instead, wherever an id of one appears.
var wipeHubOwn = []string{
	"cluster.id", "cluster.createdAt", "cluster.etag",
	"cluster.attachment.attachedAt", "cluster.attachment.lastSeenAt",
	"cluster.observed.observedAt",
	"machines.nextCursor", "machines.items[].id", "machines.items[].clusterId", "machines.items[].lastSeenAt",
	"health.clusterId", "health.observedAt",
	// Since when the hub itself has seen a condition (the contract's words):
	// a new hub begins to see it anew.
	"health.conditions[].since",
	// How the machines compare with the configuration entered in the hub.
	// The run enters one and never applies it: entered and not delivered is
	// what a lost hub takes with it.
	"cluster.observed.intent",
}

// wipeRun is what the losses need of the run of standEndToEnd.
type wipeRun struct {
	t      *testing.T
	a      *Access
	facts  *Facts
	hub    *e2eHub
	idp    *e2eIDP
	name   string
	truth  *e2eTruth
	before *snapshot
	// attach runs minosctl attach --apply for the cluster id with the join
	// token in joinFile, writing into out; it makes out the record that
	// detach uses from then on.
	attach func(clusterID, joinFile, out string) error
	// detach runs minosctl detach with the current record file.
	detach func() (string, error)
	// scanAgentLog reads the whole log of the agent's pods and scans it.
	scanAgentLog func(when string)
	// plant is STAND_PLANT; with "wipe" a line is added to the view before
	// the first loss, and caught is set when the comparison finds it.
	plant  string
	caught *string
}

// wipeView reads what the API shows of a cluster: the cluster, its
// machines and its health, as JSON, with the hub's own
// fields taken out, machine ids replaced by hostnames and every list in a
// fixed order. It returns the view flattened to path=value lines.
func wipeView(h *e2eHub, clusterID string) (lines []string, observed bool, err error) {
	read := func(path string) (any, error) {
		var v any
		if code := h.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+path, nil, nil, &v); code != http.StatusOK {
			return nil, fmt.Errorf("GET %s: %d", path, code)
		}
		return v, nil
	}
	view := map[string]any{}
	for name, path := range map[string]string{"cluster": "", "machines": "/machines", "health": "/health"} {
		v, err := read(path)
		if err != nil {
			return nil, false, err
		}
		view[name] = v
	}
	if c, ok := view["cluster"].(map[string]any); ok && c["observed"] != nil {
		observed = true
	}
	// A machine is named by its hostname: one without a hostname, or two
	// with the same, could not be told apart across the two hubs.
	names := map[string]string{clusterID: "(the cluster's id)"}
	hosts := map[string]bool{}
	if m, ok := view["machines"].(map[string]any); ok {
		items, _ := m["items"].([]any)
		for _, it := range items {
			o, _ := it.(map[string]any)
			id, _ := o["id"].(string)
			host, _ := o["hostname"].(string)
			switch {
			case id == "":
				return nil, false, errors.New("a machine without an id")
			case host == "":
				return nil, false, fmt.Errorf("machine %s has no hostname: it cannot be named across the two hubs", id)
			case hosts[host]:
				return nil, false, fmt.Errorf("two machines have the hostname %q: they cannot be told apart across the two hubs", host)
			}
			hosts[host] = true
			names[id] = "(the machine " + host + ")"
		}
	}
	wipeOwnRemoved(view)
	flat := map[string]string{}
	wipeFlatten("", normalizeIDs(view, names), flat)
	for _, own := range wipeHubOwn {
		for k := range flat {
			if k == own || strings.HasPrefix(k, own+".") {
				delete(flat, k)
			}
		}
	}
	for k, v := range flat {
		lines = append(lines, k+"="+v)
	}
	sort.Strings(lines)
	return lines, observed, nil
}

// normalizeIDs replaces every string that is a hub id with its name, and
// sorts every list by the JSON of its elements: the hub lists machines by
// their ids, which differ between two hubs.
func normalizeIDs(v any, names map[string]string) any {
	switch x := v.(type) {
	case string:
		if n, ok := names[x]; ok {
			return n
		}
		return x
	case map[string]any:
		out := map[string]any{}
		for k, e := range x {
			out[k] = normalizeIDs(e, names)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			out[i] = normalizeIDs(e, names)
		}
		sort.SliceStable(out, func(i, j int) bool {
			a, _ := json.Marshal(out[i])
			b, _ := json.Marshal(out[j])
			return bytes.Compare(a, b) < 0
		})
		return out
	default:
		return x
	}
}

// wipeFlatten writes v as path=value pairs. The elements of a list are
// named by their position; the hub's own fields of list elements were
// taken out before (wipeOwnRemoved), and the lists are sorted.
func wipeFlatten(prefix string, v any, out map[string]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			p := k
			if prefix != "" {
				p = prefix + "." + k
			}
			wipeFlatten(p, e, out)
		}
	case []any:
		if len(x) == 0 {
			out[prefix] = "[]"
		}
		for i, e := range x {
			wipeFlatten(fmt.Sprintf("%s[%d]", prefix, i), e, out)
		}
	default:
		b, _ := json.Marshal(x)
		out[prefix] = string(b)
	}
}

// wipeOwnRemoved takes the hub's own fields out of list elements before the
// lists are sorted, so that their order is the order of what the cluster
// says.
func wipeOwnRemoved(view map[string]any) {
	for _, own := range wipeHubOwn {
		parts := strings.SplitN(own, "[].", 2)
		if len(parts) != 2 {
			continue
		}
		path := strings.Split(parts[0], ".")
		var cur any = view
		for _, p := range path {
			m, _ := cur.(map[string]any)
			cur = m[p]
		}
		items, _ := cur.([]any)
		for _, it := range items {
			if o, ok := it.(map[string]any); ok {
				delete(o, parts[1])
			}
		}
	}
}

// wipeDiff returns the lines that are in one view and not in the other.
func wipeDiff(before, after []string) (diff []string) {
	in := func(list []string) map[string]bool {
		m := map[string]bool{}
		for _, l := range list {
			m[l] = true
		}
		return m
	}
	b, a := in(before), in(after)
	for _, l := range before {
		if !a[l] {
			diff = append(diff, "before the loss only: "+l)
		}
	}
	for _, l := range after {
		if !b[l] {
			diff = append(diff, "after the loss only:  "+l)
		}
	}
	return diff
}

// standWipe runs the two losses on the cluster clusterID and returns the id
// the cluster has in the hub after them.
func standWipe(w *wipeRun, clusterID string) string {
	t, hub := w.t, w.hub
	for i, keepCA := range []bool{true, false} {
		what := "the store lost, the link CA kept"
		if !keepCA {
			what = "the store and the link CA lost"
		}
		t.Logf("LOSS %d: %s", i+1, what)
		// The view of the old hub, just before the loss.
		before, observed, err := wipeView(hub, clusterID)
		if err != nil || !observed {
			t.Fatalf("loss %d: the view before the loss cannot be read (observed %v): %v", i+1, observed, err)
		}
		if w.plant == e2ePlantWipe && i == 0 {
			before = append(before, `machines.items[0].versions.talos="`+e2ePlanted+`"`)
		}
		w.scanAgentLog(fmt.Sprintf("before loss %d", i+1))
		caBefore, err := os.ReadFile(hub.caFile)
		if err != nil {
			t.Fatalf("loss %d: the link CA's certificate cannot be read: %v", i+1, err)
		}

		lost := time.Now()
		hub.stop()
		hub.scanFiles(fmt.Sprintf("before loss %d", i+1))
		files := hub.storeFiles()
		remove := append([]string(nil), files...)
		if !keepCA {
			remove = append(remove, hub.caFile, filepath.Join(hub.dir, "link-ca.key"))
		}
		for _, f := range remove {
			// Only the test's own files, in its own directory.
			if filepath.Dir(f) != hub.dir {
				t.Fatalf("loss %d: %s is not in the test's directory %s; nothing is deleted", i+1, f, hub.dir)
			}
		}
		for _, f := range remove {
			if err := os.Remove(f); err != nil {
				t.Fatalf("loss %d: %s cannot be deleted: %v", i+1, filepath.Base(f), err)
			}
		}
		t.Logf("loss %d: the hub stopped; deleted %d files: %s", i+1, len(remove), baseNames(remove))
		if err := hub.launch(); err != nil {
			t.Fatalf("loss %d: %v", i+1, err)
		}
		hub.waitReady()
		caAfter, err := os.ReadFile(hub.caFile)
		if err != nil {
			t.Fatalf("loss %d: the new hub's link CA cannot be read: %v", i+1, err)
		}
		if keepCA != bytes.Equal(caBefore, caAfter) {
			t.Fatalf("loss %d: the new hub's link CA is the old one: %v, want %v", i+1, !keepCA, keepCA)
		}

		// The new hub knows nobody and nothing: sign in, a token, the
		// cluster and a join token, as after an install.
		hub.bearer = ""
		session := hub.signIn(w.idp)
		var token client.TokenIssued
		if code := hub.call(http.MethodPost, "/api/v1alpha1/tokens", session, client.TokenCreate{
			ClusterIds: []string{}, Description: "stand-wipe", ExpiresAt: time.Now().Add(2 * time.Hour), Role: client.Operator, Scope: client.ScopeFleet,
		}, &token); code != http.StatusCreated || token.Secret == "" {
			t.Fatalf("loss %d: creating a token on the new hub: %d", i+1, code)
		}
		hub.bearer = token.Secret
		hub.secrets = append(hub.secrets, token.Secret)
		var page client.ClusterPage
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters", nil, nil, &page); code != http.StatusOK || len(page.Items) != 0 {
			t.Fatalf("loss %d: the new hub lists clusters: %d, %d of them, want none", i+1, code, len(page.Items))
		}
		var cluster client.Cluster
		if code := hub.call(http.MethodPost, "/api/v1alpha1/clusters", nil, client.ClusterCreate{Name: w.name}, &cluster); code != http.StatusCreated || cluster.Id == "" {
			t.Fatalf("loss %d: creating the cluster on the new hub: %d", i+1, code)
		}
		var join client.JoinTokenIssued
		if code := hub.call(http.MethodPost, "/api/v1alpha1/clusters/"+cluster.Id+"/join-tokens", nil,
			client.JoinTokenCreate{ExpiresAt: time.Now().Add(30 * time.Minute)}, &join); code != http.StatusCreated || join.Secret == "" {
			t.Fatalf("loss %d: creating a join token on the new hub: %d", i+1, code)
		}
		hub.secrets = append(hub.secrets, join.Secret)
		joinFile := filepath.Join(hub.dir, fmt.Sprintf("join-token-%d", i+2))
		if err := os.WriteFile(joinFile, []byte(join.Secret), 0o600); err != nil {
			t.Fatal(err)
		}

		// The owner: detach with the record of the earlier attach, which
		// needs no hub, then attach to the new hub.
		report, err := w.detach()
		if err != nil {
			t.Fatalf("loss %d: minosctl detach: %v\n%s", i+1, err, report)
		}
		plan, err := w.a.BuildPlan(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if len(plan.Ours) != 0 || plan.NamespaceExists || plan.RecordExists {
			t.Errorf("loss %d: after detach: objects %v, namespace %v, record %v", i+1, plan.Ours, plan.NamespaceExists, plan.RecordExists)
		}
		mid := takeSnapshot(t, w.a, plan.Facts)
		unexpected, _ := compare(w.before, mid)
		for _, u := range unexpected {
			t.Errorf("loss %d: after detach the cluster differs from the snapshot before the first attach: %s", i+1, u)
		}
		t.Logf("loss %d: detached; %d differences from the snapshot before the first attach beyond what Talos leaves", i+1, len(unexpected))
		started := time.Now()
		if err := w.attach(cluster.Id, joinFile, filepath.Join(hub.dir, fmt.Sprintf("attach-%d", i+2))); err != nil {
			t.Fatalf("loss %d: %v", i+1, err)
		}
		clusterID = cluster.Id

		// The view comes back, read from the cluster.
		var after []string
		for deadline := time.Now().Add(5 * time.Minute); ; time.Sleep(2 * time.Second) {
			var observed bool
			after, observed, err = wipeView(hub, clusterID)
			if err != nil {
				t.Fatalf("loss %d: %v", i+1, err)
			}
			if observed {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("loss %d: the new hub shows no view of the cluster %s after attach\nThe hub's log:\n%s", i+1, time.Since(started).Round(time.Second), hub.logTail())
			}
		}
		seen := time.Now()
		var machines client.MachinePage
		var health client.ClusterHealth
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID, nil, nil, &cluster); code != http.StatusOK {
			t.Fatalf("loss %d: reading the cluster: %d", i+1, code)
		}
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/machines", nil, nil, &machines); code != http.StatusOK {
			t.Fatalf("loss %d: listing the machines: %d", i+1, code)
		}
		if code := hub.call(http.MethodGet, "/api/v1alpha1/clusters/"+clusterID+"/health", nil, nil, &health); code != http.StatusOK {
			t.Fatalf("loss %d: reading the health: %d", i+1, code)
		}
		for _, wrong := range checkE2EView(w.truth, &cluster, machines.Items, &health) {
			t.Errorf("loss %d: the new hub's view of the cluster is not what the cluster says: %s", i+1, wrong)
		}
		// The same view as before the loss. A difference is looked at
		// again on the next report: a view that changed between two reads of
		// a live cluster is not a loss. One that stays is.
		diff := wipeDiff(before, after)
		for tries := 0; len(diff) > 0 && tries < 3; tries++ {
			t.Logf("loss %d: the view differs from the one before the loss in %d lines; reading it again after the agent's next report", i+1, len(diff))
			time.Sleep(run60s)
			if after, _, err = wipeView(hub, clusterID); err != nil {
				t.Fatalf("loss %d: %v", i+1, err)
			}
			diff = wipeDiff(before, after)
		}
		// Both views are scanned before any line of them is printed: a view
		// with key material is not printed, nor are its differences.
		shown := strings.Join(after, "\n")
		hits := scanKeys([]byte(strings.Join(before, "\n")+"\n"+shown), hub.keys)
		if len(hits) > 0 {
			t.Errorf("KEY MATERIAL: the API's view before or after loss %d holds %s; the %d lines that differ are not printed", i+1, strings.Join(hits, ", "), len(diff))
		} else {
			for _, d := range diff {
				if w.plant == e2ePlantWipe && strings.Contains(d, e2ePlanted) {
					*w.caught = "the comparison of the views before and after a loss"
				}
				t.Errorf("loss %d: the view after the loss is not the view before it: %s", i+1, d)
			}
			t.Logf("loss %d: the view, %d lines compared, %d differences; the hub's own fields left out: %s\n%s", i+1, len(after), len(diff), strings.Join(wipeHubOwn, ", "), shown)
		}
		t.Logf("loss %d: from the hub's stop to the view %s; from attach to the view %s", i+1, seen.Sub(lost).Round(time.Second), seen.Sub(started).Round(time.Second))
	}
	return clusterID
}

// run60s is the agent's report period (run.DefaultPeriod), and a little.
const run60s = faultPeriod + 5*time.Second

func baseNames(paths []string) string {
	names := make([]string, len(paths))
	for i, p := range paths {
		names[i] = filepath.Base(p)
	}
	return strings.Join(names, ", ")
}
