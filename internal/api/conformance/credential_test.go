package conformance_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/getkin/kin-openapi/openapi3filter"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
)

// refusalCause is in the error of the authenticator below, as the name of a
// token or of a user would be in a real one's. It must not reach the caller.
const refusalCause = "cause-known-to-the-authenticator-5d3a"

// refusedCredential is what the refused calls present.
const refusedCredential = "not-a-credential-91c7"

// refuseEveryCredential is an authenticator that accepts nobody. Its error
// says why and repeats what was presented, as a careless one would.
func refuseEveryCredential(_ context.Context, in *openapi3filter.AuthenticationInput) error {
	r := in.RequestValidationInput.Request
	return fmt.Errorf("%s; presented %q %q", refusalCause, r.Header.Get("Authorization"), r.Header.Get("Cookie"))
}

// refusedBodies holds a request body the contract accepts for every operation
// that takes one. With it, an operation that did not ask for a credential
// would do its work, and the check below would see both the status and the
// change. An operation with a body that is not here fails the test, and so
// does an entry that names no such operation, or a body the contract refuses.
// %USER% stands for the id of a user the test created, %LATER% for a time an
// hour from now.
var refusedBodies = map[string]string{
	"createCluster":               `{"name":"refused"}`,
	"replaceCluster":              `{"name":"refused-rename"}`,
	"replaceNotificationReadMark": `{"readThrough":1}`,
	"createClusterIntent":         `{"patches":"machine:\n  sysctls:\n    vm.refused: \"1\"\n"}`,
	"createClusterDescription":    refusedDescription,
	"replaceClusterDescription":   refusedDescription,
	"replaceClusterLead":          `{"by":"hub"}`,
	"replaceClusterIntent":        `{"patches":"machine:\n  sysctls:\n    vm.refused: \"2\"\n"}`,
	"editClusterIntent":           `{"edits":[{"document":"v1alpha1","path":"machine.sysctls{=vm.refused}","value":"3","type":"string"}]}`,
	"editIntentLayer":             `{"edits":[{"document":"v1alpha1","path":"machine.sysctls{=vm.refused}","value":"4","type":"string"}]}`,
	"createApplyRequest":          `{"intentVersion":1}`,
	"createUpgradeRequest":        `{"kind":"talos","toVersion":"v1.14.7","allowTwoControlPlanes":true}`,
	"resumeUpgradeRequest":        `{}`,
	"deleteHeldPods":              `{"pods":[{"namespace":"default","pod":"web-0","podUid":"00000000-0000-4000-8000-000000000001"}]}`,
	"createIntentLayer":           `{"target":{"kind":"role","role":"worker"},"patches":"machine:\n  sysctls:\n    vm.refused: \"3\"\n"}`,
	"replaceIntentLayer":          `{"target":{"kind":"role","role":"controlplane"},"patches":"machine:\n  sysctls:\n    vm.refused: \"4\"\n"}`,
	"createJoinToken":             `{"expiresAt":"%LATER%"}`,
	"createAttachLink":            `{"expiresInSeconds":900}`,
	"createUser":                  `{"issuer":"https://issuer.example","subject":"refused-subject","disabled":false}`,
	"replaceUser":                 `{"disabled":true}`,
	"createRoleBinding":           `{"subject":{"kind":"user","id":"%USER%"},"role":"admin","scope":"fleet","clusterIds":[]}`,
	"replaceRoleBinding":          `{"role":"admin","scope":"fleet","clusterIds":[]}`,
	"createToken":                 `{"description":"refused","role":"admin","scope":"fleet","clusterIds":[],"expiresAt":"%LATER%"}`,

	// It stores nothing: a refusal shows only in the status.
	"validateIntentText":         `{"patches":"machine:\n  sysctls:\n    vm.refused: \"5\"\n","talosLines":["1.14"]}`,
	"formatIntentText":           `{"patches":"machine:\n  sysctls:\n    vm.refused: \"5\"\n","action":"layout"}`,
	"revertClusterIntent":        `{"applyRequestId":"apl-none","dryRun":true}`,
	"createConfigImport":         `{}`,
	"createUpgradeCheck":         `{"kind":"talos","toVersion":"v1.14.7"}`,
	"saveConfigImport":           `{}`,
	"planConfigImportResolution": `{"intentVersion":1}`,
	"resolveConfigImport":        `{"intentVersion":1}`,
}

