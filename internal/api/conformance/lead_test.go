package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// limitedToken issues a token limited to the description of cluster.
func limitedToken(t *testing.T, c *client.ClientWithResponses, clusterID string) *client.TokenIssued {
	t.Helper()
	limit := client.TokenLimitDescription
	r, err := c.CreateTokenWithResponse(context.Background(), nil, client.TokenCreate{Description: "ci", Role: client.Operator, Scope: client.ScopeClusters,
		ClusterIds: []string{clusterID}, ExpiresAt: later(time.Hour), Limit: &limit})
	if err != nil || r.JSON201 == nil {
		t.Fatalf("a limited token: %v %d %s", err, r.StatusCode(), r.Body)
	}
	if r.JSON201.Limit == nil || *r.JSON201.Limit != client.TokenLimitDescription {
		t.Errorf("the issued token's limit: %v", r.JSON201.Limit)
	}
	return r.JSON201
}

func external(source, tokenID string) client.ClusterLeadReplace {
	return client.ClusterLeadReplace{By: client.LeadByExternal, Source: &source, WriterId: &tokenID}
}

func testLead(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "led")

	var etag string
	t.Run("the hub leads a cluster whose lead was never changed", func(t *testing.T) {
		r, err := h.c.GetClusterLeadWithResponse(ctx, cl.Id)
		if err != nil || r.JSON200 == nil {
			t.Fatalf("%v %d", err, r.StatusCode())
		}
		l := r.JSON200
		if l.By != client.LeadByHub || l.State != client.LeadActive || l.Source != nil || l.WriterId != nil || l.ChangedBy != nil {
			t.Errorf("%+v", l)
		}
		wantETag(t, "lead", r.HTTPResponse, l.Etag)
		etag = l.Etag
	})

	if r, err := h.c.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("1")); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("the description: %v %d %s", err, r.StatusCode(), r.Body)
	}
	limited := limitedToken(t, h.c, cl.Id)

	t.Run("a token limited to a description is of one cluster, as operator", func(t *testing.T) {
		limit := client.TokenLimitDescription
		second := attach(t, h, "led-second")
		for what, body := range map[string]client.TokenCreate{
			"a viewer":     {Role: client.Viewer, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id}},
			"the fleet":    {Role: client.Operator, Scope: client.ScopeFleet, ClusterIds: []string{}},
			"no clusters":  {Role: client.Operator, Scope: client.ScopeClusters, ClusterIds: []string{}},
			"two clusters": {Role: client.Operator, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id, second.Id}},
		} {
			body.Description, body.ExpiresAt, body.Limit = "x", later(time.Hour), &limit
			r, err := h.c.CreateTokenWithResponse(ctx, nil, body)
			if err != nil || r.StatusCode() != http.StatusUnprocessableEntity {
				t.Errorf("%s: %v %d %s", what, err, r.StatusCode(), r.Body)
			}
		}
		// Nothing was made of a refused one.
		r, err := h.c.ListTokensWithResponse(ctx, nil)
		if err != nil || r.JSON200 == nil {
			t.Fatalf("the tokens: %v %d", err, r.StatusCode())
		}
		for _, tk := range r.JSON200.Items {
			if tk.Description == "x" {
				t.Errorf("a refused token is there: %+v", tk)
			}
		}
	})

	t.Run("a lead is refused what does not fit it", func(t *testing.T) {
		pr, err := h.c.CreateTokenWithResponse(ctx, nil, client.TokenCreate{Description: "plain", Role: client.Operator, Scope: client.ScopeClusters, ClusterIds: []string{cl.Id}, ExpiresAt: later(time.Hour)})
		if err != nil || pr.JSON201 == nil {
			t.Fatalf("a plain token: %v %d", err, pr.StatusCode())
		}
		plain := pr.JSON201
		for what, c := range map[string]struct {
			body   client.ClusterLeadReplace
			status int
			word   client.LeadConflict
		}{
			"an external writer without a token": {client.ClusterLeadReplace{By: client.LeadByExternal, Source: ptr("git: x")}, http.StatusUnprocessableEntity, ""},
			"the hub with a source":              {client.ClusterLeadReplace{By: client.LeadByHub, Source: ptr("git: x")}, http.StatusUnprocessableEntity, ""},
			"a token without the limit":          {external("git: x", plain.Id), http.StatusConflict, client.LeadConflictTokenNotFit},
			"no such token":                      {external("git: x", "tk-none"), http.StatusConflict, client.LeadConflictTokenNotFit},
		} {
			r, err := h.c.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(etag)}, c.body)
			if err != nil || r.StatusCode() != c.status {
				t.Errorf("%s: %v %d %s", what, err, r.StatusCode(), r.Body)
				continue
			}
			if c.word != "" && (r.ApplicationproblemJSON409 == nil || r.ApplicationproblemJSON409.Conflict == nil || *r.ApplicationproblemJSON409.Conflict != c.word) {
				t.Errorf("%s: %s", what, r.Body)
			}
		}
		r, _ := h.c.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: `"stale"`}, external("git: x", limited.Id))
		if r.StatusCode() != http.StatusPreconditionFailed {
			t.Errorf("a stale If-Match: %d %s", r.StatusCode(), r.Body)
		}
	})

	t.Run("a move to an external writer waits for its first equal version", func(t *testing.T) {
		r, err := h.c.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(etag)}, external("git: org/repo", limited.Id))
		if err != nil || r.JSON200 == nil {
			t.Fatalf("%v %d %s", err, r.StatusCode(), r.Body)
		}
		l := r.JSON200
		if l.By != client.LeadByExternal || l.State != client.LeadPending || *l.Source != "git: org/repo" || *l.WriterId != limited.Id || l.WriterLive == nil || !*l.WriterLive || l.ChangedBy == nil || l.ChangedAt == nil {
			t.Errorf("%+v", l)
		}
		again, _ := h.c.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: `"stale"`}, external("git: org/repo", limited.Id))
		if again.JSON200 == nil || again.JSON200.Etag != l.Etag {
			t.Errorf("the same lead again: %d %s", again.StatusCode(), again.Body)
		}
		etag = l.Etag
		// Pending, the hub still leads: its own writes go on.
		d, _ := h.c.GetClusterDescriptionWithResponse(ctx, cl.Id)
		if w, _ := h.c.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: quoted(d.JSON200.Etag)}, aDescription("2")); w.StatusCode() != http.StatusOK {
			t.Errorf("a write of the hub while the move is pending: %d %s", w.StatusCode(), w.Body)
		}
	})

	t.Run("a take without an offer is refused, after the etag is checked", func(t *testing.T) {
		body := external("git: org/repo", limited.Id)
		body.TakeOffer = ptr(true)
		if r, _ := h.c.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted("stale")}, body); r.StatusCode() != http.StatusPreconditionFailed {
			t.Errorf("a stale etag: %d %s", r.StatusCode(), r.Body)
		}
		r, _ := h.c.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(etag)}, body)
		if r.ApplicationproblemJSON409 == nil || r.ApplicationproblemJSON409.Conflict == nil || *r.ApplicationproblemJSON409.Conflict != client.LeadConflictNoOffer {
			t.Errorf("%d %s", r.StatusCode(), r.Body)
		}
	})

	t.Run("back to the hub, the writer's token goes", func(t *testing.T) {
		r, err := h.c.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(etag)}, client.ClusterLeadReplace{By: client.LeadByHub})
		if err != nil || r.JSON200 == nil || r.JSON200.By != client.LeadByHub || r.JSON200.State != client.LeadActive || r.JSON200.WriterId != nil {
			t.Fatalf("%v %d %s", err, r.StatusCode(), r.Body)
		}
		if tk, _ := h.c.GetTokenWithResponse(ctx, limited.Id); tk.StatusCode() != http.StatusNotFound {
			t.Errorf("the writer's token after the lead came back: %d", tk.StatusCode())
		}
	})

	t.Run("a change of the lead is an event on the live stream", func(t *testing.T) {
		evCl := attach(t, h, "led-event")
		if r, err := h.c.CreateClusterDescriptionWithResponse(ctx, evCl.Id, nil, aDescription("1")); err != nil || r.StatusCode() != http.StatusCreated {
			t.Fatalf("the description: %v %d", err, r.StatusCode())
		}
		tk := limitedToken(t, h.c, evCl.Id)
		live := openStream(t, h, nil)
		if r, _ := h.c.ReplaceClusterLeadWithResponse(ctx, evCl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted("hub")}, external("git: x", tk.Id)); r.JSON200 == nil {
			t.Fatalf("the move: %d %s", r.StatusCode(), r.Body)
		}
		// A cluster created after the move ends the read: every event before
		// it has arrived by then.
		end := createCluster(t, h, "led-event-end")
		events := readEvents(t, live, func(e sse) bool { return strings.Contains(e.data, `"id":"`+end.Id+`"`) })
		if !slices.ContainsFunc(events, func(e sse) bool {
			return strings.Contains(e.data, `"kind":"clusterLead"`) && strings.Contains(e.data, `"id":"`+evCl.Id+`"`)
		}) {
			t.Error("no event of the lead")
		}
	})

	t.Run("a cluster whose intent a description cannot say keeps the hub", func(t *testing.T) {
		bare := attach(t, h, "led-bare")
		tk := limitedToken(t, h.c, bare.Id)
		r, _ := h.c.ReplaceClusterLeadWithResponse(ctx, bare.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted("hub")}, external("git: x", tk.Id))
		if r.ApplicationproblemJSON409 == nil || r.ApplicationproblemJSON409.Conflict == nil || *r.ApplicationproblemJSON409.Conflict != client.LeadConflictNotDescribable {
			t.Errorf("%d %s", r.StatusCode(), r.Body)
		}
	})
}

