package conformance_test

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
)

// serveLink serves a link on the harness's store, publishing into the
// hub's view, until the test ends. It returns the link's address.
func serveLink(t *testing.T, h *harness, ca *pki.CA) string {
	t.Helper()
	discard := slog.New(slog.NewJSONHandler(io.Discard, nil))
	srv, err := link.New(link.Options{CA: ca, Store: h.hub.store, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Log: discard,
		Publish: hub.ViewPublisher(discard, func() events.Publisher { return h.hub.api.Events })})
	if err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serveCtx, stop := context.WithCancel(context.Background())
	ended := make(chan error, 1)
	go func() { ended <- srv.Serve(serveCtx, ln, 2*time.Second) }()
	t.Cleanup(func() {
		stop()
		if err := <-ended; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	return ln.Addr().String()
}

// The agent's version that the API shows of a connected cluster is what
// the agent said in the Hello of the session whose snapshot was published
// last: a new version after an upgrade, none after an agent that says
// none (an older agent, or a build without a version of that form), and
// the one known before when the hub started again and took the session's
// snapshot without a Hello of its own.
func TestTheAgentsVersionIsWhatItsHelloSaid(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "link-version")
	jt, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "join token", jt.StatusCode(), http.StatusCreated, jt.Body)
	ca, err := pki.NewCA()
	if err != nil {
		t.Fatal(err)
	}
	addr := serveLink(t, h, ca)
	tokenFile := filepath.Join(t.TempDir(), "join-token")
	if err := os.WriteFile(tokenFile, []byte(jt.JSON201.Secret), 0o600); err != nil {
		t.Fatal(err)
	}
	identity := &linkclient.MemoryStore{}
	agentOf := func(addr string) *linkclient.Client {
		a, err := linkclient.New(linkclient.Config{HubURL: "https://" + addr, HubCAPEM: ca.CertificatePEM(), ClusterID: cl.Id, Store: identity})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(a.Close)
		return a
	}
	agent := agentOf(addr)
	if err := agent.Enrol(ctx, tokenFile); err != nil {
		t.Fatalf("enrol: %v", err)
	}

	seq := uint64(0)
	var epoch uint64
	hello := func(version string) {
		t.Helper()
		s, err := agent.Hello(ctx, linkclient.Hello{Stream: "s1", KeyGeneration: "k1", BufferedLow: seq + 1, BufferedHigh: seq, AgentVersion: version})
		if err != nil {
			t.Fatalf("Hello with the version %q: %v", version, err)
		}
		epoch = s.Epoch
	}
	snapshot := func(on *linkclient.Client) {
		t.Helper()
		seq++
		snap := linkclient.Snapshot{Stream: "s1", ID: "snap-" + string(rune('a'+seq)), AsOf: seq, HighestSent: seq, KeyGeneration: "k1",
			Reason: linkclient.ReasonReRead, Chunks: []linkclient.SnapshotChunk{{Objects: wireMachine("10.0.0.1", true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'n')}}}
		if seq == 1 {
			snap.Reason = linkclient.ReasonNone
		}
		if next, err := on.SendSnapshot(ctx, epoch, snap, 1); err != nil || next != 2 {
			t.Fatalf("snapshot %d: chunk %d, %v", seq, next, err)
		}
	}
	// shown is the agent's version as the API reads it, in one cluster and
	// in the list, "" when it has none.
	shown := func() string {
		t.Helper()
		one, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "cluster", one.StatusCode(), http.StatusOK, one.Body)
		if one.JSON200.Attachment.State != client.AttachmentStateConnected {
			t.Errorf("the cluster is %s, want connected", one.JSON200.Attachment.State)
		}
		v := ""
		if one.JSON200.Attachment.AgentVersion != nil {
			v = *one.JSON200.Attachment.AgentVersion
		}
		list, err := h.c.ListClustersWithResponse(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "clusters", list.StatusCode(), http.StatusOK, list.Body)
		for _, c := range list.JSON200.Items {
			if c.Id != cl.Id {
				continue
			}
			lv := ""
			if c.Attachment.AgentVersion != nil {
				lv = *c.Attachment.AgentVersion
			}
			if lv != v {
				t.Errorf("the list shows the agent's version %q, the cluster %q", lv, v)
			}
		}
		return v
	}

	hello("v0.2.0-3-gabc1234")
	snapshot(agent)
	if got := shown(); got != "v0.2.0-3-gabc1234" {
		t.Errorf("after the first snapshot the agent's version is %q, want the Hello's v0.2.0-3-gabc1234", got)
	}
	// An upgraded agent says another version.
	hello("v0.3.0")
	snapshot(agent)
	if got := shown(); got != "v0.3.0" {
		t.Errorf("after an upgraded agent's snapshot the version is %q, want v0.3.0", got)
	}

	// The hub starts again: another process on the same store takes the
	// chunks of the session in the store without a Hello. It does not know
	// what the Hello said, and the version shown stays.
	restarted := agentOf(serveLink(t, h, ca))
	if ok, err := restarted.Load(ctx); err != nil || !ok {
		t.Fatalf("the agent's identity: %v, %v", ok, err)
	}
	snapshot(restarted)
	if got := shown(); got != "v0.3.0" {
		t.Errorf("after a snapshot taken by a hub that started again the version is %q, want v0.3.0 kept", got)
	}

	// An agent that says no version (an older one) clears it: the version
	// of another program is not shown for this one.
	hello("")
	snapshot(agent)
	if got := shown(); got != "" {
		t.Errorf("after an agent that says no version the version is %q, want none", got)
	}
	// A version of another form costs the observation nothing: the Hello
	// is granted as one that says none, its snapshot is published, and
	// nothing of the version reaches the store or the API (the agent sends
	// none instead, package run).
	for _, v := range []string{"(devel)", "Bearer abc-not-a-version"} {
		hello("v0.3.0")
		snapshot(agent)
		hello(v)
		snapshot(agent)
		if got := shown(); got != "" {
			t.Errorf("after an agent whose version is %q the version is %q, want none", v, got)
		}
	}
	if storeHolds(t, h, "abc-not-a-version") {
		t.Error("the store holds a version that was taken as none")
	}
}
