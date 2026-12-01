package conformance_test

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// TestAuditEntrySurvivesADroppedConnection: a caller who closes the
// connection in the middle of a change must not be able to keep the change
// and lose its audit entry. The hub cancels the context of a request when
// its caller leaves, so the caller leaves at each moment that matters: before
// the hub looks at the call, while the change is not committed, and between
// the commit and the audit entry. Whatever becomes of the call, a cluster is
// detached if and only if the log has one entry of a successful
// deleteCluster for it.
//
// The call is held at each moment until the hub has seen the caller leave
// (see hold): a timer would miss the moment on a slower machine, and a test
// in which no call got as far as the change would prove nothing.
func TestAuditEntrySurvivesADroppedConnection(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	admin := h.hub.session(t, h.userID)
	u, err := url.Parse(h.base)
	if err != nil {
		t.Fatal(err)
	}
	const rounds = 4
	for n, at := range []string{callArrived, changeMade, changeCommitted} {
		for i := range rounds {
			id := createCluster(t, h, fmt.Sprintf("dropped-%d-%d", n, i)).Id
			held := h.hub.holdNextDetach(t, at)
			conn, err := net.Dial("tcp", u.Host)
			if err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(conn, "DELETE /api/v1alpha1/clusters/%s HTTP/1.1\r\nHost: %s\r\nCookie: %s=%s\r\n\r\n", id, u.Host, auth.SessionCookie, admin.cookie)
			request := await(t, held.request, "the call did not arrive")
			await(t, held.held, "the call did not get as far as: "+at)
			_ = conn.Close()
			await(t, request.Done(), "the hub did not see the caller leave")
			held.release()
			await(t, held.done, "the hub did not finish the call")
			h.hub.holding.Store(nil)

			got, body := status(t, h, admin, http.MethodGet, "/api/v1alpha1/clusters/"+id, "")
			if got != http.StatusOK && got != http.StatusNotFound {
				t.Fatalf("%s: reading the cluster afterwards: %d %s", at, got, body)
			}
			detached := got == http.StatusNotFound
			log, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{
				Action: &[]string{"deleteCluster"}, Outcome: &[]client.AuditOutcome{client.AuditOutcomeSuccess}, ResourceId: &[]string{id}})
			if err != nil || log.JSON200 == nil {
				t.Fatalf("audit log: %v", err)
			}
			entries := len(log.JSON200.Items)
			if want := map[bool]int{false: 0, true: 1}[detached]; entries != want {
				t.Errorf("the caller left when %s: cluster detached: %v, entries of a successful deleteCluster for it: %d", at, detached, entries)
			}
			// Past the commit the cluster is gone whatever the caller does.
			// If it is not, the call was not held where the test says, and
			// the check above proved nothing about that moment.
			if at == changeCommitted && !detached {
				t.Fatalf("the caller left when %s and the cluster is still there", at)
			}
		}
	}
}

// await receives from c, and fails the test when nothing comes.
func await[T any](t *testing.T, c <-chan T, otherwise string) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(20 * time.Second):
		t.Fatal(otherwise)
		panic("unreachable")
	}
}

