package conformance_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	attachpkg "github.com/minosfleet/minosd/internal/attach"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/hub"
	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/hub/apiserver"
	"github.com/minosfleet/minosd/internal/store"
)

// fetched is one fetch of an attach link as its client saw it.
type fetched struct {
	status int
	header http.Header
	body   []byte
}

// fetch gets a path of the hub without a credential and without following
// a redirect.
func fetch(t *testing.T, h *harness, method, path string) fetched {
	t.Helper()
	req, err := http.NewRequest(method, h.hub.url+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	c := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }, Timeout: 30 * time.Second}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return fetched{status: resp.StatusCode, header: resp.Header, body: body}
}

// newLink creates an attach link of the cluster and returns it with the
// path of its fetch.
func newLink(t *testing.T, h *harness, clusterID string) (client.AttachLinkIssued, string) {
	t.Helper()
	resp, err := h.c.CreateAttachLinkWithResponse(context.Background(), clusterID, nil, client.AttachLinkCreate{})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create attach link", resp.StatusCode(), http.StatusCreated, resp.Body)
	u := resp.JSON201.SecretUrl
	if !strings.HasPrefix(u, testPublicURL+"/attach/") {
		t.Fatalf("the link is not on the hub's public address: it starts %q", u[:min(len(u), len(testPublicURL)+8)])
	}
	return *resp.JSON201, strings.TrimPrefix(u, testPublicURL)
}

