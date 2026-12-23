package conformance_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
)

// TestADetachedClusterIsAttachedToItsRecordAgain goes the whole way, with
// the agent's client and the gateway: an agent says goodbye, a link is made
// and fetched, and then either a new agent enrols with the token of the
// fetch and the old one is revoked, or the old agent is back with the
// identity it kept, and that token does not replace it.
func TestADetachedClusterIsAttachedToItsRecordAgain(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	srv, err := link.New(link.Options{CA: ca, Store: h.hub.store, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Log: slog.New(slog.NewJSONHandler(io.Discard, nil))})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stop := context.WithCancel(ctx)
	ended := make(chan error, 1)
	go func() { ended <- srv.Serve(serveCtx, ln, 2*time.Second) }()
	t.Cleanup(func() { stop(); <-ended })

	enrol := func(t *testing.T, clusterID, token string) (*linkclient.Client, error) {
		t.Helper()
		file := filepath.Join(t.TempDir(), "join-token")
		if err := os.WriteFile(file, []byte(token), 0o600); err != nil {
			t.Fatal(err)
		}
		a, err := linkclient.New(linkclient.Config{HubURL: "https://" + ln.Addr().String(), HubCAPEM: ca.CertificatePEM(), ClusterID: clusterID, Store: &linkclient.MemoryStore{}})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		return a, a.Enrol(ctx, file)
	}
	hello := func(a *linkclient.Client, stream string) (uint64, error) {
		s, err := a.Hello(ctx, linkclient.Hello{Stream: stream, KeyGeneration: "k1", BufferedLow: 1})
		return s.Epoch, err
	}
	state := func(t *testing.T, id string) client.AttachmentState {
		t.Helper()
		got, err := h.c.GetClusterWithResponse(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "get the cluster", got.StatusCode(), http.StatusOK, got.Body)
		return got.JSON200.Attachment.State
	}
	byHand := func(t *testing.T, id string) string {
		t.Helper()
		jt, err := h.c.CreateJoinTokenWithResponse(ctx, id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create a join token", jt.StatusCode(), http.StatusCreated, jt.Body)
		return jt.JSON201.Secret
	}
	// left is a cluster whose agent joined and said goodbye, and the join
	// token of a link made and fetched since.
	left := func(t *testing.T, name string) (id string, old *linkclient.Client, token string) {
		t.Helper()
		cl := createCluster(t, h, name)
		old, err := enrol(t, cl.Id, byHand(t, cl.Id))
		if err != nil {
			t.Fatal(err)
		}
		epoch, err := hello(old, "s1")
		if err != nil {
			t.Fatal(err)
		}
		if err := old.Leave(ctx, epoch, "s1"); err != nil {
			t.Fatal(err)
		}
		if st := state(t, cl.Id); st != client.AttachmentStateDetached {
			t.Fatalf("after the goodbye the cluster is %s", st)
		}
		_, path := newLink(t, h, cl.Id)
		r := fetch(t, h, http.MethodGet, path)
		if r.status != http.StatusOK {
			t.Fatalf("the fetch: %d %s", r.status, r.body)
		}
		return cl.Id, old, servedToken(t, r.body)
	}

	t.Run("a new agent takes the place of the one that left", func(t *testing.T) {
		id, old, token := left(t, "again")
		next, err := enrol(t, id, token)
		if err != nil {
			t.Fatalf("the enrolment by the link's token: %v", err)
		}
		if _, err := hello(next, "s2"); err != nil {
			t.Fatal(err)
		}
		if st := state(t, id); st != client.AttachmentStateConnected {
			t.Errorf("attached again, the cluster is %s", st)
		}
		if _, err := hello(old, "s3"); err == nil {
			t.Error("the agent that left was served after another took its place")
		}
	})
	t.Run("the agent that came back is not replaced", func(t *testing.T) {
		id, old, token := left(t, "back")
		if _, err := hello(old, "s2"); err != nil {
			t.Fatalf("the agent back with its identity: %v", err)
		}
		if _, err := enrol(t, id, token); err == nil {
			t.Error("the token of a link fetched before replaced the agent that is there")
		} else if errors.Is(err, context.DeadlineExceeded) {
			t.Fatal(err)
		}
		if _, err := hello(old, "s2"); err != nil {
			t.Errorf("the agent that is there was cut off: %v", err)
		}
		// A token an operator issues by hand still replaces it: that is
		// their word.
		if _, err := enrol(t, id, byHand(t, id)); err != nil {
			t.Errorf("a token issued by hand: %v", err)
		}
	})
}
