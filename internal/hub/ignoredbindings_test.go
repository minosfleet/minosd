package hub

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// TestRunSaysWhichBindingsGrantNothing: a hub started on a store that holds
// a binding of admin on chosen clusters, made before the hub refused it,
// says at start, once, that the binding grants nothing, who it names, on
// which clusters, and to replace it with operator. A binding that grants is
// not named.
func TestRunSaysWhichBindingsGrantNothing(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	now := store.Micros(time.Now())
	if err := st.Write(ctx, func(q store.Queries) error {
		if err := q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-old-admin", SubjectKind: "group", SubjectID: "ops-of-one", Role: "admin", Scope: "clusters",
			ClusterIds: `["cl-one"]`, Etag: "e1", CreatedAt: now}); err != nil {
			return err
		}
		return q.InsertRoleBinding(ctx, store.RoleBinding{ID: "rb-fine", SubjectKind: "group", SubjectID: "ops", Role: "operator", Scope: "clusters",
			ClusterIds: `["cl-one"]`, Etag: "e2", CreatedAt: now})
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
		"--drain-delay", "100ms", "--shutdown-grace", "2s",
	), noEnv, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Listeners = listeners
	logs := &lockedBuffer{}
	runCtx, stop := context.WithCancel(ctx)
	defer stop()
	ended := make(chan error, 1)
	go func() { ended <- Run(runCtx, cfg, "v0.0.0-test", logs) }()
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
	stop()
	select {
	case err := <-ended:
		if err != nil {
			t.Fatalf("Run: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatalf("the hub did not stop; log:\n%s", logs)
	}

	var said []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "role binding ignored") {
			said = append(said, line)
		}
	}
	if len(said) != 1 {
		t.Fatalf("%d lines about ignored bindings, want 1; log:\n%s", len(said), logs)
	}
	for _, want := range []string{`"level":"WARN"`, `"roleBinding":"rb-old-admin"`, `"subjectId":"ops-of-one"`, `cl-one`, "replace it with operator"} {
		if !strings.Contains(said[0], want) {
			t.Errorf("the line about the ignored binding does not say %s: %s", want, said[0])
		}
	}
}