// servedToken returns the join token in a served manifest.
func servedToken(t *testing.T, manifest []byte) string {
	t.Helper()
	dec := yaml.NewDecoder(bytes.NewReader(manifest))
	for {
		var doc struct {
			Kind     string `yaml:"kind"`
			Metadata struct {
				Name string `yaml:"name"`
			} `yaml:"metadata"`
			Data map[string]string `yaml:"data"`
		}
		if err := dec.Decode(&doc); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatalf("the manifest is not YAML: %v", err)
		}
		if doc.Kind == "Secret" && doc.Metadata.Name == attachpkg.JoinTokenSecret {
			b, err := base64.StdEncoding.DecodeString(doc.Data["token"])
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	t.Fatal("the manifest has no join token Secret")
	return ""
}

// TestAttachLinkFetch: the fetch of an attach link serves the agent's
// manifest once, with a join token that joins once; every other fetch gets
// the same 404; nothing redirects; no log line, audit entry, error or row of
// the store holds the link's value or the join token's.
func TestAttachLinkFetch(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "fetching")
	var secrets []string

	link, path := newLink(t, h, cl.Id)
	value := strings.TrimPrefix(path, "/attach/")
	secrets = append(secrets, value)

	// Two fetches at once: one manifest.
	var wg sync.WaitGroup
	results := make([]fetched, 2)
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i] = fetch(t, h, http.MethodGet, path)
		}()
	}
	wg.Wait()
	var served []byte
	for _, r := range results {
		switch r.status {
		case http.StatusOK:
			if served != nil {
				t.Fatal("two fetches at once were both served")
			}
			served = r.body
			for name, want := range map[string]string{"Cache-Control": "no-store", "Referrer-Policy": "no-referrer", "Content-Type": "application/yaml"} {
				if got := r.header.Get(name); got != want {
					t.Errorf("served with %s %q, want %q", name, got, want)
				}
			}
		case http.StatusNotFound:
		default:
			t.Errorf("a fetch got %d", r.status)
		}
	}
	if served == nil {
		t.Fatalf("no fetch was served: %d, %d", results[0].status, results[1].status)
	}
	token := servedToken(t, served)
	// The served manifest gives the agent its Role in kube-system, as
	// minosctl's files do.
	for _, kind := range []string{"Role", "RoleBinding"} {
		if !bytes.Contains(served, []byte("kind: "+kind+"\nmetadata:\n  name: "+attachpkg.ComponentsRBAC+"\n  namespace: "+attachpkg.OutsideNamespace+"\n")) {
			t.Errorf("the served manifest has no %s %s in %s", kind, attachpkg.ComponentsRBAC, attachpkg.OutsideNamespace)
		}
	}
	secrets = append(secrets, token)
	if !auth.WellFormed(token, auth.JoinTokenPrefix) {
		t.Fatal("the served join token is not one the hub issues")
	}
	// The manifest is what minosctl writes for this cluster, with this
	// token.
	want, err := attachpkg.RenderServed(attachpkg.Served{ClusterID: cl.Id, HubURL: "https://link.example.test:8443", HubCAPEM: h.hub.linkCA.CertificatePEM(),
		AgentImage: testAgentImage, JoinToken: token})
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(served, want) {
		t.Errorf("the served manifest is not attach's for this cluster:\n%s", strings.ReplaceAll(string(served), base64.StdEncoding.EncodeToString([]byte(token)), "<token>"))
	}

	read, err := h.c.GetAttachLinkWithResponse(ctx, cl.Id, link.Id)
	if err != nil {
		t.Fatal(err)
	}
	if read.JSON200.State != client.AttachLinkUsed || read.JSON200.UsedAt == nil {
		t.Errorf("the link after its fetch: %s", read.Body)
	}
	tokens, err := h.c.ListJoinTokensWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens.JSON200.Items) != 1 || tokens.JSON200.Items[0].State != client.Active {
		t.Fatalf("join tokens after the fetch: %s", tokens.Body)
	}
	if life := tokens.JSON200.Items[0].ExpiresAt.Sub(tokens.JSON200.Items[0].CreatedAt); life < 15*time.Minute || life > link.ExpiresAt.Sub(link.CreatedAt) {
		t.Errorf("the join token lives %s; want at least 15 minutes and no longer than the link", life)
	}

	t.Run("the join token joins once", func(t *testing.T) {
		id, err := h.srv.UseJoinToken(token)
		if err != nil || id != cl.Id {
			t.Fatalf("first use: %q, %v", id, err)
		}
		if _, err := h.srv.UseJoinToken(token); !errors.Is(err, memory.ErrJoinTokenRefused) {
			t.Errorf("second use: %v, want refused", err)
		}
	})

	// Every fetch that is not served gets the same answer.
	refusals := map[string]fetched{"a link fetched before": fetch(t, h, http.MethodGet, path)}
	unknown, _ := auth.NewSecret(auth.AttachLinkPrefix)
	refusals["an unknown link"] = fetch(t, h, http.MethodGet, "/attach/"+unknown)
	refusals["not a link"] = fetch(t, h, http.MethodGet, "/attach/minosd_attach_short")
	refusals["a join token in a link's place"] = fetch(t, h, http.MethodGet, "/attach/"+token)
	refusals["no value"] = fetch(t, h, http.MethodGet, "/attach/")

	revoked, revokedPath := newLink(t, h, cl.Id)
	if del, err := h.c.DeleteAttachLinkWithResponse(ctx, cl.Id, revoked.Id); err != nil || del.StatusCode() != http.StatusNoContent {
		t.Fatalf("revoke: %v", err)
	}
	secrets = append(secrets, strings.TrimPrefix(revokedPath, "/attach/"))
	refusals["a revoked link"] = fetch(t, h, http.MethodGet, revokedPath)

	// An expired link, written to the store as the hub writes one.
	expired, expiredHash := auth.NewSecret(auth.AttachLinkPrefix)
	secrets = append(secrets, expired)
	past := store.Micros(time.Now().Add(-2 * time.Hour))
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		return q.InsertAttachLink(ctx, store.AttachLink{ID: "al-expired", ClusterID: cl.Id, SecretHash: expiredHash, State: "active",
			ExpiresAt: past + int64(time.Hour/time.Microsecond), CreatedAt: past, CreatedByKind: "user", CreatedByID: sql.NullString{String: h.userID, Valid: true}})
	}); err != nil {
		t.Fatal(err)
	}
	refusals["an expired link"] = fetch(t, h, http.MethodGet, "/attach/"+expired)

	gone := createCluster(t, h, "fetching-gone")
	_, gonePath := newLink(t, h, gone.Id)
	secrets = append(secrets, strings.TrimPrefix(gonePath, "/attach/"))
	if del, err := h.c.DeleteClusterWithResponse(ctx, gone.Id); err != nil || del.StatusCode() != http.StatusNoContent {
		t.Fatalf("detach: %v", err)
	}
	refusals["a link of a detached cluster"] = fetch(t, h, http.MethodGet, gonePath)

	// Other methods and shapes of a live link do not spend it.
	live, livePath := newLink(t, h, cl.Id)
	secrets = append(secrets, strings.TrimPrefix(livePath, "/attach/"))
	refusals["HEAD"] = fetch(t, h, http.MethodHead, livePath)
	refusals["POST"] = fetch(t, h, http.MethodPost, livePath)
	refusals["DELETE"] = fetch(t, h, http.MethodDelete, livePath)
	refusals["a slash after the value"] = fetch(t, h, http.MethodGet, livePath+"/")
	refusals["a doubled slash before it"] = fetch(t, h, http.MethodGet, "/"+livePath)
	refusals["a dot segment"] = fetch(t, h, http.MethodGet, "/attach/./"+strings.TrimPrefix(livePath, "/attach/"))
	refusals["a segment and a parent"] = fetch(t, h, http.MethodGet, "/x/.."+livePath)
	refusals["an escaped letter"] = fetch(t, h, http.MethodGet, "/attach/%6Dinosd_attach_"+strings.TrimPrefix(livePath, "/attach/minosd_attach_"))
	refusals["an escaped slash"] = fetch(t, h, http.MethodGet, "/attach%2F"+strings.TrimPrefix(livePath, "/attach/"))

	var first *fetched
	for what, r := range refusals {
		if r.status >= 300 && r.status < 400 {
			t.Errorf("%s: redirected (%d) to %q", what, r.status, r.header.Get("Location"))
			continue
		}
		if r.status != http.StatusNotFound {
			// A served manifest holds a join token: it is not printed.
			t.Errorf("%s: %d, want 404", what, r.status)
			continue
		}
		if r.header.Get("Cache-Control") != "no-store" || r.header.Get("Referrer-Policy") != "no-referrer" {
			t.Errorf("%s: refused with Cache-Control %q and Referrer-Policy %q", what, r.header.Get("Cache-Control"), r.header.Get("Referrer-Policy"))
		}
		if what == "HEAD" {
			continue // no body
		}
		if first == nil {
			first = &r
		}
		if !bytes.Equal(r.body, first.body) || r.header.Get("Content-Type") != first.header.Get("Content-Type") {
			t.Errorf("%s: refused differently: %s, not %s", what, r.body, first.body)
		}
	}
	// None of them spent the live link.
	if read, err := h.c.GetAttachLinkWithResponse(ctx, cl.Id, live.Id); err != nil || read.JSON200.State != client.AttachLinkActive {
		t.Errorf("the live link after the refused fetches: %s", read.Body)
	}
	if r := fetch(t, h, http.MethodGet, livePath); r.status != http.StatusOK {
		t.Errorf("the live link after the refused fetches: %d", r.status)
	} else {
		secrets = append(secrets, servedToken(t, r.body))
	}
	// A query is not read: the link is served once, whatever it carries.
	_, queried := newLink(t, h, cl.Id)
	secrets = append(secrets, strings.TrimPrefix(queried, "/attach/"))
	if r := fetch(t, h, http.MethodGet, queried+"?clusterId=other-query-cluster&namespace=query-namespace"); r.status != http.StatusOK {
		t.Errorf("a link with a query: %d", r.status)
	} else {
		secrets = append(secrets, servedToken(t, r.body))
		// Values no manifest holds: the served one names kube-system itself
		// (the agent's Role there).
		if bytes.Contains(r.body, []byte("query-namespace")) || bytes.Contains(r.body, []byte("other-query-cluster")) {
			t.Error("the manifest holds a value of the query")
		}
	}

	t.Run("the audit log names the fetches without the values", func(t *testing.T) {
		audit, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{Action: &[]string{"fetchAttachLink"}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "audit", audit.StatusCode(), http.StatusOK, audit.Body)
		var served, denied int
		for _, e := range audit.JSON200.Items {
			if e.Resource == nil || e.Resource.Type != "attach-links" || e.Actor.Kind != client.ActorKindUser || e.Actor.Id == nil || *e.Actor.Id != h.actorID {
				t.Errorf("an entry of a fetch: %+v", e)
			}
			switch e.Outcome {
			case client.AuditOutcomeSuccess:
				served++
			case client.AuditOutcomeDenied:
				denied++
			}
		}
		// Three links were served. Refused under their ids: the fetch
		// that lost the race, the first link fetched again, the expired
		// one; the others name no link the hub holds.
		if served != 3 || denied != 3 {
			t.Errorf("%d fetches served and %d refused in the audit log, want 3 and 3", served, denied)
		}
		for _, s := range secrets {
			if bytes.Contains(audit.Body, []byte(s)) {
				t.Error("the audit log holds a value")
			}
		}
	})

	t.Run("no log line, answer or row of the store holds a value", func(t *testing.T) {
		logs := h.hub.logs.String()
		if !strings.Contains(logs, `"operation":"fetchAttachLink"`) {
			t.Fatal("the hub logged no fetch: the scan of its log would prove nothing")
		}
		for _, s := range secrets {
			if strings.Contains(logs, s) {
				t.Error("the hub's log holds a value")
			}
		}
		for _, marker := range []string{auth.AttachLinkPrefix, "/attach/"} {
			if strings.Contains(logs, marker) {
				t.Errorf("the hub's log holds %q", marker)
			}
		}
		for what, r := range refusals {
			for _, s := range secrets {
				if bytes.Contains(r.body, []byte(s)) || slices.ContainsFunc(headerValues(r.header), func(v string) bool { return strings.Contains(v, s) }) {
					t.Errorf("%s: the refusal holds a value", what)
				}
			}
		}
		// The store keeps the hash of the link's value, and the scan sees
		// it: it reads what the hub wrote.
		if !storeHolds(t, h, auth.HashSecret(value)) {
			t.Fatal("the store's files do not hold the hash of the link: the scan would prove nothing")
		}
		for _, s := range secrets {
			if storeHolds(t, h, s) {
				t.Error("the store holds a value of a link or a join token")
			}
		}
	})
}

