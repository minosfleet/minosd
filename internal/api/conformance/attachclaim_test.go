package conformance_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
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
	link, path := newLink(t, h, cl.Id)
	run, err := attachpkg.NewRun()
	if err != nil {
		t.Fatal(err)
	}
	other, _ := attachpkg.NewRun()
	now := time.Now()

	// Refused forms of a claim spend nothing and claim nothing.
	for name, body := range map[string][]byte{
		"no key":          []byte(`{"host":"laptop"}`),
		"a short key":     []byte(`{"publicKey":"AAAA","host":"laptop"}`),
		"a bad host":      claimBody(run, "lap top"),
		"another field":   []byte(`{"publicKey":"` + run.PublicKey() + `","host":"laptop","x":1}`),
		"two objects":     append(claimBody(run, "laptop"), claimBody(run, "laptop")...),
		"more than 4 KiB": claimBody(run, strings.Repeat("a", 5000)),
	} {
		if r := runSend(t, h, nil, now, http.MethodPost, path+"/claim", body); r.status != http.StatusBadRequest && r.status != http.StatusRequestEntityTooLarge {
			t.Errorf("a claim with %s: %d %s", name, r.status, r.body)
		}
	}
	if l := readLink(t, h, cl.Id, link.Id); l.State != client.AttachLinkActive || l.ClaimedAt != nil {
		t.Fatalf("after refused claims: %+v", l)
	}

	r := runSend(t, h, nil, now, http.MethodPost, path+"/claim", claimBody(run, "laptop.local"))
	if r.status != http.StatusOK {
		t.Fatalf("claim: %d %s", r.status, r.body)
	}
	var answer attachpkg.Claimed
	if err := json.Unmarshal(r.body, &answer); err != nil || answer.LinkID != link.Id || answer.ClusterID != cl.Id || answer.ClusterName != "claimed" {
		t.Errorf("the claim's answer: %s (%v)", r.body, err)
	}
	// The same run again (its answer lost): the same answer.
	if again := runSend(t, h, nil, now, http.MethodPost, path+"/claim", claimBody(run, "laptop.local")); again.status != http.StatusOK || !bytes.Equal(again.body, r.body) {
		t.Errorf("the same claim again: %d %s", again.status, again.body)
	}
	// Another run: 409, naming the run that holds it.
	if r := runSend(t, h, nil, now, http.MethodPost, path+"/claim", claimBody(other, "elsewhere")); r.status != http.StatusConflict || !strings.Contains(string(r.body), "laptop.local") {
		t.Errorf("another run's claim: %d %s", r.status, r.body)
	}
	l := readLink(t, h, cl.Id, link.Id)
	if l.State != client.AttachLinkClaimed || l.ClaimedAt == nil || l.ClaimedBy == nil || l.ClaimedBy.Host != "laptop.local" || l.ClaimedBy.SourceAddress == "" {
		t.Errorf("the claimed link as read: %+v", l)
	}
	if got := readStates(t, h, cl.Id, client.AttachLinkClaimed); len(got) != 1 || got[0] != link.Id {
		t.Errorf("the list filtered on claimed: %v", got)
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

	// An unsigned fetch, or one of another run, is refused and spends
	// nothing.
	if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusConflict {
		t.Errorf("an unsigned fetch of a claimed link: %d %s", r.status, r.body)
	}
	if r := runSend(t, h, other, now, http.MethodGet, path, nil); r.status != http.StatusConflict {
		t.Errorf("another run's fetch: %d", r.status)
	}
	if r := runSend(t, h, run, now.Add(-time.Hour), http.MethodGet, path, nil); r.status != http.StatusConflict {
		t.Errorf("a fetch signed an hour ago: %d", r.status)
	}
	if got := fetchAudits(t, h, link.Id); got[client.AuditOutcomeDenied] == 0 || got[client.AuditOutcomeSuccess] != 0 {
		t.Errorf("audit of the refused fetches: %v", got)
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
	if r := runSend(t, h, nil, now, http.MethodPost, path+"/claim", claimBody(other, "late")); r.status != http.StatusNotFound {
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
	if r := runSend(t, h, nil, time.Now(), http.MethodPost, path2+"/claim", claimBody(run, "laptop")); r.status != http.StatusOK {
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
