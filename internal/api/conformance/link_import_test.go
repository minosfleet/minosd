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
	"sync/atomic"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
)

// The link holds a machine of an import read only for the import the
// hub's own hooks say is reading in the session: the import offered to
// this session is taken, an id the cluster does not have is answered
// "unknown" at its first machine, before the read is whole, and so is the
// offered import once its time has passed. The contract an import asks
// for is kept, shown and offered with it; a line the hub makes no
// defaults for is refused.
func TestTheLinkHoldsAReadOnlyOfTheImportOfferedToTheSession(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "link-import")
	jt, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "join token", jt.StatusCode(), http.StatusCreated, jt.Body)
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	discard := slog.New(slog.NewJSONHandler(io.Discard, nil))
	// The link's clock, moved past an import's time at the end.
	var ahead atomic.Int64
	srv, err := link.New(link.Options{CA: ca, Store: h.hub.store, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Log: discard,
		Now: func() time.Time { return time.Now().Add(time.Duration(ahead.Load())) },
		// As the hub wires it: imports are said beside the apply hooks.
		Apply:        &apiserver.ApplyLink{Events: func() events.Publisher { return h.hub.api.Events }},
		ConfigImport: &apiserver.ImportLink{Events: func() events.Publisher { return h.hub.api.Events }, Log: discard}})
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
	t.Cleanup(func() {
		stop()
		if err := <-ended; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	tokenFile := filepath.Join(t.TempDir(), "join-token")
	if err := os.WriteFile(tokenFile, []byte(jt.JSON201.Secret), 0o600); err != nil {
		t.Fatal(err)
	}
	agent, err := linkclient.New(linkclient.Config{HubURL: "https://" + ln.Addr().String(), HubCAPEM: ca.CertificatePEM(), ClusterID: cl.Id, Store: &linkclient.MemoryStore{}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(agent.Close)
	if err := agent.Enrol(ctx, tokenFile); err != nil {
		t.Fatalf("enrol: %v", err)
	}
	session, err := agent.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: 1, ConfigImport: linkclient.ConfigImportAllowed})
	if err != nil || !session.ConfigImports {
		t.Fatalf("Hello: %+v, %v", session, err)
	}
	unknown := "1.99"
	bad, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{Contract: &unknown})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "a config import against a line the hub does not know", bad.StatusCode(), http.StatusUnprocessableEntity, bad.Body)
	line := "1.13"
	ci, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{Contract: &line})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create a config import", ci.StatusCode(), http.StatusCreated, ci.Body)
	if got := ci.JSON201.Contract; got == nil || *got != line {
		t.Errorf("the import shows the contract %v; want %s", got, line)
	}
	read, err := h.c.GetConfigImportWithResponse(ctx, cl.Id, ci.JSON201.Id)
	if err != nil {
		t.Fatal(err)
	}
	if got := read.JSON200.Contract; got == nil || *got != line {
		t.Errorf("the import read back shows the contract %v; want %s", got, line)
	}
	offer, ok, err := agent.ConfigImportPoll(ctx, session.Epoch, "s1")
	if err != nil || !ok || offer.Request != ci.JSON201.Id {
		t.Fatalf("the poll: %+v, %v, %v; want the import %s (created %s)", offer, ok, err, ci.JSON201.Id, ci.JSON201.State)
	}
	if offer.Contract != line {
		t.Errorf("the offer names the contract %q; want %q", offer.Contract, line)
	}
	m := &linkclient.ConfigImportMachine{Machine: "10.0.0.1", Role: "worker", Text: "version: v1alpha1\n"}
	if err := agent.ConfigImportRead(ctx, session.Epoch, "s1", "ci-0000000000000000000000ff", m, 2); !errors.Is(err, linkclient.ErrImportUnknown) {
		t.Errorf("a machine of an id the cluster does not have: %v; want unknown", err)
	}
	if err := agent.ConfigImportRead(ctx, session.Epoch, "s1", offer.Request, m, 2); err != nil {
		t.Errorf("a machine of the import offered to the session: %v; want taken", err)
	}
	ahead.Store(int64(apiserver.ConfigImportLost))
	if err := agent.ConfigImportRead(ctx, session.Epoch, "s1", offer.Request, m, 2); !errors.Is(err, linkclient.ErrImportUnknown) {
		t.Errorf("a machine of the import after its time: %v; want unknown", err)
	}
}

// Both implementations take a contract the hub makes defaults for, show
// it on the import, and refuse another line with 422.
func TestAConfigImportNamesAContractBothImplementationsKnow(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		ctx := context.Background()
		h := newHarnessOf(t, kind)
		cl := createCluster(t, h, "contract-"+map[string]string{inMemory: "m", stored: "s"}[kind])
		unknown, line := "1.99", "1.14"
		bad, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{Contract: &unknown})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a line the hub does not know", bad.StatusCode(), http.StatusUnprocessableEntity, bad.Body)
		ci, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{Contract: &line})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a known line", ci.StatusCode(), http.StatusCreated, ci.Body)
		if got := ci.JSON201.Contract; got == nil || *got != line {
			t.Errorf("the import shows the contract %v; want %s", got, line)
		}
	})
}
