package apiserver

import (
	"context"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// say keeps an agent's word that it cannot read cl-1, at the clock's time.
func say(t *testing.T, s *Server, reason string) {
	t.Helper()
	hook := ReadFailure(nil)
	if err := s.store.Write(context.Background(), func(q store.Queries) error {
		_, err := hook(context.Background(), q, "cl-1", reason, s.now())
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

func shownAttachment(t *testing.T, s *Server) server.Attachment {
	t.Helper()
	resp, err := s.GetCluster(context.Background(), server.GetClusterRequestObject{Id: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	ok, isOK := resp.(server.GetCluster200JSONResponse)
	if !isOK {
		t.Fatalf("got %T", resp)
	}
	listed, err := s.ListClusters(context.Background(), server.ListClustersRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	items := listed.(server.ListClusters200JSONResponse).Items
	if len(items) != 1 || items[0].Attachment.State != ok.Body.Attachment.State ||
		(items[0].Attachment.ReadFailure == nil) != (ok.Body.Attachment.ReadFailure == nil) {
		t.Fatalf("the list shows %+v, the read %+v", items, ok.Body.Attachment)
	}
	return ok.Body.Attachment
}

// An agent that says it cannot read its cluster is heard: its cluster is
// connected, with the reason and since when, while its last report ages;
// silence after the word makes it stale and disconnected as before. A
// report ends the word, and it is not shown again.
func TestAnAgentThatCannotReadIsConnectedAndSaysWhy(t *testing.T) {
	s, c := quietCluster(t, time.Minute, 2*time.Minute)
	c.add(3 * time.Minute)
	if a := shownAttachment(t, s); a.State != server.AttachmentStateDisconnected || a.ReadFailure != nil {
		t.Fatalf("silent: %+v", a)
	}
	began := s.now()
	say(t, s, "noMachinesListed")
	a := shownAttachment(t, s)
	if a.State != server.AttachmentStateConnected || a.ReadFailure == nil || a.ReadFailure.Reason != server.ReadFailureNoMachinesListed || !a.ReadFailure.Since.Equal(began) {
		t.Fatalf("after the word: %+v %+v", a, a.ReadFailure)
	}
	c.add(70 * time.Second)
	if a := shownAttachment(t, s); a.State != server.AttachmentStateStale || a.ReadFailure == nil {
		t.Fatalf("a while after the word: %+v", a)
	}
	say(t, s, "talosUnreachable")
	a = shownAttachment(t, s)
	if a.State != server.AttachmentStateConnected || a.ReadFailure == nil || a.ReadFailure.Reason != server.ReadFailureTalosUnreachable || !a.ReadFailure.Since.Equal(began) {
		t.Fatalf("after the second word: %+v %+v", a, a.ReadFailure)
	}
	c.add(2 * time.Minute)
	if a := shownAttachment(t, s); a.State != server.AttachmentStateDisconnected || a.ReadFailure == nil {
		t.Fatalf("silent after the word: %+v", a)
	}
	c.add(time.Second)
	if err := s.Observe(context.Background(), "cl-1", Observation{}); err != nil {
		t.Fatal(err)
	}
	if a := shownAttachment(t, s); a.State != server.AttachmentStateConnected || a.ReadFailure != nil {
		t.Fatalf("after a report: %+v %+v", a, a.ReadFailure)
	}
}

// A word older than the last report is not shown: an enrolment or a
// report that came after it is newer.
func TestAReadFailureOlderThanTheReportIsNotShown(t *testing.T) {
	s, c := quietCluster(t, time.Minute, 2*time.Minute)
	c.add(-time.Second)
	say(t, s, "readFailed")
	c.add(time.Second)
	if a := shownAttachment(t, s); a.State != server.AttachmentStateConnected || a.ReadFailure != nil {
		t.Fatalf("a word older than the report: %+v %+v", a, a.ReadFailure)
	}
}