// TestCallerWithoutAccessCannotFillTheAuditLog: anyone the identity provider
// knows can sign in, and is granted nothing until somebody binds a role.
// Such a caller can change nothing; their refused calls are counted and
// logged, and are not appended to a log that nothing can be deleted from.
func TestCallerWithoutAccessCannotFillTheAuditLog(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	nobody := h.hub.user(t, "signed-in-and-granted-nothing")
	session := h.hub.session(t, nobody)
	before := len(auditLog(t, h))
	denied := h.hub.counter(t, "minosd_auth_denied_total", "operation", "createCluster")

	const calls = 40
	for range calls {
		got, body := status(t, h, session, http.MethodPost, "/api/v1alpha1/clusters", `{"name":"not-mine"}`, "User-Agent", strings.Repeat("A", 4000))
		if got != http.StatusForbidden {
			t.Fatalf("a caller without access creates a cluster: %d %s", got, body)
		}
	}
	// A request of theirs that does not match the contract is no entry either.
	status(t, h, session, http.MethodPost, "/api/v1alpha1/clusters", `{"name":7}`)

	if after := len(auditLog(t, h)); after != before {
		t.Errorf("%d refused calls of a caller without access added %d audit entries", calls, after-before)
	}
	if got := h.hub.counter(t, "minosd_auth_denied_total", "operation", "createCluster") - denied; got != calls {
		t.Errorf("minosd_auth_denied_total counted %v of %d refused calls", got, calls)
	}

	// The same call refused for a caller who is granted something is an
	// entry: the rule is about callers who hold nothing, not about refusals.
	cl := createCluster(t, h, "audit-of-a-viewer")
	viewer := h.hub.user(t, "viewer-who-tries")
	bind(t, h, client.SubjectKindUser, viewer, client.Viewer, cl.Id)
	if got, _ := status(t, h, h.hub.session(t, viewer), http.MethodDelete, "/api/v1alpha1/clusters/"+cl.Id, ""); got != http.StatusForbidden {
		t.Fatalf("a viewer detaches a cluster: %d", got)
	}
	log, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{ActorId: &[]string{viewer}})
	if err != nil || log.JSON200 == nil {
		t.Fatalf("audit log: %v", err)
	}
	if len(log.JSON200.Items) != 1 || log.JSON200.Items[0].Outcome != client.AuditOutcomeDenied || log.JSON200.Items[0].Action != "deleteCluster" {
		t.Errorf("the refused call of a viewer: %s", log.Body)
	}
}

// TestAuditListWalksALongLog: the hub reads the audit log from its store a
// bounded number of entries at a time. A list over a log longer than one
// such read, with a filter that matches few entries, still returns every
// match once, in order, in both directions.
func TestAuditListWalksALongLog(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	const entries, every = 1700, 40
	base := time.Now().Add(-time.Hour).UnixMicro()
	var want []string
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		for i := range entries {
			e := store.AuditEvent{ID: fmt.Sprintf("au-long-%05d", i), Time: base + int64(i/3), ActorKind: "system", Action: "ordinary", Outcome: "success", Status: 200}
			if i%every == 0 {
				e.Action = "sought"
				want = append(want, e.ID)
			}
			if err := q.InsertAuditEvent(ctx, e); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	walk := func(sort client.AuditEventSort) (ids []string) {
		cursor := (*string)(nil)
		for range entries {
			page, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{Action: &[]string{"sought"}, Sort: &sort, Cursor: cursor, PageSize: ptr(int32(30))})
			if err != nil || page.JSON200 == nil {
				t.Fatalf("audit log: %v", err)
			}
			for _, e := range page.JSON200.Items {
				ids = append(ids, e.Id)
			}
			if cursor = page.JSON200.NextCursor; cursor == nil {
				return ids
			}
		}
		t.Fatal("the list does not end")
		return nil
	}
	if got := walk(client.Time); !slices.Equal(got, want) {
		t.Errorf("oldest first: %d entries, want %d; first %v", len(got), len(want), got[:min(3, len(got))])
	}
	// Newest first: by time descending, and by id ascending within one time.
	newest := slices.Clone(want)
	timeOf := func(id string) int {
		var i int
		fmt.Sscanf(id, "au-long-%d", &i)
		return i / 3
	}
	slices.SortStableFunc(newest, func(a, b string) int {
		if ta, tb := timeOf(a), timeOf(b); ta != tb {
			return tb - ta
		}
		return strings.Compare(a, b)
	})
	if got := walk(client.MinusTime); !slices.Equal(got, newest) {
		t.Errorf("newest first: %d entries, want %d; first %v", len(got), len(newest), got[:min(3, len(got))])
	}
}
