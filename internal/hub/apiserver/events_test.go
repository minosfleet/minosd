package apiserver

import (
	"bytes"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
)

// rechecked is a credential that is checked again: it is now p.
type rechecked struct{ p *auth.Principal }

func (r rechecked) Revalidate(context.Context, *auth.Principal) (*auth.Principal, error) {
	return r.p, nil
}

// untilRechecked keeps what a stream sent, and ends the stream once the
// credential was checked again n times.
type untilRechecked struct {
	sent bytes.Buffer
	n    int
	end  context.CancelFunc
}

func (w *untilRechecked) Write(b []byte) (int, error) {
	if strings.HasPrefix(string(b), ": keep-alive") {
		if w.n--; w.n == 0 {
			w.end()
		}
	}
	return w.sent.Write(b)
}

// A stream holds back the events of clusters its caller may not read. When
// the check of the credential finds that the caller's grants changed, events
// of clusters they cover now may have passed unsaid: the stream says once
// that events were missed. While the grants stay the same it says nothing.
func TestAStreamSaysEventsWereMissedWhenTheGrantsChange(t *testing.T) {
	person := func(matched ...string) *auth.Principal {
		return &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Viewer, Labels: map[string]string{"env": "test"}, Matched: matched}}}
	}
	for _, c := range []struct {
		name   string
		now    *auth.Principal
		resets int
	}{
		{"a cluster came under the grant", person("cl-1", "cl-2"), 1},
		{"a cluster left it", person(), 1},
		{"the same grants", person("cl-1"), 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := quietCluster(t, time.Minute, 2*time.Minute)
			s.auth, s.keepAlive = rechecked{c.now}, time.Millisecond
			start := s.events.Current()
			s.events.Publish(server.ResourceKindCluster, "cl-2", server.Created, "cl-2")
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out := &untilRechecked{n: 3, end: cancel}
			if err := s.stream(ctx, out, person("cl-1"), start, false, nil); err != nil {
				t.Fatal(err)
			}
			if out.n > 0 {
				t.Fatalf("the credential was not checked three times again: %q", out.sent.String())
			}
			if n := strings.Count(out.sent.String(), "event: reset\n"); n != c.resets {
				t.Errorf("%d resets, want %d: %q", n, c.resets, out.sent.String())
			}
			if strings.Contains(out.sent.String(), "event: resource") {
				t.Errorf("an event of a cluster the caller could not read was sent: %q", out.sent.String())
			}
		})
	}
}

// onWrite does one thing after the first write that has the text on.
type onWrite struct {
	untilRechecked
	on string
	do func()
}

func (w *onWrite) Write(b []byte) (int, error) {
	n, err := w.untilRechecked.Write(b)
	if w.do != nil && strings.Contains(string(b), w.on) {
		w.do()
		w.do = nil
	}
	return n, err
}

// A stream that stays open while its caller loses a grant sends no event of
// the clusters the grant covered from the next check of the credential on.
// While the grant stays, the same event is sent. The event comes after the
// reset that says the grants changed: one before it is passed over by the
// reset itself, whatever the grants are.
func TestAnOpenStreamKeepsToTheGrantsOfNow(t *testing.T) {
	person := func(clusters ...string) *auth.Principal {
		return &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Viewer, Labels: map[string]string{"env": "test"}, Matched: clusters}}}
	}
	for _, c := range []struct {
		name string
		now  *auth.Principal
		on   string
		sent int
	}{
		{"the grant was taken away", person(), "event: reset", 0},
		{"the grant stays", person("cl-1"), ": keep-alive", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := quietCluster(t, time.Minute, 2*time.Minute)
			s.auth, s.keepAlive = rechecked{c.now}, time.Millisecond
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			out := &onWrite{untilRechecked: untilRechecked{n: 5, end: cancel}, on: c.on, do: func() {
				s.events.Publish(server.ResourceKindCluster, "cl-1", server.Updated, "cl-1")
			}}
			if err := s.stream(ctx, out, person("cl-1"), s.events.Current(), false, nil); err != nil {
				t.Fatal(err)
			}
			if out.n > 0 || out.do != nil {
				t.Fatalf("the credential was not checked five times, or the event never came: %q", out.sent.String())
			}
			if n := strings.Count(out.sent.String(), "event: resource"); n != c.sent {
				t.Errorf("%d events of the cluster, want %d: %q", n, c.sent, out.sent.String())
			}
		})
	}
}
