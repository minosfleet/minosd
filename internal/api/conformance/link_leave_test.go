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
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/pki"
)

// An agent's goodbye is what the API then shows of its cluster: detached,
// in the contract's form, in a read and in a list filtered by the state,
// and the event stream is told. A Hello after it is granted at once, and
// the next published snapshot shows the cluster connected again. (That
// detached does not pass with time is held in the hub's own test of the
// state, which has a clock.)
func TestAGoodbyeOfTheAgentIsWhatTheAPIShows(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "link-goodbye")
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
	srv, err := link.New(link.Options{CA: ca, Store: h.hub.store, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Log: discard,
		// As the hub wires it.
		OnAttachment: func(clusterID string) {
			h.hub.api.Events.Publish(server.ResourceKindCluster, clusterID, server.Updated, clusterID)
		},
		Goodbye: apiserver.Goodbye(func() events.Publisher { return h.hub.api.Events }),
		Publish: hub.ViewPublisher(discard, func() events.Publisher { return h.hub.api.Events })})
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
	report := func(stream, id string) uint64 {
		t.Helper()
		session, err := agent.Hello(ctx, linkclient.Hello{Stream: stream, KeyGeneration: "k1", BufferedLow: 1})
		if err != nil || !session.Snapshot {
			t.Fatalf("Hello of %s: %+v, %v", stream, session, err)
		}
		snap := linkclient.Snapshot{ID: id, Stream: stream, KeyGeneration: "k1",
			Chunks: []linkclient.SnapshotChunk{{Objects: wireMachine("10.0.0.1", true, true, "ghcr.io/siderolabs/kubelet:v1.34.1", 'n')}}}
		if _, err := agent.SendSnapshot(ctx, session.Epoch, snap, 1); err != nil {
			t.Fatalf("the snapshot of %s: %v", stream, err)
		}
		return session.Epoch
	}
	state := func(what string) client.AttachmentState {
		t.Helper()
		got, err := h.c.GetClusterWithResponse(ctx, cl.Id)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, what, got.StatusCode(), http.StatusOK, got.Body)
		return got.JSON200.Attachment.State
	}
	listed := func(s client.AttachmentState) int {
		t.Helper()
		resp, err := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{AttachmentState: &[]client.AttachmentState{s}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "clusters by state", resp.StatusCode(), http.StatusOK, resp.Body)
		return len(resp.JSON200.Items)
	}

	epoch := report("s1", "snap-1")
	if got := state("after the first snapshot"); got != client.AttachmentStateConnected {
		t.Fatalf("after the first snapshot the cluster is %q", got)
	}
	before := h.hub.api.Events.Current()
	if err := agent.Leave(ctx, epoch, "s1"); err != nil {
		t.Fatalf("the goodbye: %v", err)
	}
	if got := state("after the goodbye"); got != client.AttachmentStateDetached {
		t.Errorf("after the goodbye the cluster is %q, want detached", got)
	}
	if n := listed(client.AttachmentStateDetached); n != 1 {
		t.Errorf("%d clusters are listed as detached, want 1", n)
	}
	if n := listed(client.AttachmentStateConnected); n != 0 {
		t.Errorf("%d clusters are listed as connected after the goodbye", n)
	}
	announced, _, _ := h.hub.api.Events.After(before)
	told := 0
	for _, e := range announced {
		if e.ClusterID == cl.Id && e.Kind == server.ResourceKindCluster {
			told++
		}
	}
	if told != 1 {
		t.Errorf("the event stream was told %d times of the cluster, want once", told)
	}
	// The bell: one notification of the goodbye, announced once.
	goodbyes := func() int {
		t.Helper()
		items, _ := notificationsOf(t, h.c)
		n := 0
		for _, it := range items {
			if it.ClusterId == cl.Id && it.Kind == client.NotificationGoodbye && it.Outcome == nil && it.ApplyRequestId == nil {
				n++
			}
		}
		return n
	}
	if n := goodbyes(); n != 1 {
		t.Errorf("%d notifications of the goodbye, want 1", n)
	}
	noted := 0
	for _, e := range announced {
		if e.ClusterID == cl.Id && e.Kind == server.ResourceKindNotification {
			noted++
		}
	}
	if noted != 1 {
		t.Errorf("the event stream was told %d times of a notification, want once", noted)
	}
	// A second goodbye of the same session is answered and changes nothing.
	if err := agent.Leave(ctx, epoch, "s1"); err != nil {
		t.Fatalf("the goodbye again: %v", err)
	}
	if n := goodbyes(); n != 1 {
		t.Errorf("%d notifications after the goodbye was said twice, want 1", n)
	}
	// The session is over: a new stream is granted one at once, and its
	// snapshot shows the cluster connected again.
	report("s2", "snap-2")
	if got := state("after a new agent's snapshot"); got != client.AttachmentStateConnected {
		t.Errorf("after a snapshot of a new stream the cluster is %q, want connected", got)
	}
	// The goodbye of the ended session is refused, and changes nothing.
	if err := agent.Leave(ctx, epoch, "s1"); err != linkclient.ErrFenced {
		t.Errorf("an old session's goodbye: %v, want %v", err, linkclient.ErrFenced)
	}
	if got := state("after an old session's goodbye"); got != client.AttachmentStateConnected {
		t.Errorf("an old session's goodbye made the cluster %q", got)
	}
}
