package main

import (
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// minosctl lead reads the lead, and changes it with the etag it read; a
// take sends only the etag given, so that what is taken is what was read.
func TestLeadReadsAndChangesTheLead(t *testing.T) {
	var mu sync.Mutex
	var puts []map[string]any
	var ifMatch []string
	putStatus := http.StatusOK
	const lead = `{"clusterId":"cl-1","by":"external","state":"pending","source":"git: lab","writerId":"tk-1","writerLive":true,"etag":"e7",
		"offer":{"at":"2026-12-18T10:00:00Z","count":2,"differences":["layer 1 (role controlplane) has another text","layer 2 (role worker) has another text"],"taken":false}}`
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1alpha1/clusters/cl-1/lead" {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodPut {
			var b map[string]any
			raw, _ := io.ReadAll(r.Body)
			_ = json.Unmarshal(raw, &b)
			mu.Lock()
			puts, ifMatch = append(puts, b), append(ifMatch, r.Header.Get("If-Match"))
			mu.Unlock()
			if putStatus != http.StatusOK {
				w.Header().Set("Content-Type", "application/problem+json")
				w.WriteHeader(putStatus)
				_, _ = fmt.Fprintf(w, `{"type":"about:blank","title":"t","status":%d,"detail":"a reason of the hub"}`, putStatus)
				return
			}
		}
		_, _ = w.Write([]byte(lead))
	}))
	t.Cleanup(ts.Close)
	ca := filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	hub := []string{"--cluster-id", "cl-1", "--hub-url", ts.URL, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}
	lastPut := func() (map[string]any, string) {
		mu.Lock()
		defer mu.Unlock()
		if len(puts) == 0 {
			return nil, ""
		}
		return puts[len(puts)-1], ifMatch[len(ifMatch)-1]
	}

	code, out, errOut := minosctl(append([]string{"config", "source", "show"}, hub...)...)
	for _, want := range []string{"Managed in: git: lab (pending)", "CI token: tk-1, active", "2 differences, not accepted", "  - layer 2 (role worker) has another text", "Etag: e7"} {
		if code != 0 || !strings.Contains(out, want) {
			t.Errorf("show: %d, no %q in\n%s%s", code, want, out, errOut)
		}
	}

	if code, _, errOut := minosctl(append([]string{"config", "source", "take"}, hub...)...); code != 2 || !strings.Contains(errOut, "--etag is required") {
		t.Errorf("a take without --etag: %d %s", code, errOut)
	}
	if code, _, errOut := minosctl(append([]string{"config", "source", "take", "--etag", "e6"}, hub...)...); code != 0 {
		t.Errorf("take: %d %s", code, errOut)
	}
	if b, m := lastPut(); b["takeOffer"] != true || b["by"] != "external" || b["writerId"] != "tk-1" || m != `"e6"` {
		t.Errorf("the take sent %v with If-Match %s", b, m)
	}

	putStatus = http.StatusPreconditionFailed
	if code, _, errOut := minosctl(append([]string{"config", "source", "take", "--etag", "e6"}, hub...)...); code != 1 || !strings.Contains(errOut, "read the differences again") {
		t.Errorf("a stale take: %d %s", code, errOut)
	}
	putStatus = http.StatusForbidden
	if code, _, errOut := minosctl(append([]string{"config", "source", "hub"}, hub...)...); code != 1 || !strings.Contains(errOut, "signed in as themselves") || !strings.Contains(errOut, "a reason of the hub") {
		t.Errorf("a refused take-back: %d %s", code, errOut)
	}
	if b, m := lastPut(); b["by"] != "hub" || b["takeOffer"] != nil || m != `"e7"` {
		t.Errorf("the take-back sent %v with If-Match %s", b, m)
	}
	putStatus = http.StatusOK
	if code, _, errOut := minosctl(append([]string{"config", "source", "external", "--source", "git: other"}, hub...)...); code != 2 || !strings.Contains(errOut, "--writer-id") {
		t.Errorf("external without a writer: %d %s", code, errOut)
	}
	if code, _, errOut := minosctl(append([]string{"config", "source", "external", "--source", "git: other", "--writer-id", "tk-2"}, hub...)...); code != 0 {
		t.Errorf("external: %d %s", code, errOut)
	}
	if b, m := lastPut(); b["by"] != "external" || b["source"] != "git: other" || b["writerId"] != "tk-2" || m != `"e7"` {
		t.Errorf("the move sent %v with If-Match %s", b, m)
	}
}

// A 200 that is not the API's answer (a proxy's page) to a change of the
// lead is an error that says so, not a crash.
func TestLeadDistrustsA200WithoutALead(t *testing.T) {
	url, ca := fakeHub(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"by":"external","state":"active","source":"git","writerId":"tk-1","etag":"e1"}`))
			return
		}
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte("<html>"))
	})
	code, _, errOut := minosctl("config", "source", "hub", "--cluster-id", "cl-1", "--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600))
	if code != 1 || !strings.Contains(errOut, "200 without a source in it") {
		t.Errorf("exit %d %s", code, errOut)
	}
}