// TestNoCredentialNoAccess serves the API with an authenticator that refuses
// everything and calls every operation of the contract, each on an object
// that exists and with a request that is otherwise valid. Every one of them
// must answer 401 with problem details and change nothing. The operations
// come from the contract, so a new one is covered without being added here.
func TestNoCredentialNoAccess(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		ctx := context.Background()
		h := newHarnessOf(t, kind)

		// Objects for the operations to act on, made through the open server.
		cl := attach(t, h, "guarded")
		// An intent, so that its reads answer 200 through the open server.
		if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Patches: ptr(intentV1)}); err != nil || r.StatusCode() != http.StatusCreated {
			t.Fatalf("create intent: %v", err)
		}
		if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC))); err != nil {
			t.Fatal(err)
		}
		// An apply request, so that its reads and its cancel have one.
		allowApply(t, h, cl)
		// An agent update of the cluster, so that its read has one: before
		// the apply request and ended, as neither is made while one of the
		// other is open.
		au := agentUpdateOf(t, h, cl.Id)
		// A config import of the cluster, so that its reads have one (it
		// fails at once: the agent never said it reads imports).
		ciResp, err := h.c.CreateConfigImportWithResponse(ctx, cl.Id, nil, client.ConfigImportCreate{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create a config import", ciResp.StatusCode(), http.StatusCreated, ciResp.Body)
		if err := h.srv.ReportAgentUpdate(au.Id, "noRight"); err != nil {
			t.Fatal(err)
		}
		// A join token and an attach link, made before the agent says in its
		// session that it runs upgrade requests: a link is not made for a
		// cluster whose agent is bound to the hub.
		jt, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "join token", jt.StatusCode(), http.StatusCreated, jt.Body)
		al, err := h.c.CreateAttachLinkWithResponse(ctx, cl.Id, nil, client.AttachLinkCreate{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "attach link", al.StatusCode(), http.StatusCreated, al.Body)
		// An upgrade request, so that its reads, cancel and resume have
		// one: canceled before the apply request, which is not made while
		// one is open.
		up := upgradeRequestOf(t, h, cl.Id)
		if c, err := h.c.CancelUpgradeRequestWithResponse(ctx, cl.Id, up.Id); err != nil || c.StatusCode() != http.StatusOK {
			t.Fatalf("cancel the upgrade request: %v", err)
		}
		// A check of an upgrade, so that its read and delete have one.
		uc := upgradeCheckOf(t, h, cl.Id)
		ar := newApplyRequest(t, h, cl.Id, 1)
		// A layer of the intent, made after the apply request at version 1, so that its reads, replace and delete have one.
		layer := newLayer(t, h, cl.Id, client.IntentLayerWrite{Target: roleTarget(t, client.Worker), Patches: layerText("guarded")})
		user := createUser(t, h, "guarded-user")
		binding, err := h.c.CreateRoleBindingWithResponse(ctx, nil, client.RoleBindingCreate{Subject: client.Subject{Kind: client.SubjectKindUser, Id: user.Id}, Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "role binding", binding.StatusCode(), http.StatusCreated, binding.Body)
		tk, err := h.c.CreateTokenWithResponse(ctx, nil, client.TokenCreate{Description: "guarded", Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}, ExpiresAt: later(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "token", tk.StatusCode(), http.StatusCreated, tk.Body)
		refresh, err := h.c.RefreshClusterWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "refresh", refresh.StatusCode(), http.StatusAccepted, refresh.Body)
		op := waitOperation(t, h, *refresh.JSON202) // finished, so that it no longer changes
		machines, err := h.c.ListClusterMachinesWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		changes, err := h.c.ListChangesWithResponse(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		// A description, so that its read answers 200 too: made last, since
		// from then on only it writes the intent. Its rendering replaces the
		// layer made above, so the layers' reads use one of its own.
		if r, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("1")); err != nil || r.StatusCode() != http.StatusCreated {
			t.Fatalf("create description: %v", err)
		}
		rendered, err := h.c.ListIntentLayersWithResponse(ctx, cl.Id, nil)
		if err != nil || rendered.JSON200 == nil || len(rendered.JSON200.Items) == 0 {
			t.Fatalf("the rendered layers: %v", err)
		}
		layer = rendered.JSON200.Items[0]
		auditBefore := auditLog(t, h)
		if len(machines.JSON200.Items) == 0 || len(changes.JSON200.Items) == 0 || len(auditBefore) == 0 {
			t.Fatal("nothing observed or recorded to read")
		}

		// The id of an existing object of each collection: a path parameter is
		// replaced by the id of the collection named just before it.
		ids := map[string]string{
			"clusters":         cl.Id,
			"join-tokens":      jt.JSON201.Id,
			"attach-links":     al.JSON201.Id,
			"machines":         machines.JSON200.Items[0].Id,
			"changes":          changes.JSON200.Items[0].Id,
			"users":            user.Id,
			"role-bindings":    binding.JSON201.Id,
			"tokens":           tk.JSON201.Id,
			"audit-events":     auditBefore[0].Id,
			"operations":       op.Id,
			"apply-requests":   ar.Id,
			"agent-updates":    au.Id,
			"config-imports":   ciResp.JSON201.Id,
			"upgrade-requests": up.Id,
			"upgrade-checks":   uc.Id,
			"versions":         "1",
			"layers":           layer.Id,
			"talos-lines":      "1.14",
		}
		fill := strings.NewReplacer("%LATER%", later(time.Hour).Format(time.RFC3339), "%USER%", user.Id)

		type call struct {
			operationID, method, path, body string
			hasBody                         bool
		}
		var calls []call
		usedBodies := map[string]bool{}
		for template, item := range h.doc.Paths.Map() {
			parts := strings.Split(template, "/")
			for i, p := range parts {
				if !strings.HasPrefix(p, "{") {
					continue
				}
				id, ok := ids[parts[i-1]]
				if !ok {
					t.Fatalf("%s: no object of the collection %q to call it on; create one in this test", template, parts[i-1])
				}
				parts[i] = id
			}
			for method, o := range item.Operations() {
				if takesNoCredential(o) {
					// Checked on its own: testLoginExchange.
					if !slices.Contains(noCredential, o.OperationID) {
						t.Errorf("%s takes no credential in the contract and is not in noCredential", o.OperationID)
					}
					continue
				}
				c := call{operationID: o.OperationID, method: method, path: strings.Join(parts, "/"), hasBody: o.RequestBody != nil}
				if body, ok := refusedBodies[o.OperationID]; ok {
					usedBodies[o.OperationID] = true
					c.body = fill.Replace(body)
				}
				if c.hasBody != (c.body != "") {
					t.Errorf("%s: the operation takes a body: %v, refusedBodies has one: %v; they must agree", o.OperationID, c.hasBody, c.body != "")
				}
				if c.hasBody && c.body != "" {
					var v any
					if err := json.Unmarshal([]byte(c.body), &v); err != nil {
						t.Fatalf("%s: the body in refusedBodies is not JSON: %v", o.OperationID, err)
					}
					media := o.RequestBody.Value.Content.Get("application/json")
					if media == nil || media.Schema == nil {
						t.Errorf("%s: no application/json request body in the contract", o.OperationID)
					} else if err := matchSchema(media.Schema, v); err != nil {
						t.Errorf("%s: the contract refuses the body in refusedBodies, so the call would prove nothing: %v", o.OperationID, err)
					}
				}
				calls = append(calls, c)
			}
		}
		for id := range refusedBodies {
			if !usedBodies[id] {
				t.Errorf("refusedBodies names %s, which is no operation of the contract", id)
			}
		}
		sort.Slice(calls, func(i, j int) bool { return calls[i].operationID < calls[j].operationID })

		// What every read of the contract returns, status and body. The audit
		// log is left out: a refused call is recorded there, and that is checked
		// on its own below.
		reads := func() map[string]string {
			out := map[string]string{}
			for _, c := range calls {
				if c.method != http.MethodGet || c.operationID == "streamEvents" || c.operationID == "listAuditEvents" {
					continue
				}
				req, err := http.NewRequestWithContext(ctx, c.method, h.base+c.path, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := h.d.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				body, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				if err != nil {
					t.Fatal(err)
				}
				out[c.operationID] = fmt.Sprintf("%d %s", resp.StatusCode, body)
			}
			return out
		}
		before := reads()
		for id, read := range before {
			// The old import proposes nothing any more: it names the config import.
			if id == "getIntentImportProposal" && strings.HasPrefix(read, "409 ") {
				continue
			}
			// This cluster's intent is of the patches form: it is not rendered.
			if id == "renderClusterIntent" && strings.HasPrefix(read, "409 ") {
				continue
			}
			// The config import failed at once: it has no proposal.
			if (id == "getConfigImportProposal" || id == "getConfigImportDescription" || id == "getConfigImportPreview" || id == "getConfigImportDifferences") && strings.HasPrefix(read, "409 ") {
				continue
			}
			if !strings.HasPrefix(read, "200 ") {
				t.Fatalf("%s through the open server, before the refused calls: %s", id, read)
			}
		}

		// A stream that is open while the refused calls are made: none of them
		// may send an event to it.
		live := openStream(t, h, nil)

		// The same implementation as a caller whose credential is not accepted.
		d := &contractDoer{t: t, router: h.router, http: h.closedHTTP, seen: map[string]bool{}, seenAfter: map[string]bool{}}

		variants := []struct {
			name string
			prep func(c call, req *http.Request) *http.Request
		}{
			{"no credential", func(_ call, req *http.Request) *http.Request { return req }},
			{"a credential the authenticator refuses", func(_ call, req *http.Request) *http.Request {
				req.Header.Set("Authorization", "Bearer "+refusedCredential)
				req.AddCookie(&http.Cookie{Name: "__Host-minosd-session", Value: refusedCredential})
				return req
			}},
			// The credential is checked before anything else of the request: a
			// request the contract would refuse gets 401 too, not a 400 that
			// describes the contract to a caller without a credential.
			{"no credential and a request the contract refuses", func(c call, req *http.Request) *http.Request {
				bad, err := http.NewRequestWithContext(ctx, c.method, req.URL.String()+"?pageSize=0", strings.NewReader("{"))
				if err != nil {
					t.Fatal(err)
				}
				bad.Header.Set("Content-Type", "application/json")
				return bad
			}},
		}
		for _, v := range variants {
			for _, c := range calls {
				var body io.Reader
				if c.hasBody {
					body = strings.NewReader(c.body)
				}
				// A call that is let through may be the event stream, which
				// never ends: no call waits longer than this.
				callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
				req, err := http.NewRequestWithContext(callCtx, c.method, h.closedBase+c.path, body)
				if err != nil {
					t.Fatal(err)
				}
				if c.hasBody {
					req.Header.Set("Content-Type", "application/json")
				}
				if c.method == http.MethodPut || c.operationID == "editClusterIntent" || c.operationID == "editIntentLayer" {
					req.Header.Set("If-Match", "*")
				}
				req = v.prep(c, req).WithContext(callCtx)
				// The doer also fails the test when the response is not what
				// the contract declares for this operation and status.
				resp, err := d.Do(req)
				if err != nil {
					cancel()
					t.Fatal(err)
				}
				what := c.operationID + ", " + v.name
				if resp.StatusCode != http.StatusUnauthorized {
					// Only the start of the body: it may be a stream.
					start := make([]byte, 200)
					n, _ := resp.Body.Read(start)
					_ = resp.Body.Close()
					cancel()
					t.Errorf("%s: status %d, want 401; body starts: %s", what, resp.StatusCode, start[:n])
					continue
				}
				raw, err := io.ReadAll(resp.Body)
				_ = resp.Body.Close()
				cancel()
				if err != nil {
					t.Fatal(err)
				}
				var p server.Problem
				if ct := resp.Header.Get("Content-Type"); ct != "application/problem+json" {
					t.Errorf("%s: Content-Type %q, want application/problem+json", what, ct)
				} else if err := json.Unmarshal(raw, &p); err != nil || p.Status != http.StatusUnauthorized {
					t.Errorf("%s: body is not problem details of a 401: %s", what, raw)
				}
				// The answer is the same for every refusal: it says nothing
				// of why the authenticator refused, and repeats nothing of
				// what was presented.
				if p.Detail == nil || *p.Detail != "a valid credential is required" {
					t.Errorf("%s: the 401 does not have the one fixed detail: %s", what, raw)
				}
				for _, leak := range []string{refusalCause, refusedCredential} {
					if strings.Contains(string(raw), leak) {
						t.Errorf("%s: the 401 repeats %q: %s", what, leak, raw)
					}
				}
			}
		}
		// What a caller without a credential can send besides the calls above:
		// a request to a path the contract does not have, a very long
		// User-Agent, a body over the limit, and many of each. None is let
		// through, and none leaves anything behind (checked below).
		long := strings.Repeat("u", 100_000)
		for i := 0; i < 1100; i++ {
			method, path, body := http.MethodDelete, "/api/v1alpha1/clusters/"+cl.Id, ""
			want := http.StatusUnauthorized
			switch i % 4 {
			case 1:
				method, path, want = http.MethodPost, fmt.Sprintf("/nowhere/%d", i), http.StatusNotFound
			case 2:
				method, path, want = http.MethodPost, "/api/v1alpha1/tokens/"+jt.JSON201.Secret, http.StatusMethodNotAllowed
			case 3:
				if i > 40 { // a few large bodies are enough
					continue
				}
				method, path, want = http.MethodPost, "/api/v1alpha1/clusters", http.StatusRequestEntityTooLarge
				body = `{"name":"big","description":"` + strings.Repeat("a", httpapi.MaxRequestBody) + `"}`
			}
			req, err := http.NewRequestWithContext(ctx, method, h.closedBase+path, strings.NewReader(body))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("User-Agent", long)
			resp, err := h.closedHTTP.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != want || resp.Header.Get("Content-Type") != "application/problem+json" {
				t.Fatalf("%s %s without a credential: %d %s %s; want %d problem details", method, path, resp.StatusCode, resp.Header.Get("Content-Type"), raw, want)
			}
		}

		for _, id := range h.operations() {
			if !d.seen[id] && !slices.Contains(noCredential, id) {
				t.Errorf("operation %s was not called without a credential", id)
			}
		}
		if len(calls) != len(h.operations())-len(noCredential) {
			t.Errorf("%d operations called, the contract has %d that take a credential", len(calls), len(h.operations())-len(noCredential))
		}

		// Nothing changed: every read returns what it returned before.
		after := reads()
		for id, was := range before {
			if after[id] != was {
				t.Errorf("%s reads differently after the refused calls:\n was %s\n now %s", id, was, after[id])
			}
		}
		// The audit log is what it was: a caller without a credential writes
		// nothing to it, however many calls it makes and whatever it sends.
		auditAfter := auditLog(t, h)
		if len(auditAfter) != len(auditBefore) {
			t.Errorf("the audit log had %d entries and has %d after the refused calls", len(auditBefore), len(auditAfter))
		}
		known := map[string]client.AuditEvent{}
		for _, e := range auditBefore {
			known[e.Id] = e
		}
		for _, e := range auditAfter {
			was, ok := known[e.Id]
			if !ok {
				t.Errorf("audit event %s (%s, %d) was written by a call without a credential", e.Id, e.Action, e.Status)
				continue
			}
			wantSame(t, "audit event "+e.Id, e, was)
		}

		// The refused calls sent no event: the first event the open stream
		// carries is the one of a cluster created now. Had they sent events,
		// they would also have used up the events the hub keeps for a client
		// that resumes.
		end := createCluster(t, h, "after-the-refused-calls")
		events := readEvents(t, live, func(e sse) bool { return true })
		if len(events) != 1 || events[0].name != "resource" || !strings.Contains(events[0].data, `"id":"`+end.Id+`"`) {
			t.Errorf("the first event after the refused calls is %+v, want the creation of %s", events, end.Id)
		}

		// With a credential, every operation, lists and the rest alike,
		// refuses a query parameter it does not declare with 400, naming what
		// it takes and nothing that was sent, and changes nothing.
		unchanged := reads()
		for _, c := range calls {
			var body io.Reader
			if c.hasBody {
				body = strings.NewReader(c.body)
			}
			callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
			req, err := http.NewRequestWithContext(callCtx, c.method, h.base+c.path+"?limit=2&bogus=1", body)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			if c.hasBody {
				req.Header.Set("Content-Type", "application/json")
			}
			if c.method == http.MethodPut || c.operationID == "editClusterIntent" || c.operationID == "editIntentLayer" || c.operationID == "revertClusterIntent" {
				req.Header.Set("If-Match", "*")
			}
			resp, err := h.d.Do(req)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
			_ = resp.Body.Close()
			cancel()
			var p server.Problem
			if resp.StatusCode != http.StatusBadRequest || json.Unmarshal(raw, &p) != nil || p.Detail == nil {
				t.Errorf("%s with an unknown query parameter: %d %s, want 400", c.operationID, resp.StatusCode, raw)
				continue
			}
			if d := *p.Detail; d != "this operation takes no query parameters" && !strings.HasPrefix(d, "a query parameter this operation does not take; it takes ") ||
				strings.Contains(d, "limit") || strings.Contains(d, "bogus") {
				t.Errorf("%s with an unknown query parameter: %q", c.operationID, d)
			}
		}
		again := reads()
		for id, was := range unchanged {
			if now := again[id]; now != was {
				t.Errorf("%s reads differently after the calls with an unknown parameter:\n was %s\n now %s", id, was, now)
			}
		}
	})
}

// auditLog reads the whole audit log through the open server.
func auditLog(t *testing.T, h *harness) []client.AuditEvent {
	t.Helper()
	var out []client.AuditEvent
	params := &client.ListAuditEventsParams{PageSize: ptr(int32(200))}
	for {
		resp, err := h.c.ListAuditEventsWithResponse(context.Background(), params)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "audit log", resp.StatusCode(), http.StatusOK, resp.Body)
		out = append(out, resp.JSON200.Items...)
		if resp.JSON200.NextCursor == nil {
			return out
		}
		params.Cursor = resp.JSON200.NextCursor
	}
}

// refusedDescription is a description the contract accepts.
var refusedDescription = `{"file":"cluster.yaml","files":[{"path":"cluster.yaml","text":"kind: Cluster\n"}]}`
