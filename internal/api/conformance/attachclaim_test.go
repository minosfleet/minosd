package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	attachpkg "github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// runSend sends a run's request on a link path: signed by run when run is
// not nil, at the time at.
func runSend(t *testing.T, h *harness, run *attachpkg.Run, at time.Time, method, path string, body []byte) fetched {
	t.Helper()
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, h.hub.url+path, r)
	if err != nil {
		t.Fatal(err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if run != nil {
		run.Sign(req, body, at)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 30 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return fetched{status: resp.StatusCode, header: resp.Header, body: b}
}

func claimBody(run *attachpkg.Run, host string) []byte {
	b, _ := json.Marshal(map[string]string{"publicKey": run.PublicKey(), "host": host})
	return b
}

func readLink(t *testing.T, h *harness, clusterID, id string) client.AttachLink {
	t.Helper()
	resp, err := h.c.GetAttachLinkWithResponse(context.Background(), clusterID, id)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read attach link", resp.StatusCode(), http.StatusOK, resp.Body)
	return *resp.JSON200
}

// TestAttachLinkClaim: a run claims a link with its key; from then on the
// link serves that run only, by its signature, and keeps the steps the run
// reports for the console. Another key, an unsigned fetch, a signature too
// old or of another body is refused and spends nothing.
func TestAttachLinkClaim(t *testing.T) {
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "claimed")
	// The record had an agent: the claim's answer names its cluster.
	ca := strings.Repeat("ab", 32)
	if err := h.hub.store.Write(context.Background(), func(q store.Queries) error {
		_, err := q.SetClusterAgentKubeCA(context.Background(), cl.Id, ca)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	link, path := newLink(t, h, cl.Id)
	run, err := attachpkg.NewRun()
	if err != nil {
		t.Fatal(err)
	}
	other, _ := attachpkg.NewRun()
	now := time.Now()

	// Refused forms of a claim spend nothing and claim nothing.
	for name, body := range map[string][]byte{
		"no key":        []byte(`{"host":"laptop"}`),
		"a short key":   []byte(`{"publicKey":"AAAA","host":"laptop"}`),
		"a bad host":    claimBody(run, "lap top"),
		"another field": []byte(`{"publicKey":"` + run.PublicKey() + `","host":"laptop","x":1}`),
		"two objects":   append(claimBody(run, "laptop"), claimBody(run, "laptop")...),
	} {
		if r := runSend(t, h, run, now, http.MethodPost, path+"/claim", body); r.status != http.StatusBadRequest {
			t.Errorf("a claim with %s: %d %s", name, r.status, r.body)
		}
	}
	// A sound claim over 4 KiB: the body's limit, not its form.
	padded := append(claimBody(run, "laptop"), bytes.Repeat([]byte(" "), 5000)...)
	if r := runSend(t, h, run, now, http.MethodPost, path+"/claim", padded); r.status != http.StatusRequestEntityTooLarge {
		t.Errorf("a claim over 4 KiB: %d %s", r.status, r.body)
	}
	// A claim not signed by its key, or signed by a clock ten minutes off,
	// says so, and claims nothing.
	if r := runSend(t, h, nil, now, http.MethodPost, path+"/claim", claimBody(run, "laptop")); r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "clock") {
		t.Errorf("an unsigned claim: %d %s", r.status, r.body)
	}
	if r := runSend(t, h, run, now.Add(-10*time.Minute), http.MethodPost, path+"/claim", claimBody(run, "laptop")); r.status != http.StatusBadRequest || !strings.Contains(string(r.body), "clock") {
		t.Errorf("a claim from a clock ten minutes off: %d %s", r.status, r.body)
	}
	if r := runSend(t, h, other, now, http.MethodPost, path+"/claim", claimBody(run, "laptop")); r.status != http.StatusBadRequest {
		t.Errorf("a claim signed by another key than it carries: %d %s", r.status, r.body)
	}
	if l := readLink(t, h, cl.Id, link.Id); l.State != client.AttachLinkActive || l.ClaimedAt != nil {
		t.Fatalf("after refused claims: %+v", l)
	}

	r := runSend(t, h, run, now, http.MethodPost, path+"/claim", claimBody(run, "laptop.local"))
	if r.status != http.StatusOK {
		t.Fatalf("claim: %d %s", r.status, r.body)
	}
	var answer attachpkg.Claimed
	if err := json.Unmarshal(r.body, &answer); err != nil || answer.LinkID != link.Id || answer.ClusterID != cl.Id || answer.ClusterName != "claimed" || !slices.Equal(answer.KubernetesCA, []string{ca}) {
		t.Errorf("the claim's answer: %s (%v)", r.body, err)
	}
	// The same run again (its answer lost): the same answer.
	if again := runSend(t, h, run, now, http.MethodPost, path+"/claim", claimBody(run, "laptop.local")); again.status != http.StatusOK || !bytes.Equal(again.body, r.body) {
		t.Errorf("the same claim again: %d %s", again.status, again.body)
	}
	// Another run: 409, naming the run that holds it.
	if r := runSend(t, h, other, now, http.MethodPost, path+"/claim", claimBody(other, "elsewhere")); r.status != http.StatusConflict || !strings.Contains(string(r.body), "laptop.local") {
		t.Errorf("another run's claim: %d %s", r.status, r.body)
	}
	// The claim and the refused one are in the audit log, the refusal as 409.
	if got := auditsOf(t, h, "claimAttachLink", link.Id); len(got) != 2 || outcomes(got) != "denied 409, success 200" {
		t.Errorf("audit of the claims: %+v", got)
	} else if e := got[slices.IndexFunc(got, func(e client.AuditEvent) bool { return e.Outcome == client.AuditOutcomeSuccess })]; e.Reason == nil || !strings.Contains(*e.Reason, "laptop.local") {
		t.Errorf("the claim's audit names no host: %+v", e)
	}
	l := readLink(t, h, cl.Id, link.Id)
	if l.State != client.AttachLinkClaimed || l.ClaimedAt == nil || l.ClaimedBy == nil || l.ClaimedBy.Host != "laptop.local" {
		t.Errorf("the claimed link as read: %+v", l)
	}
	// The address the claim came from is the audit log's, not the read's.
	if raw, err := h.c.GetAttachLink(context.Background(), cl.Id, link.Id); err != nil {
		t.Fatal(err)
	} else {
		b, _ := io.ReadAll(raw.Body)
		raw.Body.Close()
		if strings.Contains(string(b), "sourceAddress") || strings.Contains(string(b), "127.0.0.1") {
			t.Errorf("the read names where the claim came from: %s", b)
		}
	}
	if got := readStates(t, h, cl.Id, client.AttachLinkClaimed); len(got) != 1 || got[0] != link.Id {
		t.Errorf("the list filtered on claimed: %v", got)
	}

	// An unsigned fetch, or one of another run, is refused and spends
	// nothing. Refusals of a link are audited up to five, claims, fetches
	// and reports together: these come before the reports' refusals.
	if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusConflict {
		t.Errorf("an unsigned fetch of a claimed link: %d %s", r.status, r.body)
	}
	if r := runSend(t, h, other, now, http.MethodGet, path, nil); r.status != http.StatusConflict {
		t.Errorf("another run's fetch: %d", r.status)
	}
	if r := runSend(t, h, run, now.Add(-time.Hour), http.MethodGet, path, nil); r.status != http.StatusConflict {
		t.Errorf("a fetch signed an hour ago: %d", r.status)
	}
	if got := auditsOf(t, h, "fetchAttachLink", link.Id); len(got) == 0 || !strings.HasPrefix(outcomes(got), "denied 409") || strings.Contains(outcomes(got), "success") {
		t.Errorf("audit of the refused fetches: %+v", got)
	}
	// Reports: signed by the run, of the closed list.
	step := func(run *attachpkg.Run, at time.Time, body string) int {
		return runSend(t, h, run, at, http.MethodPost, path+"/progress", []byte(body)).status
	}
	if s := step(run, now, `{"step":"clusterChecked","machines":4,"talosVersion":"v1.14.7","kubernetesVersion":"v1.36.3"}`); s != http.StatusNoContent {
		t.Errorf("a report: %d", s)
	}
	for name, s := range map[string]int{
		"unsigned":      step(nil, now, `{"step":"awaitingYes"}`),
		"another run":   step(other, now, `{"step":"awaitingYes"}`),
		"too old":       step(run, now.Add(-10*time.Minute), `{"step":"awaitingYes"}`),
		"too new":       step(run, now.Add(10*time.Minute), `{"step":"awaitingYes"}`),
		"unknown step":  step(run, now, `{"step":"rm -rf"}`),
		"zero machines": step(run, now, `{"step":"clusterChecked","machines":0}`),
		"a bad version": step(run, now, `{"step":"clusterChecked","talosVersion":"1.14"}`),
		"a bad mode":    step(run, now, `{"step":"modeSet","mode":"root"}`),
		"another field": step(run, now, `{"step":"modeSet","path":"/home/x"}`),
		"not an object": step(run, now, `"modeSet"`),
	} {
		if s == http.StatusNoContent {
			t.Errorf("a report %s was kept", name)
		}
	}
	// Refused reports are in the audit log.
	if got := auditsOf(t, h, "reportAttachProgress", link.Id); len(got) == 0 || !strings.HasPrefix(outcomes(got), "denied 409") || strings.Contains(outcomes(got), "success") {
		t.Errorf("audit of the refused reports: %+v", got)
	}
	// A body other than the one signed.
	req, _ := http.NewRequest(http.MethodPost, h.hub.url+path+"/progress", strings.NewReader(`{"step":"stopped"}`))
	req.Header.Set("Content-Type", "application/json")
	run.Sign(req, []byte(`{"step":"awaitingYes"}`), now)
	if resp, err := http.DefaultClient.Do(req); err != nil || resp.StatusCode != http.StatusConflict {
		t.Errorf("a report whose body is not the signed one: %v %v", resp, err)
	} else {
		resp.Body.Close()
	}
	if s := step(run, now, `{"step":"awaitingYes"}`); s != http.StatusNoContent {
		t.Errorf("a second step: %d", s)
	}
	// A step again replaces itself.
	if s := step(run, now, `{"step":"clusterChecked","machines":5,"talosVersion":"v1.14.7"}`); s != http.StatusNoContent {
		t.Errorf("a step again: %d", s)
	}
	l = readLink(t, h, cl.Id, link.Id)
	if l.Progress == nil || len(*l.Progress) != 2 {
		t.Fatalf("progress: %+v", l.Progress)
	}
	if p := (*l.Progress)[1]; p.Step != client.AttachStepClusterChecked || p.Machines == nil || *p.Machines != 5 || p.KubernetesVersion != nil {
		t.Errorf("the replaced step: %+v", p)
	}

	// The run's own fetch is served, once.
	served := runSend(t, h, run, now, http.MethodGet, path, nil)
	if served.status != http.StatusOK || servedToken(t, served.body) == "" {
		t.Fatalf("the run's fetch: %d", served.status)
	}
	if r := runSend(t, h, run, now, http.MethodGet, path, nil); r.status != http.StatusNotFound {
		t.Errorf("the run's second fetch: %d", r.status)
	}
	l = readLink(t, h, cl.Id, link.Id)
	if l.State != client.AttachLinkUsed || l.ClaimedBy == nil {
		t.Errorf("the used link: %+v", l)
	}
	// After the fetch the run still reports (applied, mode set).
	if s := step(run, now, `{"step":"modeSet","mode":"observe"}`); s != http.StatusNoContent {
		t.Errorf("a report after the fetch: %d", s)
	}
	// A claim of a used link is refused like any other.
	if r := runSend(t, h, other, now, http.MethodPost, path+"/claim", claimBody(other, "late")); r.status != http.StatusNotFound {
		t.Errorf("a claim of a used link: %d", r.status)
	}
	// An hour after the fetch, a link takes no report.
	value, hash := auth.NewSecret(auth.AttachLinkPrefix)
	if err := h.hub.store.Write(context.Background(), func(q store.Queries) error {
		return q.InsertAttachLink(context.Background(), store.AttachLink{ID: "al-0123456789abcdef01234567", ClusterID: cl.Id, SecretHash: hash, State: "used",
			ExpiresAt: store.Micros(now.Add(-30 * time.Minute)), CreatedAt: store.Micros(now.Add(-2 * time.Hour)), UsedAt: sql.NullInt64{Int64: store.Micros(now.Add(-61 * time.Minute)), Valid: true},
			CreatedByKind: "user", CreatedByID: sql.NullString{String: h.userID, Valid: true},
			ClaimKey: sql.NullString{String: run.PublicKey(), Valid: true}, ClaimedAt: sql.NullInt64{Int64: store.Micros(now.Add(-62 * time.Minute)), Valid: true}})
	}); err != nil {
		t.Fatal(err)
	}
	if r := runSend(t, h, run, now, http.MethodPost, "/attach/"+value+"/progress", []byte(`{"step":"stopped"}`)); r.status != http.StatusNotFound {
		t.Errorf("a report an hour after the fetch: %d", r.status)
	}
	// Of the link's many refusals, claims, fetches and reports together,
	// five are in the audit log: no more for whoever holds its value.
	denied := 0
	for _, action := range []string{"claimAttachLink", "fetchAttachLink", "reportAttachProgress"} {
		for _, e := range auditsOf(t, h, action, link.Id) {
			if e.Outcome == client.AuditOutcomeDenied {
				denied++
			}
		}
	}
	if denied != 5 {
		t.Errorf("audited refusals of the link: %d, want 5", denied)
	}
}

// TestAttachLinkUnclaimed: a link no run claimed is fetched as before, and
// takes no report.
func TestAttachLinkUnclaimed(t *testing.T) {
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "unclaimed")
	link, path := newLink(t, h, cl.Id)
	run, _ := attachpkg.NewRun()
	if r := runSend(t, h, run, time.Now(), http.MethodPost, path+"/progress", []byte(`{"step":"awaitingYes"}`)); r.status != http.StatusNotFound {
		t.Errorf("a report on an unclaimed link: %d", r.status)
	}
	if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusOK {
		t.Errorf("an unsigned fetch of an unclaimed link: %d", r.status)
	}
	if l := readLink(t, h, cl.Id, link.Id); l.State != client.AttachLinkUsed || l.ClaimedAt != nil || l.Progress != nil {
		t.Errorf("the link: %+v", l)
	}
	// A new link ends a claimed one: the run's fetch gets the refusal.
	link2, path2 := newLink(t, h, createCluster(t, h, "renewed").Id)
	_ = link2
	if r := runSend(t, h, run, time.Now(), http.MethodPost, path2+"/claim", claimBody(run, "laptop")); r.status != http.StatusOK {
		t.Fatalf("claim: %d", r.status)
	}
	newLink(t, h, link2.ClusterId)
	if r := runSend(t, h, run, time.Now(), http.MethodGet, path2, nil); r.status != http.StatusNotFound {
		t.Errorf("a claimed link after a new one was made: %d", r.status)
	}
}

func readStates(t *testing.T, h *harness, clusterID string, state client.AttachLinkState) []string {
	t.Helper()
	resp, err := h.c.ListAttachLinksWithResponse(context.Background(), clusterID, &client.ListAttachLinksParams{State: &[]client.AttachLinkState{state}})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "list attach links", resp.StatusCode(), http.StatusOK, resp.Body)
	var ids []string
	for _, l := range resp.JSON200.Items {
		ids = append(ids, l.Id)
	}
	return ids
}

