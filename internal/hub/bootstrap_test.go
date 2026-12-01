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

// TestRunEnablesTheBootstrapAdmin: the hub's start is the way back into a
// hub where nobody can manage access. Started with a bootstrap admin whose
// user is disabled in the store, it enables that user and says so at
// warning, with an audit entry, before it serves anyone.
func TestRunEnablesTheBootstrapAdmin(t *testing.T) {
	ctx := context.Background()
	const issuer, subject = "https://idp.example.test", "the-way-back"
	path := filepath.Join(t.TempDir(), "minosd.db")
	st, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.Write(ctx, func(q store.Queries) error {
		return q.InsertUser(ctx, store.User{ID: "us-boot", Issuer: issuer, Subject: subject, Disabled: true, Etag: "e0", CreatedAt: store.Micros(time.Now())})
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
		"--public-url", "https://hub.example.test", "--oidc-issuer", issuer, "--oidc-client-id", "minosd",
		"--bootstrap-admin-subject", subject, "--drain-delay", "100ms", "--shutdown-grace", "2s",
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

	if !strings.Contains(logs.String(), `"level":"WARN","msg":"the user of the configured bootstrap admin was disabled in the store, and the hub enabled it at start`) {
		t.Errorf("no warning that the bootstrap admin was enabled; log:\n%s", logs)
	}
	st, err = sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Read(ctx, func(q store.Queries) error {
		u, err := q.GetUser(ctx, "us-boot")
		if err != nil {
			return err
		}
		if u.Disabled {
			t.Error("the bootstrap admin's user is still disabled after the start")
		}
		all, err := q.ListAuditEvents(ctx, store.AuditFromStart(false, 100))
		if err != nil {
			return err
		}
		n := 0
		for _, e := range all {
			if e.Action == "enableBootstrapAdmin" && e.ResourceID.String == "us-boot" {
				n++
			}
		}
		if n != 1 {
			t.Errorf("%d audit entries of enabling the bootstrap admin, want 1", n)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
