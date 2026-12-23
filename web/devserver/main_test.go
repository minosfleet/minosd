//go:build devserver

package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/web"
)

// TestDemoFleet checks that the demo fleet reaches the states the interface
// shows, as the API reports them.
func TestDemoFleet(t *testing.T) {
	srv := memory.New(time.Millisecond)
	srv.PatchesStart = true
	if err := seed(srv, "demo", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	h, err := newHandler(srv, "")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()

	res, err := http.Get(ts.URL + "/api/v1alpha1/clusters?pageSize=200")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var page server.ClusterPage
	if err := json.NewDecoder(res.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if len(page.Items) != len(demoFleet) || page.NextCursor != nil {
		t.Fatalf("%d clusters (next %v), want %d on one page", len(page.Items), page.NextCursor, len(demoFleet))
	}
	seen := map[string]bool{}
	for _, c := range page.Items {
		seen[string(c.Attachment.State)] = true
		if o := c.Observed; o != nil {
			seen[string(o.Health)] = true
			if o.Machines.Ready < o.Machines.Total {
				seen["not ready"] = true
			}
			if len(o.TalosVersions) > 1 {
				seen["mixed"] = true
			}
		}
	}
	for _, want := range []string{"pending", "connected", "healthy", "degraded", "unhealthy", "unknown", "not ready", "mixed"} {
		if !seen[want] {
			t.Errorf("no cluster of the demo fleet is %s", want)
		}
	}
}

func TestStaticFallsBackToIndex(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html>index"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "app.js"), []byte("js"), 0o600); err != nil {
		t.Fatal(err)
	}
	h, err := newHandler(memory.New(time.Millisecond), dir)
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]string{"/": "index", "/clusters": "index", "/clusters/cl-1": "index", "/app.js": "js"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if !strings.HasSuffix(rec.Body.String(), want) {
			t.Errorf("%s: %q, want %q", path, rec.Body.String(), want)
		}
		if rec.Header().Get("Content-Security-Policy") != web.ContentSecurityPolicy {
			t.Errorf("%s: no content security policy", path)
		}
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1alpha1/nothing", nil))
	if rec.Code != http.StatusNotFound || !strings.Contains(rec.Header().Get("Content-Type"), "problem+json") {
		t.Errorf("an unknown API path: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}
}

// TestDemoIntents: the demo fleet's intents give the Intent tab every state
// to show, counted by the hub's views from the agent's reports: matches,
// differs, absent, invalid, and machines not compared (an outdated report
// and a machine with none).
func TestDemoIntents(t *testing.T) {
	srv := memory.New(time.Millisecond)
	srv.PatchesStart = true
	if err := seed(srv, "demo", time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	h, err := newHandler(srv, "")
	if err != nil {
		t.Fatal(err)
	}
	ts := httptest.NewServer(h)
	defer ts.Close()
	get := func(path string, v any) {
		t.Helper()
		res, err := http.Get(ts.URL + "/api/v1alpha1" + path)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		if res.StatusCode != http.StatusOK {
			t.Fatalf("%s: %s", path, res.Status)
		}
		if err := json.NewDecoder(res.Body).Decode(v); err != nil {
			t.Fatal(err)
		}
	}
	for _, d := range demoIntents {
		var clusters server.ClusterPage
		get("/clusters?name="+d.cluster, &clusters)
		id := clusters.Items[0].Id
		var paths server.IntentPathSummaryPage
		get("/clusters/"+id+"/intent/paths?pageSize=200", &paths)
		total := map[string]int32{}
		for _, p := range paths.Items {
			total["matches"] += p.Matches
			total["differs"] += p.Differs
			total["absent"] += p.Absent
			total["invalid"] += p.Invalid
			total["notCompared"] += p.NotCompared
		}
		var reports server.IntentReportPage
		get("/clusters/"+id+"/intent/reports?pageSize=200", &reports)
		comparisons := map[server.IntentComparison]int{}
		for _, r := range reports.Items {
			comparisons[r.Comparison]++
		}
		t.Logf("%s: %v, %v", d.cluster, total, comparisons)
		if total["matches"] == 0 || total["invalid"] == 0 || total["notCompared"] == 0 {
			t.Errorf("%s: counts %v", d.cluster, total)
		}
		// Two of the text (nameservers on two workers), one of the workers' layer (on prod-us-gw-w-020).
		if d.cluster == "prod-us-gw" && (total["differs"] != 3 || total["absent"] != 1 || comparisons[server.Outdated] != 1) {
			t.Errorf("prod-us-gw: counts %v, comparisons %v", total, comparisons)
		}
		if d.cluster == "prod-us-batch" && comparisons[server.None] != 1 {
			t.Errorf("prod-us-batch: comparisons %v", comparisons)
		}
	}
}