// The writer's token moves the lead with its first version equal to the
// hub's, and then alone writes the description; the lead back to the hub
// takes the token away. Only the hub authenticates tokens.
func TestLeadMovesOnTheWritersFirstEqualVersion(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "lead-hub")
	user := h.hub.user(t, "lead-operator")
	bind(t, h, client.SubjectKindUser, user, client.Operator, cl.Id)
	person := as(t, h, h.hub.session(t, user))
	if r, err := person.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("1")); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("the description: %v %d %s", err, r.StatusCode(), r.Body)
	}
	tk := limitedToken(t, person, cl.Id)
	writerCred := &credential{bearer: tk.Secret}
	writer := as(t, h, writerCred)
	descEtag := func() string {
		d, _ := person.GetClusterDescriptionWithResponse(ctx, cl.Id)
		return quoted(d.JSON200.Etag)
	}
	leadNow := func() client.ClusterLead {
		r, _ := person.GetClusterLeadWithResponse(ctx, cl.Id)
		return *r.JSON200
	}

	t.Run("a token limited to the description does nothing else", func(t *testing.T) {
		for what, call := range map[string][3]string{
			"an apply":                {http.MethodPost, "/api/v1alpha1/clusters/" + cl.Id + "/apply-requests", `{"intentVersion":1}`},
			"the description deleted": {http.MethodDelete, "/api/v1alpha1/clusters/" + cl.Id + "/description", ""},
			"the lead moved":          {http.MethodPut, "/api/v1alpha1/clusters/" + cl.Id + "/lead", `{"by":"external","source":"x","writerId":"` + tk.Id + `"}`},
			"the intent written":      {http.MethodPost, "/api/v1alpha1/clusters/" + cl.Id + "/intent/layers", `{"target":{"kind":"role","role":"worker"},"patches":"machine: {}\n"}`},
		} {
			if got, body := status(t, h, writerCred, call[0], call[1], call[2], "If-Match", `"x"`); got != http.StatusForbidden {
				t.Errorf("%s with the limited token: %d %s", what, got, body)
			}
		}
		if got, _ := status(t, h, writerCred, http.MethodGet, "/api/v1alpha1/clusters/"+cl.Id+"/description", ""); got != http.StatusOK {
			t.Errorf("the description read with the limited token: %d", got)
		}
	})

	l := leadNow()
	if r, err := person.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(l.Etag)}, external("git: lab", tk.Id)); err != nil || r.JSON200 == nil {
		t.Fatalf("the move: %v %d %s", err, r.StatusCode(), r.Body)
	}

	t.Run("a version that differs keeps the hub leading and saves nothing", func(t *testing.T) {
		r, err := writer.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: descEtag()}, aDescription("2"))
		if err != nil || r.StatusCode() != http.StatusConflict || !strings.Contains(string(r.Body), "lead-not-equal") || !strings.Contains(string(r.Body), "the text differs") {
			t.Fatalf("%v %d %s", err, r.StatusCode(), r.Body)
		}
		if d, _ := person.GetClusterDescriptionWithResponse(ctx, cl.Id); d.JSON200.Version != 1 {
			t.Errorf("saved: version %d", d.JSON200.Version)
		}
		if got := leadNow(); got.State != client.LeadPending {
			t.Errorf("the lead after a version that differs: %+v", got)
		}
	})

	t.Run("its first equal version moves the lead", func(t *testing.T) {
		// A comment of the writer's own counts for nothing.
		w := aDescription("1")
		w.Files[0].Text = ptr("# kept in Git\n" + *w.Files[0].Text)
		r, err := writer.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: descEtag()}, w)
		if err != nil || r.JSON200 == nil {
			t.Fatalf("%v %d %s", err, r.StatusCode(), r.Body)
		}
		if got := leadNow(); got.By != client.LeadByExternal || got.State != client.LeadActive {
			t.Errorf("the lead after the equal version: %+v", got)
		}
	})

	t.Run("then only the writer's token writes the description", func(t *testing.T) {
		r, _ := person.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: descEtag()}, aDescription("3"))
		if r.StatusCode() != http.StatusConflict || !strings.Contains(string(r.Body), "led-elsewhere") || !strings.Contains(string(r.Body), "git: lab") {
			t.Errorf("a person's write: %d %s", r.StatusCode(), r.Body)
		}
		if del, _ := person.DeleteClusterDescriptionWithResponse(ctx, cl.Id, nil); del.StatusCode() != http.StatusConflict {
			t.Errorf("a person's delete: %d %s", del.StatusCode(), del.Body)
		}
		w, _ := writer.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: descEtag()}, aDescription("3"))
		if w.JSON200 == nil || w.JSON200.Version != 3 {
			t.Errorf("the writer's write: %d %s", w.StatusCode(), w.Body)
		}
	})

	t.Run("the lead back to the hub takes the writer's token away", func(t *testing.T) {
		l := leadNow()
		if r, _ := person.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(l.Etag)}, client.ClusterLeadReplace{By: client.LeadByHub}); r.JSON200 == nil {
			t.Fatalf("%d %s", r.StatusCode(), r.Body)
		}
		if got, _ := status(t, h, writerCred, http.MethodGet, "/api/v1alpha1/clusters/"+cl.Id+"/description", ""); got != http.StatusUnauthorized {
			t.Errorf("the writer's token after the lead came back: %d", got)
		}
		if r, _ := person.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: descEtag()}, aDescription("4")); r.JSON200 == nil {
			t.Errorf("a person's write after the lead came back: %d %s", r.StatusCode(), r.Body)
		}
	})
}

