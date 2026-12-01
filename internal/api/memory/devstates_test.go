package memory

import (
	"context"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
)

// The development server shows every state of the console's wizards through
// these: a link that expires, and an agent that said goodbye or went silent.

func TestExpireAttachLinksEndsOnlyActiveLinksOfTheCluster(t *testing.T) {
	s := New(0)
	a, b := newCluster(t, s, "a"), newCluster(t, s, "b")
	la, lb := newAttachLink(t, s, a), newAttachLink(t, s, b)
	if err := s.ExpireAttachLinks(a); err != nil {
		t.Fatal(err)
	}
	if got := s.attachLinkView(s.attachLinks[la]).State; got != server.AttachLinkExpired {
		t.Errorf("link of a: %s, want expired", got)
	}
	if got := s.attachLinkView(s.attachLinks[lb]).State; got != server.AttachLinkActive {
		t.Errorf("link of b: %s, want active", got)
	}
	if err := s.ExpireAttachLinks("cl-none"); err == nil {
		t.Error("no error for a cluster that does not exist")
	}
}

func TestSetAttachmentStateOnlyForAJoinedCluster(t *testing.T) {
	s := New(0)
	id := newCluster(t, s, "c")
	if err := s.SetAttachmentState(id, server.AttachmentStateDetached); err == nil {
		t.Fatal("a pending cluster was put in another state")
	}
	if _, err := s.UseJoinToken(newJoinToken(t, s, id).Secret); err != nil {
		t.Fatal(err)
	}
	if err := s.SetAttachmentState(id, server.AttachmentStatePending); err == nil {
		t.Error("a joined cluster was put back to pending")
	}
	for _, want := range []server.AttachmentState{server.AttachmentStateDetached, server.AttachmentStateDisconnected} {
		if err := s.SetAttachmentState(id, want); err != nil {
			t.Fatal(err)
		}
		if got := s.clusters[id].Attachment.State; got != want {
			t.Errorf("state %s, want %s", got, want)
		}
	}
}

func newAttachLink(t *testing.T, s *Server, clusterID string) string {
	t.Helper()
	resp, err := s.CreateAttachLink(context.Background(), server.CreateAttachLinkRequestObject{ClusterId: clusterID})
	if err != nil {
		t.Fatal(err)
	}
	created, ok := resp.(server.CreateAttachLink201JSONResponse)
	if !ok {
		t.Fatalf("create attach link: %#v", resp)
	}
	return created.Body.Id
}