func headerValues(h http.Header) []string {
	var out []string
	for name, values := range h {
		out = append(out, name)
		out = append(out, values...)
	}
	return out
}

// TestAttachLinkNeedsTheHubsSettings: a hub that lacks what a manifest needs
// makes no link and says what it lacks. A value it does not hold gets the
// one 404, as anywhere; a link it holds and cannot serve gets 503 and is
// not spent.
// TestAgentImagesAbsentWhenNotGiven: a hub given no image of the agent
// names none, rather than an empty string.
func TestAgentImagesAbsentWhenNotGiven(t *testing.T) {
	h := newHarnessOfHub(t, stored, func(o *hub.APIOptions) { o.AttachLinks.Images = nil })
	resp, err := h.c.GetAgentImagesWithResponse(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read", resp.StatusCode(), http.StatusOK, resp.Body)
	if got := strings.TrimSpace(string(resp.Body)); got != "{}" {
		t.Errorf("images of a hub given none: %s, want {}", got)
	}
}

func TestAttachLinkNeedsTheHubsSettings(t *testing.T) {
	h := newHarnessOfHub(t, stored, func(o *hub.APIOptions) {
		o.AttachLinks.Images = agentimages.Fixed{Manage: testAgentManageImage, ManageBundle: testBundle{}}
	})
	cl := createCluster(t, h, "unset")
	resp, err := h.c.CreateAttachLinkWithResponse(context.Background(), cl.Id, nil, client.AttachLinkCreate{})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create without an agent image", resp.StatusCode(), http.StatusUnprocessableEntity, resp.Body)
	if !strings.Contains(string(resp.Body), "agent-image") {
		t.Errorf("the refusal does not name the setting: %s", resp.Body)
	}
	unknown, _ := auth.NewSecret(auth.AttachLinkPrefix)
	if r := fetch(t, h, http.MethodGet, "/attach/"+unknown); r.status != http.StatusNotFound {
		t.Errorf("an unknown link on a hub without links: %d, want 404", r.status)
	}
	held := plantLink(t, h, "al-held", cl.Id, time.Hour)
	if r := fetch(t, h, http.MethodGet, held); r.status != http.StatusServiceUnavailable {
		t.Errorf("a link the hub holds and cannot serve: %d, want 503", r.status)
	}
	// Nor is it claimed: the run would ask its questions for a fetch it cannot have.
	run, _ := attachpkg.NewRun()
	if r := runSend(t, h, run, time.Now(), http.MethodPost, held+"/claim", claimBody(run, "laptop")); r.status != http.StatusServiceUnavailable {
		t.Errorf("a claim of a link the hub cannot serve: %d, want 503", r.status)
	}
	if read, err := h.c.GetAttachLinkWithResponse(context.Background(), cl.Id, "al-held"); err != nil || read.JSON200 == nil || read.JSON200.State != client.AttachLinkActive {
		t.Errorf("the link after it could not be served: %v", err)
	}
}

// plantLink writes an attach link of the cluster into the store as the hub
// writes one, ending after ttl, and returns the path of its fetch.
func plantLink(t *testing.T, h *harness, id, clusterID string, ttl time.Duration) string {
	t.Helper()
	value, hash := auth.NewSecret(auth.AttachLinkPrefix)
	now := time.Now()
	if err := h.hub.store.Write(context.Background(), func(q store.Queries) error {
		return q.InsertAttachLink(context.Background(), store.AttachLink{ID: id, ClusterID: clusterID, SecretHash: hash, State: "active",
			ExpiresAt: store.Micros(now.Add(ttl)), CreatedAt: store.Micros(now), CreatedByKind: "user", CreatedByID: sql.NullString{String: h.userID, Valid: true}})
	}); err != nil {
		t.Fatal(err)
	}
	return "/attach/" + value
}

// fetchAudits counts the audit entries of fetches of one link by outcome.
func fetchAudits(t *testing.T, h *harness, linkID string) map[client.AuditOutcome]int {
	t.Helper()
	resp, err := h.c.ListAuditEventsWithResponse(context.Background(), &client.ListAuditEventsParams{Action: &[]string{"fetchAttachLink"}, ResourceId: &[]string{linkID}})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "audit", resp.StatusCode(), http.StatusOK, resp.Body)
	out := map[client.AuditOutcome]int{}
	for _, e := range resp.JSON200.Items {
		out[e.Outcome]++
	}
	return out
}