// A writer is bound only with a token its caller created for this cluster;
// on a cluster without a description the writer's first equal create,
// against the export, moves the lead, and a create that differs saves
// nothing.
func TestLeadBindsTheCallersTokenAndMovesOnACreate(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "lead-create")
	other := attach(t, h, "lead-other")
	if err := h.srv.Observe(cl.Id, observation(cl.Id, time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC))); err != nil {
		t.Fatal(err)
	}
	if r, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr("machine:\n  sysctls:\n    net.core.somaxconn: \"1\"\n")}); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("create intent: %v", err)
	}
	coverObserved(t, h, cl.Id)
	people := map[string]*client.ClientWithResponses{}
	for _, name := range []string{"lead-x", "lead-y"} {
		user := h.hub.user(t, name)
		bind(t, h, client.SubjectKindUser, user, client.Operator, cl.Id)
		bind(t, h, client.SubjectKindUser, user, client.Operator, other.Id)
		people[name] = as(t, h, h.hub.session(t, user))
	}
	x, y := people["lead-x"], people["lead-y"]
	ofX := limitedToken(t, x, cl.Id)
	ofOther := limitedToken(t, x, other.Id)
	move := func(c *client.ClientWithResponses, tokenID string) *client.ReplaceClusterLeadResponse {
		t.Helper()
		l, _ := c.GetClusterLeadWithResponse(ctx, cl.Id)
		r, err := c.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(l.JSON200.Etag)}, external("git: lab", tokenID))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	notFit := func(what string, r *client.ReplaceClusterLeadResponse) {
		t.Helper()
		if r.StatusCode() != http.StatusConflict || r.ApplicationproblemJSON409 == nil || r.ApplicationproblemJSON409.Conflict == nil || *r.ApplicationproblemJSON409.Conflict != client.LeadConflictTokenNotFit {
			t.Errorf("%s: %d %s", what, r.StatusCode(), r.Body)
		}
	}
	notFit("another person's token", move(y, ofX.Id))
	notFit("a token of another cluster", move(x, ofOther.Id))
	if r := move(x, ofX.Id); r.JSON200 == nil || r.JSON200.State != client.LeadPending {
		t.Fatalf("the move: %d %s", r.StatusCode(), r.Body)
	}

	ex, err := x.GetClusterDescriptionExportWithResponse(ctx, cl.Id)
	if err != nil || ex.JSON200 == nil {
		t.Fatalf("export: %v", err)
	}
	equal := client.ClusterDescriptionWrite{File: ex.JSON200.File}
	for _, f := range ex.JSON200.Files {
		equal.Files = append(equal.Files, client.DescriptionFile{Path: f.Path, Text: f.Text})
	}
	differs := equal
	differs.Files = append([]client.DescriptionFile(nil), equal.Files...)
	for i, f := range differs.Files {
		if strings.Contains(*f.Text, "somaxconn") {
			differs.Files[i].Text = ptr(strings.ReplaceAll(*f.Text, `"1"`, `"9"`))
		}
	}
	writer := as(t, h, &credential{bearer: ofX.Secret})
	if r, _ := writer.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, differs); r.StatusCode() != http.StatusConflict || !strings.Contains(string(r.Body), "lead-not-equal") {
		t.Fatalf("a create that differs: %d %s", r.StatusCode(), r.Body)
	}
	if d, _ := x.GetClusterDescriptionWithResponse(ctx, cl.Id); d.StatusCode() != http.StatusNotFound {
		t.Errorf("a create that differs was saved: %d", d.StatusCode())
	}
	if r, _ := writer.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, equal); r.StatusCode() != http.StatusCreated {
		t.Fatalf("the equal create: %d %s", r.StatusCode(), r.Body)
	}
	if l, _ := x.GetClusterLeadWithResponse(ctx, cl.Id); l.JSON200.State != client.LeadActive {
		t.Errorf("the lead after the equal create: %+v", l.JSON200)
	}
	if r, _ := y.DeleteClusterDescriptionWithResponse(ctx, cl.Id, nil); r.StatusCode() != http.StatusConflict {
		t.Errorf("another person's delete: %d", r.StatusCode())
	}
}

