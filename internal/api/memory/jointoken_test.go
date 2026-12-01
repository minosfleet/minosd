package memory

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

func newCluster(t *testing.T, s *Server, name string) string {
	t.Helper()
	resp, err := s.CreateCluster(context.Background(), server.CreateClusterRequestObject{Body: &server.ClusterCreate{Name: name}})
	if err != nil {
		t.Fatal(err)
	}
	created, ok := resp.(server.CreateCluster201JSONResponse)
	if !ok {
		t.Fatalf("create cluster %s: %#v", name, resp)
	}
	return created.Body.Id
}

func newJoinToken(t *testing.T, s *Server, clusterID string) server.JoinTokenIssued {
	t.Helper()
	resp, err := s.CreateJoinToken(context.Background(), server.CreateJoinTokenRequestObject{
		ClusterId: clusterID,
		Body:      &server.JoinTokenCreate{ExpiresAt: time.Now().Add(time.Hour)},
	})
	if err != nil {
		t.Fatal(err)
	}
	created, ok := resp.(server.CreateJoinToken201JSONResponse)
	if !ok {
		t.Fatalf("create join token: %#v", resp)
	}
	return created.Body
}

// Detach must leave no join token of the cluster behind: a token that
// outlived its cluster could attach an agent to something that is gone.
func TestDeleteClusterRevokesItsJoinTokens(t *testing.T) {
	s := New(0)
	gone, kept := newCluster(t, s, "gone"), newCluster(t, s, "kept")
	first, second, other := newJoinToken(t, s, gone), newJoinToken(t, s, gone), newJoinToken(t, s, kept)

	resp, err := s.DeleteCluster(context.Background(), server.DeleteClusterRequestObject{Id: gone})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := resp.(server.DeleteCluster204Response); !ok {
		t.Fatalf("delete cluster: %#v", resp)
	}

	for id, token := range s.joinTokens {
		if token.ClusterId == gone {
			t.Errorf("join token %s of the deleted cluster is still kept", id)
		}
	}
	for _, issued := range []server.JoinTokenIssued{first, second} {
		if id, err := s.UseJoinToken(issued.Secret); !errors.Is(err, ErrJoinTokenRefused) {
			t.Errorf("join token %s of the deleted cluster: %q, %v, want refused", issued.Id, id, err)
		}
	}
	if id, err := s.UseJoinToken(other.Secret); err != nil || id != kept {
		t.Errorf("join token of the other cluster: %q, %v", id, err)
	}
}

// A join token whose cluster is not there is refused, whatever let it stay:
// UseJoinToken does not rely on DeleteCluster having removed it.
func TestUseJoinTokenOfMissingClusterIsRefused(t *testing.T) {
	s := New(0)
	// A value made here, not an issued one; only its hash is kept.
	value, hash := newSecret("minosd_join_")
	orphan := &joinToken{
		JoinToken: server.JoinToken{
			Id:        "jt-orphan",
			ClusterId: "cl-missing",
			ExpiresAt: time.Now().Add(time.Hour),
			CreatedAt: time.Now(),
			State:     server.Active,
		},
		hash: hash,
	}
	s.joinTokens[orphan.Id] = orphan

	id, err := s.UseJoinToken(value)
	if !errors.Is(err, ErrJoinTokenRefused) {
		t.Errorf("join token of a missing cluster: %q, %v, want refused", id, err)
	}
	if orphan.State != server.Active || orphan.UsedAt != nil {
		t.Errorf("the refused token was spent: state %s", orphan.State)
	}
	if n := s.events.current(); n != 0 {
		t.Errorf("%d events published for a refused token", n)
	}
}