// TestAttachLinkOfABoundCluster: while a cluster has an agent bound to the
// hub, a link's join token would replace that agent: no link is made, and a
// link made before is refused like any other, under its id in the audit log.
func TestAttachLinkOfABoundCluster(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "bound")
	link, path := newLink(t, h, cl.Id)
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		if err := q.InsertLinkBinding(ctx, "0123456789abcdef0123456789abcdef", cl.Id, store.Micros(time.Now())); err != nil {
			return err
		}
		_, err := q.ActivateLinkBinding(ctx, "0123456789abcdef0123456789abcdef")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusNotFound {
		t.Errorf("a link of a bound cluster: %d, want 404", r.status)
	}
	if got := fetchAudits(t, h, link.Id); got[client.AuditOutcomeDenied] != 1 || got[client.AuditOutcomeSuccess] != 0 {
		t.Errorf("audit of the refused fetch: %v", got)
	}
	resp, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, client.AttachLinkCreate{})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create for a bound cluster", resp.StatusCode(), http.StatusConflict, resp.Body)
	tokens, err := h.c.ListJoinTokensWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens.JSON200.Items) != 0 {
		t.Errorf("join tokens issued for a bound cluster: %s", tokens.Body)
	}
}

// TestAttachLinkOfADetachedCluster: an agent that said goodbye left its
// binding behind, and its cluster is attached to the same record again by a
// link. The agent back before the link is used, the link is refused.
func TestAttachLinkOfADetachedCluster(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "left")
	state := func(st client.AttachmentState) {
		t.Helper()
		if err := h.hub.store.Write(ctx, func(q store.Queries) error {
			c, err := q.GetCluster(ctx, cl.Id)
			if err != nil {
				return err
			}
			c.AttachmentState = string(st)
			_, err = q.UpdateClusterAttachment(ctx, c)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		if err := q.InsertLinkBinding(ctx, "0123456789abcdef0123456789abcdef", cl.Id, store.Micros(time.Now())); err != nil {
			return err
		}
		_, err := q.ActivateLinkBinding(ctx, "0123456789abcdef0123456789abcdef")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	state(client.AttachmentStateDetached)
	link, path := newLink(t, h, cl.Id)

	// The agent is back: its link would be replaced.
	state(client.AttachmentStateConnected)
	now := time.Now()
	run, err := attachpkg.NewRun()
	if err != nil {
		t.Fatal(err)
	}
	if r := runSend(t, h, run, now, http.MethodPost, path+"/claim", claimBody(run, "laptop")); r.status != http.StatusNotFound {
		t.Errorf("a claim after the agent came back: %d %s", r.status, r.body)
	}
	if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusNotFound {
		t.Errorf("a fetch after the agent came back: %d, want 404", r.status)
	}
	if l := readLink(t, h, cl.Id, link.Id); l.State != client.AttachLinkActive || l.ClaimedAt != nil {
		t.Errorf("the refused link: %+v", l)
	}

	state(client.AttachmentStateDetached)
	if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusOK {
		t.Errorf("a fetch for a detached cluster: %d, want 200", r.status)
	}
}

// TestAttachLinkFetchDetails: the join token lives at least 15 minutes when
// the link had less left; refused fetches of a link are recorded the first
// five times only; a fetch whose write fails spends nothing and is told to
// try again.
func TestAttachLinkFetchDetails(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := createCluster(t, h, "details")

	path := plantLink(t, h, "al-short", cl.Id, 5*time.Minute)
	if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusOK {
		t.Fatalf("a link with five minutes left: %d", r.status)
	}
	tokens, err := h.c.ListJoinTokensWithResponse(ctx, cl.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(tokens.JSON200.Items) != 1 {
		t.Fatalf("join tokens: %s", tokens.Body)
	}
	if life := tokens.JSON200.Items[0].ExpiresAt.Sub(tokens.JSON200.Items[0].CreatedAt); life < 15*time.Minute {
		t.Errorf("the join token of a link with five minutes left lives %s, want at least 15 minutes", life)
	}

	for range 8 {
		if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusNotFound {
			t.Fatalf("a used link: %d", r.status)
		}
	}
	if got := fetchAudits(t, h, "al-short"); got[client.AuditOutcomeDenied] != 5 || got[client.AuditOutcomeSuccess] != 1 {
		t.Errorf("audit of one served and eight refused fetches: %v, want 1 success and 5 denied", got)
	}

	failing := plantLink(t, h, "al-failing", cl.Id, time.Hour)
	h.hub.failFetchAudit.Store(true)
	r := fetch(t, h, http.MethodGet, failing)
	if r.status != http.StatusServiceUnavailable || r.header.Get("Retry-After") == "" {
		t.Errorf("a fetch whose write failed: %d, Retry-After %q", r.status, r.header.Get("Retry-After"))
	}
	if read, err := h.c.GetAttachLinkWithResponse(ctx, cl.Id, "al-failing"); err != nil || read.JSON200 == nil || read.JSON200.State != client.AttachLinkActive {
		t.Errorf("the link after a failed write: %v", err)
	}
	if tokens, err := h.c.ListJoinTokensWithResponse(ctx, cl.Id, nil); err != nil || len(tokens.JSON200.Items) != 1 {
		t.Errorf("a join token was issued by a fetch whose write failed: %v", err)
	}
	if r := fetch(t, h, http.MethodGet, failing); r.status != http.StatusOK {
		t.Errorf("the link after the store came back: %d", r.status)
	}
}

// TestAttachLinkKeepsAForbiddenImport: the manifest served for a cluster
// whose agent said its owner forbids config imports says forbidden, so
// that an attach again by the link keeps it.
func TestAttachLinkKeepsAForbiddenImport(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	for _, c := range []struct{ name, said, want string }{
		{"import-forbidden", store.ConfigImportForbidden, `"--config-import=forbidden"`},
		{"import-allowed", store.ConfigImportAllowed, `"--config-import=allowed"`},
	} {
		cl := createCluster(t, h, c.name)
		if err := h.hub.store.Write(ctx, func(q store.Queries) error {
			_, err := q.SetClusterAgentConfigImport(ctx, cl.Id, 1, c.said)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		_, path := newLink(t, h, cl.Id)
		r := fetch(t, h, http.MethodGet, path)
		if r.status != http.StatusOK || !strings.Contains(string(r.body), c.want) {
			t.Errorf("%s: %d, the manifest does not say %s", c.name, r.status, c.want)
		}
	}
}

// TestAttachLinkOnTheAgentsAddress: where the agent link of the same
// process serves the attach, a new link names its value on the agents'
// address too, with the SHA-256 of the link CA that address serves; that
// handler serves the link CA and fetches the same link once, as the public
// address does. Where it does not, the link names only the public address.
func TestAttachLinkOnTheAgentsAddress(t *testing.T) {
	plain := newHarnessOfHub(t, stored, nil)
	cl := createCluster(t, plain, "public-only")
	issued, _ := newLink(t, plain, cl.Id)
	if issued.ViaAgents != nil || plain.hub.api.AgentsAttach != nil {
		t.Errorf("a hub whose link does not serve the attach names it: %+v", issued.ViaAgents)
	}

	// Without the script's sum (a hub that carries no minosctl) no link
	// names the agents' address: minosctl could not be fetched there.
	noScript := newHarnessOfHub(t, stored, func(o *hub.APIOptions) { o.AttachLinks.AgentsServeAttach = true })
	cl = createCluster(t, noScript, "no-script")
	if issued, _ = newLink(t, noScript, cl.Id); issued.ViaAgents != nil {
		t.Errorf("a hub without minosctl names its agents' address")
	}
	if w := issued.ViaAgentsNotOffered; w == nil || *w != client.AgentsAttachNoMinosctl {
		t.Errorf("a hub without minosctl says why not: %v", w)
	}

	// With minosctl and no agent link of its own, it says that.
	apart := newHarnessOfHub(t, stored, func(o *hub.APIOptions) { o.AttachLinks.ScriptSHA256 = strings.Repeat("c", 64) })
	cl = createCluster(t, apart, "apart")
	if issued, _ = newLink(t, apart, cl.Id); issued.ViaAgents != nil {
		t.Errorf("a hub whose API runs apart from its link names the agents' address")
	} else if w := issued.ViaAgentsNotOffered; w == nil || *w != client.AgentsAttachOtherProcess {
		t.Errorf("a hub whose API runs apart from its link says why not: %v", w)
	}

	script := strings.Repeat("c", 64)
	h := newHarnessOfHub(t, stored, func(o *hub.APIOptions) {
		o.AttachLinks.AgentsServeAttach = true
		o.AttachLinks.ScriptSHA256 = script
	})
	cl = createCluster(t, h, "agents")
	issued, path := newLink(t, h, cl.Id)
	v := issued.ViaAgents
	if v == nil {
		t.Fatal("the link names no address on the agents' side")
	}
	if issued.ViaAgentsNotOffered != nil {
		t.Errorf("a link on the agents' address says why it is not offered: %s", *issued.ViaAgentsNotOffered)
	}
	value := strings.TrimPrefix(path, "/attach/")
	if v.SecretUrl != "https://link.example.test:8443/attach/"+value {
		t.Errorf("the agents' link is not the same value on the link's address")
	}
	ca := h.hub.linkCA.CertificatePEM()
	sum := sha256.Sum256(ca)
	if v.CaSha256 != hex.EncodeToString(sum[:]) {
		t.Errorf("caSha256 %s is not the sum of the link CA's PEM", v.CaSha256)
	}
	if v.ScriptSha256 != script {
		t.Errorf("scriptSha256 %s is not the hub's", v.ScriptSha256)
	}
	agents := h.hub.api.AgentsAttach
	if agents == nil {
		t.Fatal("the API built no handler for the agents' address")
	}
	serve := func(method, p string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, "https://link.example.test:8443"+p, nil)
		r.RemoteAddr = "192.0.2.7:4000"
		w := httptest.NewRecorder()
		agents.ServeHTTP(w, r)
		return w
	}
	if w := serve(http.MethodGet, apiserver.LinkCAPath); w.Code != http.StatusOK || !bytes.Equal(w.Body.Bytes(), ca) {
		t.Errorf("the link CA on the agents' address: %d, %d bytes", w.Code, w.Body.Len())
	} else if got := sha256.Sum256(w.Body.Bytes()); hex.EncodeToString(got[:]) != v.CaSha256 {
		t.Error("the sum of what is served is not the link's caSha256")
	}
	if w := serve(http.MethodPost, apiserver.LinkCAPath); w.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST of the link CA: %d", w.Code)
	}
	for _, p := range []string{"/api/v1alpha1/clusters", "/", "/auth/login", "/link-ca.pem/"} {
		if w := serve(http.MethodGet, p); w.Code != http.StatusNotFound {
			t.Errorf("GET %s on the agents' address: %d, want 404", p, w.Code)
		}
	}
	if w := serve(http.MethodGet, path); w.Code != http.StatusOK || servedToken(t, w.Body.Bytes()) == "" {
		t.Fatalf("the link fetched on the agents' address: %d %s", w.Code, w.Body.String())
	}
	// Reads of the link CA are limited per source, as the client files are.
	limited := false
	for range 100 {
		if serve(http.MethodGet, apiserver.LinkCAPath).Code == http.StatusTooManyRequests {
			limited = true
			break
		}
	}
	if !limited {
		t.Error("100 reads of the link CA from one address were not limited")
	}
	// Once, whichever address: the public one refuses it now.
	if w := serve(http.MethodGet, path); w.Code != http.StatusNotFound {
		t.Errorf("the second fetch on the agents' address: %d", w.Code)
	}
	if r := fetch(t, h, http.MethodGet, path); r.status != http.StatusNotFound {
		t.Errorf("the public fetch after the agents' one: %d", r.status)
	}
}
