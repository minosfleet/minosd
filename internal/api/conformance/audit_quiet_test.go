package conformance_test

import (
	"context"
	"net/http"
	"testing"

	"github.com/minosfleet/minosd/internal/api/client"
)

// TestACallThatChangesNothingLeavesNoAuditEntry: the check of an intent
// text and its format proposal store nothing, so they leave no entry (the
// console sends a check at each pause in typing); the same call refused
// before it runs, for a caller granted only another cluster, is recorded, as
// every refusal of a caller who is granted something is.
func TestACallThatChangesNothingLeavesNoAuditEntry(t *testing.T) {
	for _, kind := range []string{inMemory, stored} {
		t.Run(kind, func(t *testing.T) { quietCalls(t, kind) })
	}
}

func quietCalls(t *testing.T, kind string) {
	ctx := context.Background()
	h := newHarnessOf(t, kind)
	cl := createCluster(t, h, "checked-quietly")
	count := func(action string) int {
		t.Helper()
		n := 0
		for _, e := range auditLog(t, h) {
			if e.Action == action {
				n++
			}
		}
		return n
	}
	const text = "machine:\n  sysctls:\n    quiet.one: \"1\"\n"
	for range 3 {
		v, err := h.c.ValidateIntentTextWithResponse(ctx, cl.Id, client.IntentValidationRequest{Patches: text, TalosLines: &[]client.TalosLine{"1.14"}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "check", v.StatusCode(), http.StatusOK, v.Body)
		f, err := h.c.FormatIntentTextWithResponse(ctx, cl.Id, client.IntentFormatRequest{Action: client.IntentFormatLayout, Patches: text})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "format", f.StatusCode(), http.StatusOK, f.Body)
		d, err := h.c.CheckClusterDescriptionWithResponse(ctx, cl.Id, aDescription("1"))
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "check of a description", d.StatusCode(), http.StatusOK, d.Body)
	}
	// A refused text is answered as a save would answer it, and is no change either.
	if v, err := h.c.ValidateIntentTextWithResponse(ctx, cl.Id, client.IntentValidationRequest{Patches: "machine:\n  $patch: delete\n"}); err != nil || v.StatusCode() != http.StatusUnprocessableEntity {
		t.Fatalf("a refused text: %v", err)
	}
	if n := count("validateIntentText") + count("formatIntentText") + count("checkClusterDescription"); n != 0 {
		t.Errorf("checks and format proposals left %d audit entries", n)
	}
	if kind != stored {
		return // the in-memory server has no sign-in: the refusal below is the hub's
	}

	// A caller granted only another cluster is refused before the check runs: recorded.
	other := createCluster(t, h, "checked-elsewhere")
	viewer := h.hub.user(t, "viewer-of-another-cluster")
	bind(t, h, client.SubjectKindUser, viewer, client.Viewer, other.Id)
	if got, body := status(t, h, h.hub.session(t, viewer), http.MethodPost, "/api/v1alpha1/clusters/"+cl.Id+"/intent/validation", `{"patches":"machine:\n  sysctls:\n    quiet.one: \"1\"\n","talosLines":["1.14"]}`); got != http.StatusForbidden && got != http.StatusNotFound {
		t.Fatalf("a viewer of another cluster checks a text here: %d %s", got, body)
	}
	log, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{ActorId: &[]string{viewer}})
	if err != nil || log.JSON200 == nil {
		t.Fatalf("audit log: %v", err)
	}
	if len(log.JSON200.Items) != 1 || log.JSON200.Items[0].Action != "validateIntentText" || log.JSON200.Items[0].Outcome == client.AuditOutcomeSuccess {
		t.Errorf("the refused check: %s", log.Body)
	}
}

// TestAnAuditEntryNamesItsUser: an entry's actor carries the user's name as
// the hub holds it when the entry is read, beside the id; a token has none.
func TestAnAuditEntryNamesItsUser(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	u, err := h.c.GetUserWithResponse(ctx, h.userID)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read the admin", u.StatusCode(), http.StatusOK, u.Body)
	r, err := h.c.ReplaceUserWithResponse(ctx, h.userID, &client.ReplaceUserParams{IfMatch: `"` + u.JSON200.Etag + `"`}, client.UserReplace{DisplayName: ptr("Åsa Ödman")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "name the admin", r.StatusCode(), http.StatusOK, r.Body)
	want := "Åsa Ödman"
	if r.JSON200.Email != nil && *r.JSON200.Email != "" {
		want = *r.JSON200.Email // the e-mail address comes first, as everywhere
	}
	createCluster(t, h, "named-in-the-log")

	l, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{ActorId: &[]string{h.userID}, Action: &[]string{"createCluster"}})
	if err != nil || l.JSON200 == nil || len(l.JSON200.Items) == 0 {
		t.Fatalf("the admin's entries: %v", err)
	}
	e := l.JSON200.Items[0]
	if e.Actor.Name == nil || *e.Actor.Name != want || e.Actor.Id == nil || *e.Actor.Id != h.userID {
		t.Errorf("listed: the actor %+v, want the name %q beside the id", e.Actor, want)
	}
	g, err := h.c.GetAuditEventWithResponse(ctx, e.Id)
	if err != nil || g.JSON200 == nil {
		t.Fatalf("read the entry: %v", err)
	}
	if g.JSON200.Actor.Name == nil || *g.JSON200.Actor.Name != want {
		t.Errorf("read: the actor %+v, want the name %q", g.JSON200.Actor, want)
	}
}