// auditsOf lists the audit entries of an action on a link, newest first.
func auditsOf(t *testing.T, h *harness, action, linkID string) []client.AuditEvent {
	t.Helper()
	resp, err := h.c.ListAuditEventsWithResponse(context.Background(), &client.ListAuditEventsParams{Action: &[]string{action}, ResourceId: &[]string{linkID}})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "audit", resp.StatusCode(), http.StatusOK, resp.Body)
	return resp.JSON200.Items
}

// outcomes says the entries' outcomes and statuses, sorted and distinct.
func outcomes(es []client.AuditEvent) string {
	var out []string
	for _, e := range es {
		out = append(out, fmt.Sprintf("%s %d", e.Outcome, e.Status))
	}
	slices.Sort(out)
	return strings.Join(slices.Compact(out), ", ")
}

// insertLink puts a link straight into the store, for states the API
// does not make at once.
func insertLink(t *testing.T, h *harness, l store.AttachLink) string {
	t.Helper()
	value, hash := auth.NewSecret(auth.AttachLinkPrefix)
	l.SecretHash, l.CreatedByKind, l.CreatedByID = hash, "user", sql.NullString{String: h.userID, Valid: true}
	if err := h.hub.store.Write(context.Background(), func(q store.Queries) error { return q.InsertAttachLink(context.Background(), l) }); err != nil {
		t.Fatal(err)
	}
	return "/attach/" + value
}

