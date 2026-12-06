package hub

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// TestRunServesUpgradeTargetsFromTheFactory: a started hub answers the read
// of upgrade targets from the factory its settings name, and asks the
// factory only when the read comes, never at its start. The factory here is
// a transport in the test: no test reaches a real one.
func TestRunServesUpgradeTargetsFromTheFactory(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	token, hash := auth.NewSecret(auth.TokenPrefix)
	now := store.Micros(time.Now())
	if err := st.Write(ctx, func(q store.Queries) error {
		if err := q.InsertUser(ctx, store.User{ID: "us-1", Issuer: "https://idp.example.test", Subject: "alice", Etag: "e", CreatedAt: now}); err != nil {
			return err
		}
		if err := q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-1", SubjectKind: "user", SubjectID: "us-1", Role: "admin", Scope: "fleet", ClusterIds: "[]", Etag: "e", CreatedAt: now}); err != nil {
			return err
		}
		if err := q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-1", SecretHash: hash, Description: "targets", Role: "admin", Scope: "fleet",
			ClusterIds: "[]", ExpiresAt: store.Micros(time.Now().Add(time.Hour)), CreatedAt: now, CreatedBy: "us-1"}); err != nil {
			return err
		}
		return q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: now, AttachmentState: "pending"})
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}

	listeners, addrs := bound(t)
	public := listeners.Public.Addr().String()
	linkDir := t.TempDir()
	cfg, err := LoadConfig(append(addrs,
		"--store-path", path, "--link-public-address", "hub.example.test:8443",
		"--link-ca-cert-file", filepath.Join(linkDir, "link-ca.crt"), "--link-ca-key-file", filepath.Join(linkDir, "link-ca.key"),
		"--public-url", "https://hub.example.test", "--oidc-issuer", "https://idp.example.test", "--oidc-client-id", "minosd",
		"--talos-factory-url", "https://factory.example.test", "--drain-delay", "100ms", "--shutdown-grace", "2s",
	), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	var asked atomic.Int32
	cfg.talosTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		asked.Add(1)
		if r.URL.String() != "https://factory.example.test/versions" {
			return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("")), Request: r}, nil
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
			Body: io.NopCloser(strings.NewReader(`["v1.14.7","v1.15.0-beta.1","v1.13.13"]`)), Request: r}, nil
	})
	cfg.Listeners = listeners
	logs := &lockedBuffer{}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- Run(runCtx, cfg, "v0.0.0-test", logs) }()

	readQuery := func(query string) (int, []byte, error) {
		r, err := http.NewRequest(http.MethodGet, "http://"+public+"/api/v1alpha1/clusters/cl-1/upgrade-targets"+query, nil)
		if err != nil {
			return 0, nil, err
		}
		r.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			return 0, nil, err
		}
		defer resp.Body.Close()
		b, err := io.ReadAll(resp.Body)
		return resp.StatusCode, b, err
	}
	read := func() (int, []byte, error) { return readQuery("") }
	deadline := time.Now().Add(10 * time.Second)
	for {
		if resp, err := http.Get("http://" + public + "/api/v1alpha1/clusters"); err == nil {
			_ = resp.Body.Close()
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hub did not serve; log:\n%s", logs)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if n := asked.Load(); n != 0 {
		t.Errorf("the factory was asked %d times before any read", n)
	}
	code, body, err := read()
	if err != nil {
		t.Fatal(err)
	}
	var got server.UpgradeTargets
	if code != http.StatusOK || json.Unmarshal(body, &got) != nil {
		t.Fatalf("the read: %d %s; log:\n%s", code, body, logs)
	}
	if got.Source != server.TalosVersionSourceFactory || len(got.Versions) != 2 || got.Versions[0].Version != "v1.14.7" || asked.Load() != 1 {
		t.Errorf("the read from the factory: %s, the factory asked %d times", body, asked.Load())
	}
	if code, _, _ := read(); code != http.StatusOK || asked.Load() != 1 {
		t.Errorf("a second read: %d, the factory asked %d times, want once within the hour", code, asked.Load())
	}
	// The read of kind kubernetes comes from the release markers, the
	// default source; a cluster with no version known asks for no minor,
	// so nothing is asked.
	code, body, err = readQuery("?kind=kubernetes")
	var kube server.UpgradeTargets
	if err != nil || code != http.StatusOK || json.Unmarshal(body, &kube) != nil || kube.Kind != server.UpgradeKindKubernetes ||
		kube.Source != server.TalosVersionSourceRelease || len(kube.Versions) != 0 || asked.Load() != 1 {
		t.Errorf("the read of kind kubernetes: %d %s %v, asked %d times", code, body, err, asked.Load())
	}

	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the hub did not stop; log:\n%s", logs)
	}
}

// Only a process that serves the API reads the versions file: a worker or
// a gateway starts whatever the file holds.
func TestTheVersionsFileIsReadOnlyByTheAPI(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "none.json")
	for _, role := range []Role{RoleWorker, RoleGateway} {
		src, kube, err := versionsOf(&Config{Role: role, TalosVersionsFile: missing}, nil)
		if err != nil || src != nil || kube != nil {
			t.Errorf("%s: %v %v %v, want no source and no error", role, src, kube, err)
		}
	}
	if _, _, err := versionsOf(&Config{Role: RoleAPI, TalosVersionsFile: missing}, nil); err == nil {
		t.Error("the API with a missing versions file starts")
	}
}
