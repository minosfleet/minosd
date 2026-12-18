package main

import (
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// planHub answers a read of cluster cl-1 with observed as the hub would.
func planHub(t *testing.T, observed string) (url, caFile string) {
	t.Helper()
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+goodToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1alpha1/clusters/cl-1" {
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"title":"Not Found","status":404}`))
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"cl-1","name":"example","etag":"e","createdAt":"2026-12-18T00:00:00Z","attachment":{"state":"connected","mode":"observe"},"observed":` + observed + `}`))
	}))
	t.Cleanup(ts.Close)
	caFile = filepath.Join(t.TempDir(), "hub-ca.pem")
	if err := os.WriteFile(caFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: ts.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return ts.URL, caFile
}

func TestDescribePlanRefusesAnOlderVersion(t *testing.T) {
	plan := func(observed string, extra ...string) (int, string, string) {
		url, ca := planHub(t, observed)
		return minosctl(append([]string{"describe", "plan", "-f", exampleDescription, "--cluster-id", "cl-1",
			"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)}, extra...)...)
	}
	view := func(talos, kube string) string {
		return `{"observedAt":"2026-12-18T10:00:00Z","talosVersions":["` + talos + `"],"kubernetesVersions":["` + kube + `"],"health":"healthy","machines":{"total":3,"controlPlane":1,"worker":2,"ready":3}}`
	}
	code, out, errOut := plan(view("v1.14.7", "v1.35.9"))
	if code != 0 || !strings.Contains(out, "talos: v1.14.7, as the cluster runs") || !strings.Contains(out, "kubernetes: an upgrade, v1.35.9 -> v1.36.3; it waits for a person: a push starts no upgrade") {
		t.Errorf("an upgrade: exit %d\n%s\n%s", code, out, errOut)
	}
	code, out, errOut = plan(view("v1.14.7", "v1.37.0"))
	if code != 1 || !strings.Contains(out, "kubernetes: v1.36.3 is older than the cluster runs (v1.37.0); refused") {
		t.Errorf("a stale file: exit %d\n%s\n%s", code, out, errOut)
	}
	// Went back: the cluster runs the file's version, but the hub upgraded it past it.
	back := strings.TrimSuffix(view("v1.14.7", "v1.36.3"), "}") +
		`,"behind":[{"kind":"kubernetes","expected":"v1.37.0","older":["v1.36.3"],"requestId":"up-1","endedAt":"2026-12-18T09:00:00Z","requestedBy":{"kind":"anonymous"}}]}`
	if code, out, _ = plan(back); code != 1 || !strings.Contains(out, "older than the cluster runs (v1.37.0)") {
		t.Errorf("a cluster that went back: exit %d\n%s", code, out)
	}
	url, ca := planHub(t, view("v1.14.7", "v1.36.3"))
	if code, _, errOut = minosctl("describe", "plan", "-f", exampleDescription, "--cluster-id", "cl-9",
		"--hub-url", url, "--hub-ca-file", ca, "--token-file", tokenFile(t, goodToken, 0o600)); code != 1 || !strings.Contains(errOut, "no cluster cl-9") {
		t.Errorf("another cluster: exit %d %s", code, errOut)
	}
}
