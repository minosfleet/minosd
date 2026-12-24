package conformance_test

import (
	"context"
	"net/http"
	"strconv"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/store"
)

// endedRequest makes an apply request of the cluster's intent and cancels it
// while it is pending: it ends at once, and the bell says so. The cluster
// gets an intent and the setting onRequest on the first call.
func endedRequest(t *testing.T, h *harness, cl client.Cluster) string {
	t.Helper()
	ctx := context.Background()
	if got, err := h.c.GetClusterIntentWithResponse(ctx, cl.Id); err != nil {
		t.Fatal(err)
	} else if got.StatusCode() == http.StatusNotFound {
		r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "intent", r.StatusCode(), http.StatusCreated, r.Body)
		allowApply(t, h, cl)
	}
	r := newApplyRequest(t, h, cl.Id, 1)
	c, err := h.c.CancelApplyRequestWithResponse(ctx, cl.Id, r.Id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "cancel", c.StatusCode(), http.StatusOK, c.Body)
	return r.Id
}

func notificationsOf(t *testing.T, c *client.ClientWithResponses) ([]client.Notification, string) {
	t.Helper()
	resp, err := c.ListNotificationsWithResponse(context.Background(), &client.ListNotificationsParams{PageSize: ptr(int32(200))})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "notifications", resp.StatusCode(), http.StatusOK, resp.Body)
	return resp.JSON200.Items, string(resp.Body)
}

func readMarkOf(t *testing.T, c *client.ClientWithResponses) client.NotificationReadMark {
	t.Helper()
	resp, err := c.GetNotificationReadMarkWithResponse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read mark", resp.StatusCode(), http.StatusOK, resp.Body)
	if got := resp.HTTPResponse.Header.Get("ETag"); got != quoted(resp.JSON200.Etag) {
		t.Errorf("the read mark's ETag %q is not its etag %q", got, resp.JSON200.Etag)
	}
	return *resp.JSON200
}

func setMark(t *testing.T, c *client.ClientWithResponses, ifMatch string, through int64) (int, *client.NotificationReadMark, []byte) {
	t.Helper()
	resp, err := c.ReplaceNotificationReadMarkWithResponse(context.Background(), &client.ReplaceNotificationReadMarkParams{IfMatch: ifMatch},
		client.NotificationReadMarkReplace{ReadThrough: through})
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode(), resp.JSON200, resp.Body
}

// testNotifications: the end of an apply request is a notification of its
// cluster, newest first, and the caller's read mark counts what is newer,
// moves only forward and is set again with the same answer.
func testNotifications(t *testing.T, h *harness) {
	cl := attach(t, h, "bell")
	id := endedRequest(t, h, cl)
	items, _ := notificationsOf(t, h.c)
	if len(items) == 0 {
		t.Fatal("no notification after an apply request ended")
	}
	n := items[0]
	if n.ClusterId != cl.Id || n.Kind != client.NotificationApplyEnded || n.Outcome == nil || *n.Outcome != client.NotificationCanceled ||
		n.ApplyRequestId == nil || *n.ApplyRequestId != id || n.Id != strconv.FormatInt(n.Sequence, 10) {
		t.Fatalf("the newest notification: %+v", n)
	}
	for i := 1; i < len(items); i++ {
		if items[i].Sequence >= items[i-1].Sequence {
			t.Fatalf("not the newest first: %d after %d", items[i].Sequence, items[i-1].Sequence)
		}
	}

	m := readMarkOf(t, h.c)
	if m.ReadThrough >= n.Sequence || m.Unread < 1 {
		t.Fatalf("before the mark is set: %+v", m)
	}
	if code, _, body := setMark(t, h.c, quoted("m-stale"), n.Sequence); code != http.StatusPreconditionFailed {
		t.Errorf("a stale tag that would move the mark: %d %s", code, body)
	}
	code, set, body := setMark(t, h.c, quoted(m.Etag), n.Sequence)
	wantStatus(t, "set the mark", code, http.StatusOK, body)
	if set.ReadThrough != n.Sequence || set.Unread != 0 {
		t.Errorf("after the mark was set to the newest: %+v", *set)
	}
	// The same request again, with the tag it was sent with, gives the
	// same answer; a mark further back changes nothing.
	code, again, body := setMark(t, h.c, quoted(m.Etag), n.Sequence)
	wantStatus(t, "set the mark again", code, http.StatusOK, body)
	if *again != *set {
		t.Errorf("the same request again: %+v, first %+v", *again, *set)
	}
	code, back, body := setMark(t, h.c, "*", 0)
	wantStatus(t, "a mark further back", code, http.StatusOK, body)
	if back.ReadThrough != n.Sequence {
		t.Errorf("the mark went back to %d", back.ReadThrough)
	}
	// A mark beyond every notification is held at the newest: it never
	// hides the ones still to come.
	code, far, body := setMark(t, h.c, "*", 1<<62)
	wantStatus(t, "a mark beyond every notification", code, http.StatusOK, body)
	if far.ReadThrough != n.Sequence {
		t.Errorf("a mark beyond every notification was kept at %d, want the newest, %d", far.ReadThrough, n.Sequence)
	}
	endedRequest(t, h, cl)
	if m := readMarkOf(t, h.c); m.ReadThrough != n.Sequence || m.Unread != 1 {
		t.Errorf("after one more notification: %+v", m)
	}
}