// A pending writer's version that differs is kept as an offer (the layer
// to all is a layer per role, so one changed text is two differences): an operator
// reads its differences, a viewer only how many; a person takes exactly the
// offer read (its etag), and the writer's next version that compares as it
// did moves the lead. A new label for an active writer keeps it active.
func TestLeadTakesTheOfferThatWasSeen(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "lead-take")
	user := h.hub.user(t, "take-operator")
	bind(t, h, client.SubjectKindUser, user, client.Operator, cl.Id)
	person := as(t, h, h.hub.session(t, user))
	viewerID := h.hub.user(t, "take-viewer")
	bind(t, h, client.SubjectKindUser, viewerID, client.Viewer, cl.Id)
	viewer := as(t, h, h.hub.session(t, viewerID))
	if r, err := person.CreateClusterDescriptionWithResponse(ctx, cl.Id, nil, aDescription("1")); err != nil || r.StatusCode() != http.StatusCreated {
		t.Fatalf("the description: %v %d %s", err, r.StatusCode(), r.Body)
	}
	tk := limitedToken(t, person, cl.Id)
	writer := as(t, h, &credential{bearer: tk.Secret})
	leadNow := func(c *client.ClientWithResponses) client.ClusterLead {
		t.Helper()
		r, _ := c.GetClusterLeadWithResponse(ctx, cl.Id)
		return *r.JSON200
	}
	push := func(value string) *client.ReplaceClusterDescriptionResponse {
		t.Helper()
		d, _ := person.GetClusterDescriptionWithResponse(ctx, cl.Id)
		r, err := writer.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: quoted(d.JSON200.Etag)}, aDescription(value))
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	take := func(etag, source string) *client.ReplaceClusterLeadResponse {
		t.Helper()
		body := external(source, tk.Id)
		body.TakeOffer = ptr(true)
		r, err := person.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(etag)}, body)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	noOffer := func(what string, r *client.ReplaceClusterLeadResponse) {
		t.Helper()
		if r.StatusCode() != http.StatusConflict || r.ApplicationproblemJSON409 == nil || r.ApplicationproblemJSON409.Conflict == nil || *r.ApplicationproblemJSON409.Conflict != client.LeadConflictNoOffer {
			t.Errorf("%s: %d %s", what, r.StatusCode(), r.Body)
		}
	}
	l := leadNow(person)
	if r, _ := person.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(l.Etag)}, external("git: lab", tk.Id)); r.JSON200 == nil {
		t.Fatalf("the move: %d %s", r.StatusCode(), r.Body)
	}
	before := leadNow(person)
	noOffer("a take before any offer", take(before.Etag, "git: lab"))

	if r := push("2"); r.StatusCode() != http.StatusConflict {
		t.Fatalf("a version that differs: %d %s", r.StatusCode(), r.Body)
	}
	seen := leadNow(person)
	if o := seen.Offer; o == nil || o.Count != 2 || len(o.Differences) != 2 || !strings.Contains(o.Differences[0], "the text differs") || o.Taken || seen.Etag == before.Etag {
		t.Fatalf("the offer: %+v %+v", seen, seen.Offer)
	}
	if o := leadNow(viewer).Offer; o == nil || o.Count != 2 || len(o.Differences) != 0 {
		t.Errorf("a viewer's offer: %+v", o)
	}
	if r := take(before.Etag, "git: lab"); r.StatusCode() != http.StatusPreconditionFailed {
		t.Errorf("a take with the etag from before the offer: %d %s", r.StatusCode(), r.Body)
	}
	noOffer("a take with another source", take(seen.Etag, "git: other"))
	// The same version again keeps the offer, its etag and so its take.
	if r := push("2"); r.StatusCode() != http.StatusConflict {
		t.Fatalf("the same version again: %d %s", r.StatusCode(), r.Body)
	}
	if again := leadNow(person); again.Etag != seen.Etag {
		t.Errorf("the same version again changed the etag: %s, was %s", again.Etag, seen.Etag)
	}
	star := external("git: lab", tk.Id)
	star.TakeOffer = ptr(true)
	if r, _ := person.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: "*"}, star); r.StatusCode() != http.StatusPreconditionFailed {
		t.Errorf("a take with If-Match *: %d %s", r.StatusCode(), r.Body)
	}
	if r := take(seen.Etag, "git: lab"); r.JSON200 == nil || r.JSON200.Offer == nil || !r.JSON200.Offer.Taken || r.JSON200.State != client.LeadPending {
		t.Fatalf("the take: %d %s", r.StatusCode(), r.Body)
	}

	// Another version than the one taken is refused, and is the new offer;
	// the version taken before is then refused too.
	if r := push("3"); r.StatusCode() != http.StatusConflict {
		t.Fatalf("another version after the take: %d %s", r.StatusCode(), r.Body)
	}
	if o := leadNow(person).Offer; o == nil || o.Taken {
		t.Fatalf("the new offer: %+v", o)
	}
	for i := range 2 {
		if r := push("2"); r.StatusCode() != http.StatusConflict {
			t.Fatalf("the version taken before the new offer, push %d: %d %s", i+1, r.StatusCode(), r.Body)
		}
		if o := leadNow(person).Offer; o == nil || o.Taken {
			t.Fatalf("the offer of the version taken before, push %d: %+v", i+1, o)
		}
	}

	// A change of the hub's side since the offer voids it: a take is
	// refused, and a take made before the change does not move the lead.
	if r := take(leadNow(person).Etag, "git: lab"); r.JSON200 == nil {
		t.Fatalf("the take of 2: %d %s", r.StatusCode(), r.Body)
	}
	d, _ := person.GetClusterDescriptionWithResponse(ctx, cl.Id)
	if r, _ := person.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: quoted(d.JSON200.Etag)}, aDescription("9")); r.JSON200 == nil {
		t.Fatalf("a person's write while pending: %d %s", r.StatusCode(), r.Body)
	}
	for i := range 2 {
		if r := push("2"); r.StatusCode() != http.StatusConflict {
			t.Fatalf("the version taken against the old side, push %d: %d %s", i+1, r.StatusCode(), r.Body)
		}
		if o := leadNow(person).Offer; o == nil || o.Taken {
			t.Fatalf("the offer against the new side, push %d: %+v", i+1, o)
		}
	}
	if r := push("4"); r.StatusCode() != http.StatusConflict {
		t.Fatalf("a version that differs: %d %s", r.StatusCode(), r.Body)
	}
	stale := leadNow(person)
	d, _ = person.GetClusterDescriptionWithResponse(ctx, cl.Id)
	if r, _ := person.ReplaceClusterDescriptionWithResponse(ctx, cl.Id, &client.ReplaceClusterDescriptionParams{IfMatch: quoted(d.JSON200.Etag)}, aDescription("8")); r.JSON200 == nil {
		t.Fatalf("a second write while pending: %d %s", r.StatusCode(), r.Body)
	}
	noOffer("a take after the hub's side changed", take(stale.Etag, "git: lab"))

	// The offer of now is taken, and its version moves the lead.
	if r := push("4"); r.StatusCode() != http.StatusConflict {
		t.Fatalf("4 again: %d %s", r.StatusCode(), r.Body)
	}
	if r := take(leadNow(person).Etag, "git: lab"); r.JSON200 == nil {
		t.Fatalf("the take of 4: %d %s", r.StatusCode(), r.Body)
	}
	r := push("4")
	if r.JSON200 == nil || r.JSON200.Version != 4 {
		t.Fatalf("the version taken: %d %s", r.StatusCode(), r.Body)
	}
	active := leadNow(person)
	if active.State != client.LeadActive || active.Offer != nil {
		t.Fatalf("the lead after the version taken: %+v", active)
	}
	noOffer("a take of an active lead", take(active.Etag, "git: lab"))

	relabelled, _ := person.ReplaceClusterLeadWithResponse(ctx, cl.Id, &client.ReplaceClusterLeadParams{IfMatch: quoted(active.Etag)}, external("git: renamed", tk.Id))
	if relabelled.JSON200 == nil || relabelled.JSON200.State != client.LeadActive || *relabelled.JSON200.Source != "git: renamed" {
		t.Errorf("a new label: %d %s", relabelled.StatusCode(), relabelled.Body)
	}
}
