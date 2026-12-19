package link

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

func (s *stand) readFailed(id pki.AgentIdentity, epoch uint64, stream string, reason linkv1alpha1.ReadFailure) (*linkv1alpha1.ReadFailedResponse, error) {
	s.t.Helper()
	return s.server.readFailed(context.Background(), id, &linkv1alpha1.ReadFailedRequest{Epoch: epoch, Stream: stream, Reason: reason}, "test")
}

// readFailureRow is the cluster's kept word, "" for none.
func (s *stand) readFailureRow(clusterID string) string {
	s.t.Helper()
	var out string
	s.write(func(ctx context.Context, q store.Queries) error {
		f, err := q.GetClusterReadFailure(ctx, clusterID)
		switch {
		case errors.Is(err, store.ErrNotFound):
			return nil
		case err != nil:
			return err
		}
		out = fmt.Sprintf("%s since=%d heard=%d", f.Reason, f.Since, f.HeardAt)
		return nil
	})
	return out
}

// A word of the live session is kept with its reason; heard again it keeps
// when the failure began. A word of another session is Fenced and writes
// nothing. A reason off the list, or none, is refused.
func TestAReadFailureIsKeptFromTheLiveSession(t *testing.T) {
	s := newStand(t)
	s.server.readFailure = apiserver.ReadFailure(nil)
	a, old := s.joined("cl-1", "s1")
	live := s.granted("a new session", a.id, "s1")
	if resp, err := s.readFailed(a.id, old, "s1", linkv1alpha1.ReadFailure_READ_FAILURE_NO_MACHINES_LISTED); err != nil || resp.GetFenced() == nil {
		t.Fatalf("the older session's word: %v, %v; want Fenced", resp, err)
	}
	if got := s.readFailureRow("cl-1"); got != "" {
		t.Fatalf("a fenced word was kept: %s", got)
	}
	first := s.now()
	if resp, err := s.readFailed(a.id, live, "s1", linkv1alpha1.ReadFailure_READ_FAILURE_NO_MACHINES_LISTED); err != nil || resp.GetNoted() == nil {
		t.Fatalf("the live session's word: %v, %v", resp, err)
	}
	s.advance(time.Minute)
	if resp, err := s.readFailed(a.id, live, "s1", linkv1alpha1.ReadFailure_READ_FAILURE_TALOS_UNREACHABLE); err != nil || resp.GetNoted() == nil {
		t.Fatalf("the live session's second word: %v, %v", resp, err)
	}
	want := fmt.Sprintf("talosUnreachable since=%d heard=%d", store.Micros(first), store.Micros(s.now()))
	if got := s.readFailureRow("cl-1"); got != want {
		t.Errorf("kept %q, want %q", got, want)
	}
	for _, r := range []linkv1alpha1.ReadFailure{linkv1alpha1.ReadFailure_READ_FAILURE_UNSPECIFIED, linkv1alpha1.ReadFailure(99)} {
		if _, err := s.readFailed(a.id, live, "s1", r); connect.CodeOf(err) != refusalCode[RefusedRequest] {
			t.Errorf("reason %v: %v; want refused as a request", r, err)
		}
	}
	if _, err := s.readFailed(a.id, 0, "s1", linkv1alpha1.ReadFailure_READ_FAILURE_READ_FAILED); connect.CodeOf(err) != refusalCode[RefusedRequest] {
		t.Errorf("epoch 0: %v; want refused as a request", err)
	}
	if got := s.readFailureRow("cl-1"); got != want {
		t.Errorf("a refused word wrote: %q", got)
	}
	// The word for a cluster whose Talos holds no API server's address.
	if resp, err := s.readFailed(a.id, live, "s1", linkv1alpha1.ReadFailure_READ_FAILURE_NO_API_SERVER_ADDRESSES); err != nil || resp.GetNoted() == nil {
		t.Fatalf("the live session's third word: %v, %v", resp, err)
	}
	if got := s.readFailureRow("cl-1"); !strings.HasPrefix(got, "noAPIServerAddresses ") {
		t.Errorf("kept %q, want noAPIServerAddresses", got)
	}
}

// A hub without the hook answers "unimplemented", and its session does not
// say read_failures; one with it says so.
func TestAReadFailureOnlyWhereTheHubTakesIt(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	if _, err := s.readFailed(a.id, e, "s1", linkv1alpha1.ReadFailure_READ_FAILURE_READ_FAILED); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("without the hook: %v; want unimplemented", err)
	}
	if sess := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE); sess.GetReadFailures() {
		t.Error("a hub without the hook said read_failures")
	}
	s.server.readFailure = apiserver.ReadFailure(nil)
	if sess := s.helloMode(a.id, "s1", linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE); !sess.GetReadFailures() {
		t.Error("a hub with the hook did not say read_failures")
	}
}