// TestNotificationsFollowAccess: a caller sees the notifications of the
// clusters it may read and no other, by a binding to clusters or by labels,
// decided at each read; its unread count counts only those; each person and
// each token has a mark of its own; the stream carries a notification only
// to whoever may read its cluster; and nothing of a cluster's text is in a
// notification.
func TestNotificationsFollowAccess(t *testing.T) {
	h := newHarnessOf(t, stored)
	mine, other, team := attach(t, h, "bell-mine"), attach(t, h, "bell-other"), attach(t, h, "bell-team")
	if code, body := relabel(t, h.c, h, team.Id, map[string]string{"team": "bell"}); code != http.StatusOK {
		t.Fatalf("label: %d %s", code, body)
	}
	endedRequest(t, h, mine)
	endedRequest(t, h, other)
	endedRequest(t, h, team)

	one := h.hub.user(t, "bell-one")
	bind(t, h, client.SubjectKindUser, one, client.Viewer, mine.Id)
	oneSession := h.hub.session(t, one)
	asOne := as(t, h, oneSession)
	labels := h.hub.user(t, "bell-labels")
	bindLabels(t, h, client.SubjectKindUser, labels, client.Viewer, map[string]string{"team": "bell"})
	asLabels := as(t, h, h.hub.session(t, labels))
	asToken := as(t, h, &credential{bearer: issue(t, h, oneSession, client.Viewer, mine.Id).Secret})

	clustersOf := func(items []client.Notification) []string {
		var out []string
		for _, n := range items {
			out = append(out, n.ClusterId)
		}
		return out
	}
	only := func(who string, c *client.ClientWithResponses, want ...string) {
		t.Helper()
		items, body := notificationsOf(t, c)
		if got := clustersOf(items); strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s sees the notifications of %v, want %v", who, got, want)
		}
		for _, text := range []string{"bell-mine", "bell-other", "bell-team", "ip_forward", "team"} {
			if strings.Contains(body, text) {
				t.Errorf("%s: a notification holds %q: %s", who, text, body)
			}
		}
		if m := readMarkOf(t, c); int(m.Unread) > len(items) {
			t.Errorf("%s: %d unread of %d it may read", who, m.Unread, len(items))
		}
	}
	unread := func(who string, c *client.ClientWithResponses, want int32) {
		t.Helper()
		if m := readMarkOf(t, c); m.Unread != want {
			t.Errorf("%s: %d unread, want %d", who, m.Unread, want)
		}
	}
	only("the viewer of one cluster", asOne, mine.Id)
	only("the viewer by labels", asLabels, team.Id)
	only("the token of the viewer of one cluster", asToken, mine.Id)
	only("the admin", h.c, team.Id, other.Id, mine.Id)
	unread("the viewer of one cluster", asOne, 1)
	unread("the viewer by labels", asLabels, 1)
	unread("the admin", h.c, 3)

	// One reads: the others' marks stay where they were, the token's too.
	items, _ := notificationsOf(t, asOne)
	code, _, body := setMark(t, asOne, "*", items[0].Sequence)
	wantStatus(t, "the viewer's mark", code, http.StatusOK, body)
	unread("the viewer of one cluster, after reading", asOne, 0)
	unread("the token of that viewer", asToken, 1)
	unread("the viewer by labels", asLabels, 1)
	unread("the admin", h.c, 3)
	// The admin's mark at the newest of the fleet: what the viewer by
	// labels may read is older, and its count stays.
	all, _ := notificationsOf(t, h.c)
	code, _, body = setMark(t, h.c, "*", all[0].Sequence)
	wantStatus(t, "the admin's mark", code, http.StatusOK, body)
	unread("the admin, after reading", h.c, 0)
	unread("the viewer by labels", asLabels, 1)

	// The stream: a notification of another cluster is not sent; the
	// first one the viewer gets is of its own cluster.
	stream := openStreamAs(t, h, oneSession)
	endedRequest(t, h, other)
	endedRequest(t, h, mine)
	got := readEvents(t, stream, func(e sse) bool { return strings.Contains(e.data, `"kind":"notification"`) })
	if last := got[len(got)-1]; !strings.Contains(last.data, `"clusterId":"`+mine.Id+`"`) {
		t.Errorf("the first notification sent to the viewer of one cluster: %s", last.data)
	}
	unread("the viewer of one cluster, after a new one", asOne, 1)

	// The labels are read at each request: a cluster that loses them takes
	// its notifications out of the viewer's sight.
	if code, body := relabel(t, h.c, h, team.Id, map[string]string{}); code != http.StatusOK {
		t.Fatalf("unlabel: %d %s", code, body)
	}
	only("the viewer by labels, the label gone", asLabels)
	unread("the viewer by labels, the label gone", asLabels, 0)
}