// TestAttachLinkClaimRefused: an expired link, a link of a cluster with a
// bound agent, and reports on a claimed link past its life get the one
// refusal, and nothing is claimed or kept.
func TestAttachLinkClaimRefused(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "refused")
	run, _ := attachpkg.NewRun()
	now := time.Now()

	expired := insertLink(t, h, store.AttachLink{ID: "al-0123456789abcdef0123ee01", ClusterID: cl.Id, State: "active",
		ExpiresAt: store.Micros(now.Add(-time.Minute)), CreatedAt: store.Micros(now.Add(-time.Hour))})
	if r := runSend(t, h, run, now, http.MethodPost, expired+"/claim", claimBody(run, "laptop")); r.status != http.StatusNotFound {
		t.Errorf("a claim of an expired link: %d %s", r.status, r.body)
	}
	if got := auditsOf(t, h, "claimAttachLink", "al-0123456789abcdef0123ee01"); len(got) != 1 || got[0].Outcome != client.AuditOutcomeDenied || got[0].Status != http.StatusNotFound {
		t.Errorf("audit of the claim of an expired link: %+v", got)
	}

	// A claimed link that expired unfetched takes no report.
	lapsed := insertLink(t, h, store.AttachLink{ID: "al-0123456789abcdef0123ee02", ClusterID: cl.Id, State: "active",
		ExpiresAt: store.Micros(now.Add(-time.Minute)), CreatedAt: store.Micros(now.Add(-time.Hour)),
		ClaimKey: sql.NullString{String: run.PublicKey(), Valid: true}, ClaimedAt: sql.NullInt64{Int64: store.Micros(now.Add(-30 * time.Minute)), Valid: true}})
	if r := runSend(t, h, run, now, http.MethodPost, lapsed+"/progress", []byte(`{"step":"stopped"}`)); r.status != http.StatusNotFound {
		t.Errorf("a report on a claimed link that expired: %d %s", r.status, r.body)
	}
	// An unsigned one gets the same, naming no host.
	if r := runSend(t, h, nil, now, http.MethodPost, lapsed+"/progress", []byte(`{"step":"stopped"}`)); r.status != http.StatusNotFound {
		t.Errorf("an unsigned report on a claimed link that expired: %d %s", r.status, r.body)
	}

	// A link of a cluster whose agent is bound to the hub is not claimed.
	link, path := newLink(t, h, cl.Id)
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		if err := q.InsertLinkBinding(ctx, "0123456789abcdef0123456789abcdee", cl.Id, store.Micros(now)); err != nil {
			return err
		}
		_, err := q.ActivateLinkBinding(ctx, "0123456789abcdef0123456789abcdee")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := runSend(t, h, run, now, http.MethodPost, path+"/claim", claimBody(run, "laptop")); r.status != http.StatusNotFound {
		t.Errorf("a claim of a bound cluster's link: %d %s", r.status, r.body)
	}
	if l := readLink(t, h, cl.Id, link.Id); l.ClaimedAt != nil {
		t.Errorf("a bound cluster's link was claimed: %+v", l)
	}
}