// TestAReadMarkShowsOnlyWhatItsCallerMayRead: the number of a read mark and
// its tag are those of a notification the caller may read, so that neither
// tells of what other clusters did, whatever the caller sends and whatever
// was kept before; the same request sent twice is answered the same, with
// the tag it was first sent with; and what the caller had read stays read.
func TestAReadMarkShowsOnlyWhatItsCallerMayRead(t *testing.T) {
	h := newHarnessOf(t, stored)
	mine, other := attach(t, h, "mark-mine"), attach(t, h, "mark-other")
	endedRequest(t, h, mine)
	endedRequest(t, h, other)
	person := h.hub.user(t, "mark-one")
	bind(t, h, client.SubjectKindUser, person, client.Viewer, mine.Id)
	asOne := as(t, h, h.hub.session(t, person))
	newest := func(c *client.ClientWithResponses) int64 {
		t.Helper()
		items, _ := notificationsOf(t, c)
		if len(items) == 0 {
			t.Fatal("no notification to read")
		}
		return items[0].Sequence
	}
	shows := func(when string, m client.NotificationReadMark, through int64, unread int32) {
		t.Helper()
		if want := (client.NotificationReadMark{ReadThrough: through, Unread: unread, Etag: "m" + strconv.FormatInt(through, 10)}); m != want {
			t.Errorf("%s: %+v, want %+v", when, m, want)
		}
	}
	first, hidden := newest(asOne), newest(h.c)
	if hidden <= first {
		t.Fatalf("the notification the person may not read has the number %d, theirs %d", hidden, first)
	}

	before := readMarkOf(t, asOne)
	shows("before a mark is set", before, 0, 1)
	for _, when := range []string{"a mark beyond every notification", "the same request again"} {
		code, m, body := setMark(t, asOne, quoted(before.Etag), 1<<62)
		wantStatus(t, when, code, http.StatusOK, body)
		shows(when, *m, first, 0)
	}

	// A mark that an earlier hub kept at the newest of the fleet.
	if err := h.hub.store.Write(context.Background(), func(q store.Queries) error {
		_, err := q.RaiseNotificationReadMark(context.Background(), store.MarkOfUser, person, hidden)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	shows("a kept mark on a hidden notification", readMarkOf(t, asOne), first, 0)
	endedRequest(t, h, other)
	shows("after more that the person may not read", readMarkOf(t, asOne), first, 0)
	endedRequest(t, h, mine)
	second := newest(asOne)
	shows("after one more of their own", readMarkOf(t, asOne), first, 1)

	// A tag from before the new one is stale for a request that would hide it.
	if code, _, body := setMark(t, asOne, quoted(before.Etag), 1<<62); code != http.StatusPreconditionFailed {
		t.Errorf("a stale tag over a notification not yet shown: %d %s", code, body)
	}
	code, m, body := setMark(t, asOne, quoted("m"+strconv.FormatInt(first, 10)), second)
	wantStatus(t, "the mark moved on", code, http.StatusOK, body)
	shows("the mark moved on", *m, second, 0)
}

func notificationListSpec(h *harness) listSpec[client.Notification, client.ListNotificationsParams] {
	ctx := context.Background()
	type P = client.ListNotificationsParams
	return listSpec[client.Notification, P]{
		list: func(p *P) (listPage[client.Notification], error) {
			r, err := h.c.ListNotificationsWithResponse(ctx, p)
			if err != nil {
				return listPage[client.Notification]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.Notification]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.Notification]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.NotificationSort(sort))
			}
		},
		id:          func(n client.Notification) string { return n.Id },
		defaultSort: "-sequence",
		sorts: map[string]func(client.Notification) string{
			"sequence": func(n client.Notification) string { return strings.Repeat("0", 20-len(n.Id)) + n.Id },
		},
	}
}
