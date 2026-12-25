package conformance_test

import (
	"bufio"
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

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// These tests run against the hub only: they are about who may do what,
// which the in-memory implementation does not decide.

// as returns a client of the API that presents cred and validates every
// response against the contract.
func as(t *testing.T, h *harness, cred *credential) *client.ClientWithResponses {
	t.Helper()
	d := &contractDoer{t: t, router: h.router, http: h.hub.client(t, cred), seen: map[string]bool{}, seenAfter: map[string]bool{}}
	c, err := client.NewClientWithResponses(h.base, client.WithHTTPClient(d))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// bind grants a role to a user or a group, through the API as the admin.
func bind(t *testing.T, h *harness, kind client.SubjectKind, subject string, role client.Role, clusterIDs ...string) client.RoleBinding {
	t.Helper()
	scope := client.ScopeFleet
	if len(clusterIDs) > 0 {
		scope = client.ScopeClusters
	} else {
		clusterIDs = []string{}
	}
	resp, err := h.c.CreateRoleBindingWithResponse(context.Background(), nil, client.RoleBindingCreate{
		Subject: client.Subject{Kind: kind, Id: subject}, Role: role, Scope: scope, ClusterIds: clusterIDs})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "role binding", resp.StatusCode(), http.StatusCreated, resp.Body)
	return *resp.JSON201
}

// issue creates a token as the person of cred and returns it.
func issue(t *testing.T, h *harness, cred *credential, role client.Role, clusterIDs ...string) *client.TokenIssued {
	t.Helper()
	scope := client.ScopeFleet
	if len(clusterIDs) > 0 {
		scope = client.ScopeClusters
	} else {
		clusterIDs = []string{}
	}
	resp, err := as(t, h, cred).CreateTokenWithResponse(context.Background(), nil, client.TokenCreate{
		Description: "test", Role: role, Scope: scope, ClusterIds: clusterIDs, ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "token", resp.StatusCode(), http.StatusCreated, resp.Body)
	return resp.JSON201
}

// status sends one request with a credential and returns the status and the
// body.
func status(t *testing.T, h *harness, cred *credential, method, path, body string, header ...string) (int, string) {
	t.Helper()
	// A call that is let through may be the event stream, which never
	// ends: the status is all that is waited for.
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var rd io.Reader
	if body != "" {
		rd = strings.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	c := h.hub.client(t, cred)
	// A redirect, such as that of sign-out, is the answer.
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		return resp.StatusCode, ""
	}
	raw, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(raw)
}

// need is what an operation needs, written down here from the contract's
// description of the roles and not taken from the hub's own table: "viewer
// reads, operator also attaches, detaches and refreshes, admin also manages
// access".
type need struct {
	role int    // 1 viewer, 2 operator, 3 admin
	on   string // "cluster": on the cluster in the path; "fleet"; "any": on at least one cluster
	// person: only a signed-in person, not a token.
	person bool
}

var needs = map[string]need{
	"listClusters":   {1, "any", false},
	"createCluster":  {2, "fleet", false},
	"getCluster":     {1, "cluster", false},
	"replaceCluster": {2, "cluster", false},
	"deleteCluster":  {2, "cluster", false},
	"refreshCluster": {2, "cluster", false},

	"createJoinToken": {2, "cluster", false},
	"listJoinTokens":  {1, "cluster", false},
	"getJoinToken":    {1, "cluster", false},
	"deleteJoinToken": {2, "cluster", false},

	"createAttachLink": {2, "cluster", false},
	"listAttachLinks":  {1, "cluster", false},
	"getAttachLink":    {1, "cluster", false},
	"deleteAttachLink": {2, "cluster", false},

	"getTalosAccessPatches": {1, "any", false},
	"getAgentImages":        {1, "any", false},
	"getLinkCA":             {1, "any", false},
	"getHub":                {1, "any", false},
	"getTalosLineFields":    {1, "any", false},

	"getClusterHealth":     {1, "cluster", false},
	"getClusterComponents": {1, "cluster", false},
	"listClusterAccess":    {1, "cluster", false},
	"getClusterSettings":   {1, "cluster", false},
	"listClusterMachines":  {1, "cluster", false},

	// The description: like the intent.
	"checkClusterDescription":     {1, "cluster", false},
	"createClusterDescription":    {2, "cluster", false},
	"getClusterDescription":       {1, "cluster", false},
	"getClusterDescriptionExport": {1, "cluster", false},
	"getClusterLead":              {1, "cluster", false},
	"replaceClusterDescription":   {2, "cluster", false},
	"deleteClusterDescription":    {2, "cluster", false},
	"replaceClusterLead":          {2, "cluster", true},

	// The intent: viewers read it, operators write it, like the cluster.
	"createClusterIntent":    {2, "cluster", false},
	"getClusterIntent":       {1, "cluster", false},
	"replaceClusterIntent":   {2, "cluster", false},
	"editClusterIntent":      {2, "cluster", false},
	"deleteClusterIntent":    {2, "cluster", false},
	"listIntentPaths":        {1, "cluster", false},
	"listIntentReports":      {1, "cluster", false},
	"getMachineIntentReport": {1, "any", false},
	// Its kept versions are read like the intent.
	"listClusterIntentVersions": {1, "cluster", false},
	// The history is read like the cluster.
	"listClusterHistory": {1, "cluster", false},
	// The intent's layers, like the intent.
	"listIntentLayers":        {1, "cluster", false},
	"createIntentLayer":       {2, "cluster", false},
	"getIntentLayer":          {1, "cluster", false},
	"replaceIntentLayer":      {2, "cluster", false},
	"editIntentLayer":         {2, "cluster", false},
	"deleteIntentLayer":       {2, "cluster", false},
	"getClusterIntentVersion": {1, "cluster", false},

	// A validation of a text stores nothing: read like the intent.
	"validateIntentText": {1, "cluster", false},
	"formatIntentText":   {1, "cluster", false},
	// An import proposal holds values in clear: read like the text.
	"renderClusterIntent": {2, "cluster", false},
	// The revert of an apply makes a version: like a save.
	"revertClusterIntent": {2, "cluster", false},

	// Apply requests: viewers read them, operators make and cancel them.
	"createApplyRequest": {2, "cluster", false},
	"listApplyRequests":  {1, "cluster", false},
	"getApplyRequest":    {1, "cluster", false},
	"cancelApplyRequest": {2, "cluster", false},
	// The fleet's requests: a viewer of any cluster, who sees those of the
	// clusters it may read.
	"listFleetApplyRequests":   {1, "any", false},
	"listFleetUpgradeRequests": {1, "any", false},

	// Agent updates: viewers read them, operators ask for them, like an
	// apply request. Cluster a's agent observes: let through, a create
	// answers 409.
	"createAgentUpdate": {2, "cluster", false},
	"listAgentUpdates":  {1, "cluster", false},
	"getAgentUpdate":    {1, "cluster", false},

	// Config imports: operators only, as the proposal holds the cluster's
	// configuration in clear. Cluster a's agent never said it reads
	// imports: let through, a create makes one that failed at once.
	"createConfigImport":         {2, "cluster", false},
	"listConfigImports":          {2, "cluster", false},
	"getConfigImport":            {2, "cluster", false},
	"deleteConfigImport":         {2, "cluster", false},
	"getConfigImportProposal":    {2, "cluster", false},
	"getConfigImportDescription": {2, "cluster", false},
	"saveConfigImport":           {2, "cluster", false},
	"planConfigImportResolution": {2, "cluster", false},
	"resolveConfigImport":        {2, "cluster", false},

	// Upgrade requests: viewers read them, operators make, cancel and
	// resume them, like an apply request. Cluster a's agent observes: let
	// through, a create answers 409, a cancel or resume of no request 404.
	"createUpgradeRequest":           {2, "cluster", false},
	"listUpgradeRequests":            {1, "cluster", false},
	"getUpgradeTargets":              {1, "cluster", false},
	"createUpgradeCheck":             {2, "cluster", false},
	"listUpgradeChecks":              {1, "cluster", false},
	"getUpgradeCheck":                {1, "cluster", false},
	"deleteUpgradeCheck":             {2, "cluster", false},
	"getUpgradeRequest":              {1, "cluster", false},
	"cancelUpgradeRequest":           {2, "cluster", false},
	"resumeUpgradeRequest":           {2, "cluster", false},
	"deleteHeldPods":                 {2, "cluster", false},
	"pauseUpgradeRequest":            {2, "cluster", false},
	"runUpgradeRequestWithoutPauses": {2, "cluster", false},

	"listMachines":   {1, "any", false},
	"getMachine":     {1, "any", false},
	"listChanges":    {1, "any", false},
	"getChange":      {1, "any", false},
	"listOperations": {1, "any", false},
	"getOperation":   {1, "any", false},
	"streamEvents":   {1, "any", false},
	// The bell: what the caller may read, and the caller's own mark.
	"listNotifications":           {1, "any", false},
	"getNotificationReadMark":     {1, "any", false},
	"replaceNotificationReadMark": {1, "any", false},

	"createUser": {3, "fleet", false}, "listUsers": {3, "fleet", false}, "getUser": {3, "fleet", false},
	"listGroups":  {3, "fleet", false},
	"replaceUser": {3, "fleet", false}, "deleteUser": {3, "fleet", false},
	"createRoleBinding": {3, "fleet", false}, "listRoleBindings": {3, "fleet", false}, "getRoleBinding": {3, "fleet", false},
	"replaceRoleBinding": {3, "fleet", false}, "deleteRoleBinding": {3, "fleet", false},
	"listAuditEvents": {3, "fleet", false}, "getAuditEvent": {3, "fleet", false},

	"createToken": {1, "any", true},
	"listTokens":  {1, "any", false},
	"getToken":    {1, "any", false},
	"deleteToken": {1, "any", false},

	// Who am I needs no role: anyone whose credential is accepted asks it.
	"getMe": {0, "any", false},
}

// TestPermissions calls every operation of the contract as every kind of
// caller and checks that exactly the calls the roles allow are let through.
// A call that is let through is one whose answer is neither 401 nor 403; a
// call that is not gets 403 with one fixed detail and changes nothing.
func TestPermissions(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)

	a := attach(t, h, "perm-a")
	b := attach(t, h, "perm-b")
	booted := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	for _, cl := range []client.Cluster{a, b} {
		if err := h.srv.Observe(cl.Id, observation(cl.Id, booted)); err != nil {
			t.Fatal(err)
		}
	}
	jt, err := h.c.CreateJoinTokenWithResponse(ctx, a.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	al, err := h.c.CreateAttachLinkWithResponse(ctx, a.Id, nil, client.AttachLinkCreate{})
	if err != nil {
		t.Fatal(err)
	}
	refresh, err := h.c.RefreshClusterWithResponse(ctx, a.Id, nil)
	if err != nil {
		t.Fatal(err)
	}
	op := waitOperation(t, h, *refresh.JSON202)
	machines, _ := h.c.ListClusterMachinesWithResponse(ctx, a.Id, nil)
	changes, _ := h.c.ListChangesWithResponse(ctx, &client.ListChangesParams{ClusterId: &[]string{a.Id}})
	target := createUser(t, h, "perm-target")
	targetBinding := bind(t, h, client.SubjectKindGroup, "perm-unused-group", client.Viewer)
	audit := auditLog(t, h)

	// The callers. Each has a role on cluster a and on a cluster of its own
	// that it may lose (the one it is asked to delete), or on the fleet, or
	// on cluster b and a cluster of its own and not on cluster a: every
	// call about cluster a must refuse that last kind, whatever role it
	// holds elsewhere.
	type caller struct {
		name    string
		onA     int // role on cluster a
		fleet   int // role on the whole fleet
		onB     int // role on cluster b (and its own cluster, for a person), not on a
		person  bool
		cred    *credential
		ownedID string // the cluster of its own
		tokenID string // a token it may read: its creator's
	}
	roleName := map[int]client.Role{1: client.Viewer, 2: client.Operator, 3: client.Admin}
	var callers []*caller
	person := func(name string, onA, fleet int, viaGroup bool) *caller {
		c := &caller{name: name, onA: onA, fleet: fleet, person: true}
		c.ownedID = createCluster(t, h, "perm-own-"+name).Id
		groups := []string{}
		if viaGroup {
			groups = []string{"group-of-" + name}
		}
		id := h.hub.user(t, "perm-"+name, groups...)
		kind, subject := client.SubjectKindUser, id
		if viaGroup {
			kind, subject = client.SubjectKindGroup, groups[0]
		}
		if onA > 0 {
			bind(t, h, kind, subject, roleName[onA], a.Id, c.ownedID)
		}
		if fleet > 0 {
			bind(t, h, kind, subject, roleName[fleet])
		}
		c.cred = h.hub.session(t, id)
		callers = append(callers, c)
		return c
	}
	person("nobody", 0, 0, false)
	person("viewer-a", 1, 0, false)
	operatorA := person("operator-a", 2, 0, false)
	// No "admin-a": a binding of admin on chosen clusters is refused
	// (TestAdminIsGrantedOnTheFleetOnly).
	person("viewer-fleet", 0, 1, false)
	person("operator-fleet", 0, 2, false)
	adminFleet := person("admin-fleet", 0, 3, false)
	person("viewer-a-by-group", 1, 0, true)
	person("operator-fleet-by-group", 0, 2, true)
	// Callers whose grants name other clusters than a.
	elsewhere := func(name string, onB int, viaGroup bool) *caller {
		c := &caller{name: name, onB: onB, person: true}
		c.ownedID = createCluster(t, h, "perm-own-"+name).Id
		groups := []string{}
		if viaGroup {
			groups = []string{"group-of-" + name}
		}
		id := h.hub.user(t, "perm-"+name, groups...)
		kind, subject := client.SubjectKindUser, id
		if viaGroup {
			kind, subject = client.SubjectKindGroup, groups[0]
		}
		bind(t, h, kind, subject, roleName[onB], b.Id, c.ownedID)
		c.cred = h.hub.session(t, id)
		callers = append(callers, c)
		return c
	}
	elsewhere("viewer-b", 1, false)
	operatorB := elsewhere("operator-b", 2, false)
	elsewhere("operator-b-by-group", 2, true)
	// A token of each role, made by a person who holds at least that role.
	opTokenIssued := issue(t, h, operatorA.cred, client.Operator, a.Id, operatorA.ownedID)
	callers = append(callers, &caller{name: "token-operator-a", onA: 2, cred: &credential{bearer: opTokenIssued.Secret}, ownedID: operatorA.ownedID, tokenID: opTokenIssued.Id})
	viewTokenIssued := issue(t, h, operatorA.cred, client.Viewer, a.Id)
	callers = append(callers, &caller{name: "token-viewer-a", onA: 1, cred: &credential{bearer: viewTokenIssued.Secret}, ownedID: operatorA.ownedID, tokenID: viewTokenIssued.Id})
	adminTokenIssued := issue(t, h, adminFleet.cred, client.Admin)
	callers = append(callers, &caller{name: "token-admin-fleet", fleet: 3, cred: &credential{bearer: adminTokenIssued.Secret}, ownedID: adminFleet.ownedID, tokenID: adminTokenIssued.Id})
	opBTokenIssued := issue(t, h, operatorB.cred, client.Operator, b.Id)
	callers = append(callers, &caller{name: "token-operator-b", onB: 2, cred: &credential{bearer: opBTokenIssued.Secret}, tokenID: opBTokenIssued.Id})

	if got, want := len(needs), len(h.operations())-len(noCredential); got != want {
		t.Fatalf("this test knows what %d operations need, the contract has %d", got, want)
	}

	// How each operation is called so that, when it is let through, it does
	// as little as possible: a replace with a stale If-Match answers 412, a
	// delete of something that is not there answers 404.
	bodies := map[string]string{
		"createCluster":  `{"name":"perm-made-by-%CALLER%"}`,
		"replaceCluster": `{"name":"perm-renamed-by-%CALLER%"}`,
		// A mark of 0 moves no mark: the call changes nothing.
		"replaceNotificationReadMark": `{"readThrough":0}`,
		"createJoinToken":             `{"expiresAt":"%LATER%"}`,
		"createAttachLink":            `{"expiresInSeconds":900}`,
		"createUser":                  `{"issuer":"https://issuer.example","subject":"made-by-%CALLER%","disabled":false}`,
		"replaceUser":                 `{"disabled":true}`,
		"createRoleBinding":           `{"subject":{"kind":"group","id":"perm-unused-group-2"},"role":"viewer","scope":"fleet","clusterIds":[]}`,
		"replaceRoleBinding":          `{"role":"operator","scope":"fleet","clusterIds":[]}`,
		"createToken":                 `{"description":"by %CALLER%","role":"viewer","scope":"clusters","clusterIds":["%HELD%"],"expiresAt":"%LATER%"}`,
		// The first caller let through saves cluster a's description;
		// the next get 409, a replace with a stale If-Match 412.
		"createClusterDescription":  permDescription("perm.by"),
		"checkClusterDescription":   permDescription("perm.checked"),
		"replaceClusterDescription": permDescription("perm.replaced"),
		// The hub leads cluster a: the same lead again changes nothing.
		"replaceClusterLead": `{"by":"hub"}`,
		// The first caller let through declares cluster a's intent; the
		// next get 409, a replace with a stale If-Match 412.
		"createClusterIntent":  `{"patches":"machine:\n  sysctls:\n    perm.by: \"%CALLER%\"\n"}`,
		"replaceClusterIntent": `{"patches":"machine:\n  sysctls:\n    perm.replaced: \"%CALLER%\"\n"}`,
		// Each caller let through adds a layer to cluster a's intent; a
		// replace of a layer that is not there answers 404.
		"createIntentLayer":  `{"target":{"kind":"role","role":"worker"},"patches":"machine:\n  sysctls:\n    perm.layer: \"%CALLER%\"\n"}`,
		"replaceIntentLayer": `{"target":{"kind":"role","role":"worker"},"patches":"machine:\n  sysctls:\n    perm.layer: \"%CALLER%\"\n"}`,
		// A structured edit with a stale If-Match answers 412 (or 404: no
		// layer of that id).
		"editClusterIntent": `{"edits":[{"document":"v1alpha1","path":"machine.sysctls{=perm.edited}","value":"%CALLER%","type":"string"}]}`,
		"editIntentLayer":   `{"edits":[{"document":"v1alpha1","path":"machine.sysctls{=perm.edited}","value":"%CALLER%","type":"string"}]}`,
		// Cluster a takes no apply request: let through, it answers 409.
		"createApplyRequest": `{"intentVersion":1}`,
		// Cluster a takes no upgrade request either: let through, 409.
		"createUpgradeRequest": `{"kind":"talos","toVersion":"v1.14.7"}`,
		"createUpgradeCheck":   `{"kind":"talos","toVersion":"v1.14.7"}`,
		"deleteHeldPods":       `{"pods":[{"namespace":"default","pod":"web-0","podUid":"00000000-0000-4000-8000-000000000001"}]}`,
		// No import of that id: let through, 404.
		"saveConfigImport":           `{}`,
		"createConfigImport":         `{}`,
		"planConfigImportResolution": `{"intentVersion":1,"addMachines":["mc-none"]}`,
		"resolveConfigImport":        `{"intentVersion":1,"addMachines":["mc-none"]}`,

		// A validation stores nothing; the line is named, as cluster a has
		// no machines.
		"validateIntentText": `{"patches":"machine:\n  sysctls:\n    perm.validated: \"%CALLER%\"\n","talosLines":["1.13"]}`,
		"formatIntentText":   `{"patches":"machine:\n    sysctls:\n        perm.formatted: '%CALLER%'\n","action":"layout"}`,
		// A revert with a stale If-Match answers 412 (or 404: no request).
		"revertClusterIntent": `{"applyRequestId":"apl-none","dryRun":true}`,
	}
	type call struct{ operationID, method, template string }
	var calls []call
	for template, item := range h.doc.Paths.Map() {
		for method, o := range item.Operations() {
			// An operation without a credential has no caller to tell
			// apart: testLoginExchange checks it.
			if takesNoCredential(o) {
				continue
			}
			calls = append(calls, call{o.OperationID, method, template})
		}
	}
	sort.Slice(calls, func(i, j int) bool { return calls[i].operationID < calls[j].operationID })

	// What a refused call must leave as it was: the ids and version tags of
	// everything a call of this test could make, change or delete. The time a
	// token was last used and the state of a running operation change by
	// themselves and are left out.
	admin := h.hub.session(t, h.userID)
	snapshot := func() string {
		var out []string
		for _, path := range []string{"/clusters", "/users", "/role-bindings", "/tokens", "/operations", "/clusters/" + a.Id + "/join-tokens", "/clusters/" + a.Id + "/attach-links", "/clusters/" + a.Id + "/intent/layers"} {
			_, body := status(t, h, admin, http.MethodGet, "/api/v1alpha1"+path+"?pageSize=200", "")
			var page struct {
				Items []struct {
					Id, Etag, Name string
					Disabled       bool
				}
			}
			if err := json.Unmarshal([]byte(body), &page); err != nil {
				t.Fatalf("%s: %v: %s", path, err, body)
			}
			out = append(out, fmt.Sprintf("%s %+v", path, page.Items))
		}
		_, intent := status(t, h, admin, http.MethodGet, "/api/v1alpha1/clusters/"+a.Id+"/intent", "")
		out = append(out, "intent "+intent)
		return strings.Join(out, "\n")
	}

	for _, c := range callers {
		t.Run(c.name, func(t *testing.T) {
			ids := map[string]string{
				"clusters": a.Id, "join-tokens": jt.JSON201.Id, "attach-links": al.JSON201.Id, "machines": machines.JSON200.Items[0].Id, "changes": changes.JSON200.Items[0].Id,
				"users": target.Id, "role-bindings": targetBinding.Id, "tokens": c.tokenID, "audit-events": audit[0].Id, "operations": op.Id,
				"apply-requests": "ar-none", "versions": "1", "layers": "ly-none", "agent-updates": "au-none", "config-imports": "ci-none",
				"upgrade-requests": "up-none", "upgrade-checks": "uc-none", "talos-lines": "1.14",
			}
			if c.tokenID == "" {
				ids["tokens"] = "tk-none"
			}
			// A token is asked for on a cluster the caller holds: a, or b
			// for a caller whose grants do not name a.
			held := a.Id
			if c.onB > 0 {
				held = b.Id
			}
			fill := strings.NewReplacer("%LATER%", later(time.Hour).Format(time.RFC3339), "%CALLER%", c.name, "%HELD%", held)
			for _, call := range calls {
				n, ok := needs[call.operationID]
				if !ok {
					t.Errorf("%s: this test does not know what the operation needs", call.operationID)
					continue
				}
				// The cluster the call names is a, except for the two
				// deletes, made on the caller's own cluster. A caller whose
				// grants do not name a is asked to delete cluster a and its
				// intent instead, which it must not, as with every other
				// call about a.
				isDelete := call.operationID == "deleteCluster" || call.operationID == "deleteClusterIntent"
				onOwn := isDelete && c.onB == 0
				has := map[string]int{"cluster": max(c.onA, c.fleet), "fleet": c.fleet, "any": max(c.onA, c.fleet, c.onB)}[n.on]
				allowed := has >= n.role && (!n.person || c.person)

				callIDs := ids
				var header []string
				switch {
				case onOwn:
					// Its own cluster, which has no intent: let
					// through, deleting the intent answers 404.
					callIDs = map[string]string{"clusters": c.ownedID}
				case call.method == http.MethodDelete:
					// Something that is not there, in a place the caller
					// is or is not allowed: let through, it answers 404.
					callIDs = map[string]string{"clusters": a.Id, "join-tokens": "jt-none", "attach-links": "al-none", "users": "us-none", "role-bindings": "rb-none", "tokens": "tk-none", "layers": "ly-none", "config-imports": "ci-none", "upgrade-checks": "uc-none"}
				case call.method == http.MethodPut || call.operationID == "revertClusterIntent" || call.operationID == "editClusterIntent" || call.operationID == "editIntentLayer":
					header = []string{"If-Match", `"stale"`}
				}
				parts := strings.Split(call.template, "/")
				for i, p := range parts {
					if strings.HasPrefix(p, "{") {
						parts[i] = callIDs[parts[i-1]]
					}
				}
				var before string
				if !allowed {
					before = snapshot()
				}
				got, body := status(t, h, c.cred, call.method, strings.Join(parts, "/"), fill.Replace(bodies[call.operationID]), header...)
				switch {
				case allowed && (got == http.StatusForbidden || got == http.StatusUnauthorized):
					t.Errorf("%s is refused (%d), and the roles allow it: %s", call.operationID, got, body)
				case allowed && got >= 500:
					t.Errorf("%s: %d %s", call.operationID, got, body)
				case !allowed && got != http.StatusForbidden:
					t.Errorf("%s answers %d, and the roles do not allow it: %s", call.operationID, got, body)
				case !allowed:
					var p client.Problem
					if err := json.Unmarshal([]byte(body), &p); err != nil || p.Detail == nil || !slices.Contains([]string{
						"your role or token doesn't allow this", "only a signed-in person can create a token"}, *p.Detail) {
						t.Errorf("%s: the 403 says more than that the call is not allowed: %s", call.operationID, body)
					}
					if after := snapshot(); after != before {
						t.Errorf("%s was refused and still changed something:\n was %s\n now %s", call.operationID, before, after)
					}
				}
			}
		})
	}
}

// TestScopedCallerSeesOnlyItsClusters: a caller whose grant names one cluster
// is shown that cluster and nothing of another, in lists, in reads by id and
// on the event stream.
func TestScopedCallerSeesOnlyItsClusters(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	mine, other := attach(t, h, "scope-mine"), attach(t, h, "scope-other")
	booted := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	for _, cl := range []client.Cluster{mine, other} {
		if err := h.srv.Observe(cl.Id, observation(cl.Id, booted)); err != nil {
			t.Fatal(err)
		}
		if r, err := h.c.RefreshClusterWithResponse(ctx, cl.Id, nil); err != nil || r.JSON202 == nil {
			t.Fatal(err)
		} else {
			waitOperation(t, h, *r.JSON202)
		}
	}
	user := h.hub.user(t, "scoped")
	bind(t, h, client.SubjectKindUser, user, client.Viewer, mine.Id)
	cred := h.hub.session(t, user)
	c := as(t, h, cred)

	clusters, err := c.ListClustersWithResponse(ctx, nil)
	if err != nil || clusters.JSON200 == nil {
		t.Fatalf("clusters: %v", err)
	}
	if len(clusters.JSON200.Items) != 1 || clusters.JSON200.Items[0].Id != mine.Id {
		t.Errorf("clusters shown: %s", clusters.Body)
	}
	machines, _ := c.ListMachinesWithResponse(ctx, nil)
	for _, m := range machines.JSON200.Items {
		if m.ClusterId != mine.Id {
			t.Errorf("a machine of another cluster is shown: %s", m.Id)
		}
	}
	changes, _ := c.ListChangesWithResponse(ctx, nil)
	operations, _ := c.ListOperationsWithResponse(ctx, nil)
	if len(machines.JSON200.Items) == 0 || len(changes.JSON200.Items) == 0 || len(operations.JSON200.Items) != 1 {
		t.Fatalf("of its own cluster the caller sees %d machines, %d changes, %d operations", len(machines.JSON200.Items), len(changes.JSON200.Items), len(operations.JSON200.Items))
	}
	for _, ch := range changes.JSON200.Items {
		if ch.ClusterId != mine.Id {
			t.Errorf("a change of another cluster is shown: %s", ch.Id)
		}
	}
	if operations.JSON200.Items[0].TargetId != mine.Id {
		t.Errorf("an operation on another cluster is shown: %+v", operations.JSON200.Items[0])
	}

	// What belongs to the other cluster, asked for by id, is not there for
	// this caller; the admin finds each of them.
	theirs := func(path string) string {
		_, body := status(t, h, h.hub.session(t, h.userID), http.MethodGet, "/api/v1alpha1"+path+"?clusterId="+other.Id, "")
		var page struct{ Items []struct{ Id string } }
		if err := json.Unmarshal([]byte(body), &page); err != nil || len(page.Items) == 0 {
			t.Fatalf("%s of the other cluster: %s", path, body)
		}
		return page.Items[0].Id
	}
	otherOps, _ := h.c.ListOperationsWithResponse(ctx, &client.ListOperationsParams{TargetId: &[]string{other.Id}})
	for path, want := range map[string]int{
		"/machines/" + theirs("/machines"):                    http.StatusNotFound,
		"/machines/" + theirs("/machines") + "/intent-report": http.StatusNotFound,
		"/clusters/" + other.Id + "/intent":                   http.StatusForbidden,
		"/clusters/" + other.Id + "/intent/paths":             http.StatusForbidden,
		"/clusters/" + other.Id + "/intent/reports":           http.StatusForbidden,
		"/changes/" + theirs("/changes"):                      http.StatusNotFound,
		"/operations/" + otherOps.JSON200.Items[0].Id:         http.StatusNotFound,
		"/clusters/" + other.Id:                               http.StatusForbidden,
		"/clusters/" + other.Id + "/machines":                 http.StatusForbidden,
		"/clusters/" + other.Id + "/health":                   http.StatusForbidden,
		"/clusters/" + other.Id + "/join-tokens":              http.StatusForbidden,
		"/clusters/" + other.Id + "/attach-links":             http.StatusForbidden,
		"/clusters/cl-that-does-not-exist":                    http.StatusForbidden,
		"/machines?clusterId=" + other.Id + "&pageSize=1":     http.StatusOK,
	} {
		got, body := status(t, h, cred, http.MethodGet, "/api/v1alpha1"+path, "")
		if got != want {
			t.Errorf("GET %s as the scoped caller: %d, want %d: %s", path, got, want, body)
		}
		if got == http.StatusOK && !strings.Contains(body, `"items":[]`) {
			t.Errorf("GET %s shows something of the other cluster: %s", path, body)
		}
	}

	// The stream: what happens to the other cluster, and to users, is not
	// sent; the first event the caller gets is about its own cluster.
	stream := openStreamAs(t, h, cred)
	createUser(t, h, "scope-noise")
	if err := h.srv.Observe(other.Id, observation(other.Id, booted)); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.Observe(mine.Id, observation(mine.Id, booted)); err != nil {
		t.Fatal(err)
	}
	first := readEvents(t, stream, func(sse) bool { return true })[0]
	if !strings.Contains(first.data, `"clusterId":"`+mine.Id+`"`) {
		t.Errorf("the first event sent to the scoped caller is %s", first.data)
	}
}

func openStreamAs(t *testing.T, h *harness, cred *credential) *bufio.Reader {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	resp, err := as(t, h, cred).StreamEvents(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("stream: %d", resp.StatusCode)
	}
	r := bufio.NewReader(resp.Body)
	if line, err := r.ReadString('\n'); err != nil || !strings.HasPrefix(line, ":") {
		t.Fatalf("first line %q, %v", line, err)
	}
	return r
}

// TestTokens: a token is granted no more than its creator holds, allows no
// more than its creator holds when it is used, stops with its creator, is
// revoked by deleting it, and records when it was last used.
func TestTokens(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	a, b := attach(t, h, "tok-a"), attach(t, h, "tok-b")
	user := h.hub.user(t, "tok-operator")
	binding := bind(t, h, client.SubjectKindUser, user, client.Operator, a.Id)
	person := h.hub.session(t, user)
	get := func(cred *credential, path string) int {
		got, _ := status(t, h, cred, http.MethodGet, "/api/v1alpha1"+path, "")
		return got
	}

	t.Run("a token cannot be granted more than its creator holds", func(t *testing.T) {
		for what, body := range map[string]string{
			"a higher role":    `{"description":"x","role":"admin","scope":"clusters","clusterIds":["` + a.Id + `"],"expiresAt":"%L%"}`,
			"the whole fleet":  `{"description":"x","role":"viewer","scope":"fleet","clusterIds":[],"expiresAt":"%L%"}`,
			"another cluster":  `{"description":"x","role":"viewer","scope":"clusters","clusterIds":["` + b.Id + `"],"expiresAt":"%L%"}`,
			"one more cluster": `{"description":"x","role":"viewer","scope":"clusters","clusterIds":["` + a.Id + `","` + b.Id + `"],"expiresAt":"%L%"}`,
		} {
			got, resp := status(t, h, person, http.MethodPost, "/api/v1alpha1/tokens", strings.ReplaceAll(body, "%L%", later(time.Hour).Format(time.RFC3339)))
			if got != http.StatusForbidden {
				t.Errorf("a token for %s: %d %s", what, got, resp)
			}
		}
		if list, _ := as(t, h, person).ListTokensWithResponse(ctx, nil); len(list.JSON200.Items) != 0 {
			t.Errorf("a refused token was created: %s", list.Body)
		}
	})

	tk := issue(t, h, person, client.Viewer, a.Id)
	token := &credential{bearer: tk.Secret}
	if tk.CreatedBy == nil || *tk.CreatedBy != user {
		t.Errorf("the token names %v as its creator, want %s", tk.CreatedBy, user)
	}

	t.Run("a token allows what it was granted and no more", func(t *testing.T) {
		for path, want := range map[string]int{"/clusters/" + a.Id: 200, "/clusters/" + b.Id: 403, "/users": 403} {
			if got := get(token, path); got != want {
				t.Errorf("GET %s with the token: %d, want %d", path, got, want)
			}
		}
		// The creator is operator; the token is viewer.
		if got, body := status(t, h, token, http.MethodPost, "/api/v1alpha1/clusters/"+a.Id+"/refresh", ""); got != http.StatusForbidden {
			t.Errorf("a refresh with a viewer token: %d %s", got, body)
		}
		if got, body := status(t, h, person, http.MethodPost, "/api/v1alpha1/clusters/"+a.Id+"/refresh", ""); got != http.StatusAccepted {
			t.Errorf("a refresh by its creator: %d %s", got, body)
		}
	})

	t.Run("a token cannot create a token", func(t *testing.T) {
		body := `{"description":"x","role":"viewer","scope":"clusters","clusterIds":["` + a.Id + `"],"expiresAt":"` + later(time.Hour).Format(time.RFC3339) + `"}`
		if got, resp := status(t, h, token, http.MethodPost, "/api/v1alpha1/tokens", body); got != http.StatusForbidden {
			t.Errorf("a token created with a token: %d %s", got, resp)
		}
	})

	t.Run("its use is recorded, and audited under its own id", func(t *testing.T) {
		read, _ := as(t, h, person).GetTokenWithResponse(ctx, tk.Id)
		if read.JSON200 == nil || read.JSON200.LastUsedAt == nil {
			t.Errorf("the token was used and has no time of last use: %s", read.Body)
		}
		// A call that is not a read, made with the token and denied.
		status(t, h, token, http.MethodDelete, "/api/v1alpha1/clusters/"+a.Id, "")
		log, _ := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{ActorId: &[]string{tk.Id}, Action: &[]string{"deleteCluster"}})
		if len(log.JSON200.Items) != 1 || log.JSON200.Items[0].Actor.Kind != client.ActorKindToken ||
			log.JSON200.Items[0].Outcome != client.AuditOutcomeDenied || log.JSON200.Items[0].Action != "deleteCluster" {
			t.Errorf("the audit entries of the token: %s", log.Body)
		}
		if strings.Contains(string(log.Body), tk.Secret) {
			t.Error("the audit log holds the value of the token")
		}
	})

	t.Run("another person does not see it, an admin does", func(t *testing.T) {
		stranger := h.hub.user(t, "tok-stranger")
		bind(t, h, client.SubjectKindUser, stranger, client.Viewer, a.Id)
		if got := get(h.hub.session(t, stranger), "/tokens/"+tk.Id); got != http.StatusNotFound {
			t.Errorf("another person reads the token: %d", got)
		}
		if got, _ := status(t, h, h.hub.session(t, stranger), http.MethodDelete, "/api/v1alpha1/tokens/"+tk.Id, ""); got != http.StatusNotFound {
			t.Errorf("another person revokes the token: %d", got)
		}
		if list, _ := as(t, h, h.hub.session(t, stranger)).ListTokensWithResponse(ctx, nil); len(list.JSON200.Items) != 0 {
			t.Errorf("another person lists the token: %s", list.Body)
		}
		if got := get(h.hub.session(t, h.userID), "/tokens/"+tk.Id); got != http.StatusOK {
			t.Errorf("the admin reads the token: %d", got)
		}
	})

	t.Run("it allows no more than its creator holds now", func(t *testing.T) {
		// The creator is made viewer of another cluster only.
		etag := `"` + binding.Etag + `"`
		resp, err := h.c.ReplaceRoleBindingWithResponse(ctx, binding.Id, &client.ReplaceRoleBindingParams{IfMatch: etag},
			client.RoleBindingReplace{Role: client.Operator, Scope: client.ScopeClusters, ClusterIds: []string{b.Id}})
		if err != nil || resp.JSON200 == nil {
			t.Fatalf("replace: %v", err)
		}
		if got := get(token, "/clusters/"+a.Id); got != http.StatusForbidden {
			t.Errorf("the token after its creator lost the cluster: %d", got)
		}
		back, _ := h.c.ReplaceRoleBindingWithResponse(ctx, binding.Id, &client.ReplaceRoleBindingParams{IfMatch: `"` + resp.JSON200.Etag + `"`},
			client.RoleBindingReplace{Role: client.Operator, Scope: client.ScopeClusters, ClusterIds: []string{a.Id}})
		if back.JSON200 == nil || get(token, "/clusters/"+a.Id) != http.StatusOK {
			t.Errorf("the token after its creator got the cluster back")
		}
	})

	t.Run("it stops when its creator is disabled, and so do their sessions", func(t *testing.T) {
		u, _ := h.c.GetUserWithResponse(ctx, user)
		off, _ := h.c.ReplaceUserWithResponse(ctx, user, &client.ReplaceUserParams{IfMatch: `"` + u.JSON200.Etag + `"`}, client.UserReplace{Disabled: true})
		if off.JSON200 == nil {
			t.Fatalf("disable: %s", off.Body)
		}
		if got := get(token, "/clusters/"+a.Id); got != http.StatusUnauthorized {
			t.Errorf("the token of a disabled user: %d", got)
		}
		if got := get(person, "/clusters/"+a.Id); got != http.StatusUnauthorized {
			t.Errorf("the session of a disabled user: %d", got)
		}
		on, _ := h.c.ReplaceUserWithResponse(ctx, user, &client.ReplaceUserParams{IfMatch: `"` + off.JSON200.Etag + `"`}, client.UserReplace{Disabled: false})
		if on.JSON200 == nil || get(token, "/clusters/"+a.Id) != http.StatusOK {
			t.Errorf("the token after its creator was enabled again")
		}
		// The session that was ended stays ended.
		if got := get(person, "/clusters/"+a.Id); got != http.StatusUnauthorized {
			t.Errorf("a session ended by disabling the user works again: %d", got)
		}
	})

	t.Run("an open stream ends when the token is revoked", func(t *testing.T) {
		stream := openStreamAs(t, h, token)
		if got, _ := status(t, h, h.hub.session(t, h.userID), http.MethodDelete, "/api/v1alpha1/tokens/"+tk.Id, ""); got != http.StatusNoContent {
			t.Fatalf("revoke: %d", got)
		}
		ended := make(chan error, 1)
		go func() {
			_, err := io.Copy(io.Discard, stream)
			ended <- err
		}()
		select {
		case <-ended:
		case <-time.After(20 * streamInterval):
			t.Errorf("the stream of a revoked token is still open after %s", 20*streamInterval)
		}
		if got := get(token, "/clusters/"+a.Id); got != http.StatusUnauthorized {
			t.Errorf("a revoked token: %d", got)
		}
	})
}

// TestRefusedCredentials: every credential that is not exactly one valid
// token or one valid session gets the same 401.
func TestRefusedCredentials(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	user := h.hub.user(t, "cred-user")
	bind(t, h, client.SubjectKindUser, user, client.Admin)
	good := h.hub.session(t, user)
	tk := issue(t, h, good, client.Admin)
	now := time.Now()

	// Rows a hub would hold for credentials that have run out, put there
	// directly: the API does not create them.
	expiredToken, expiredHash := auth.NewSecret(auth.TokenPrefix)
	expiredSession, expiredSessionHash := auth.NewSecret("minosd_session_")
	idleSession, idleSessionHash := auth.NewSecret("minosd_session_")
	gone := h.hub.user(t, "cred-gone")
	goneSession := h.hub.session(t, gone)
	if err := h.hub.store.Write(ctx, func(q store.Queries) error {
		if err := q.InsertToken(ctx, store.Token{Kind: store.TokenKindAPI, ID: "tk-expired", SecretHash: expiredHash, Description: "x", Role: "admin", Scope: "fleet", ClusterIds: "[]",
			ExpiresAt: store.Micros(now.Add(-time.Second)), CreatedAt: store.Micros(now.Add(-time.Hour)), CreatedBy: user}); err != nil {
			return err
		}
		if err := q.InsertSession(ctx, store.Session{ID: "se-expired", SecretHash: expiredSessionHash, UserID: user,
			CreatedAt: store.Micros(now.Add(-2 * time.Hour)), ExpiresAt: store.Micros(now.Add(-time.Second)), LastSeenAt: store.Micros(now)}); err != nil {
			return err
		}
		if err := q.InsertSession(ctx, store.Session{ID: "se-idle", SecretHash: idleSessionHash, UserID: user,
			CreatedAt: store.Micros(now.Add(-2 * time.Hour)), ExpiresAt: store.Micros(now.Add(time.Hour)), LastSeenAt: store.Micros(now.Add(-61 * time.Minute))}); err != nil {
			return err
		}
		_, err := q.DeleteUser(ctx, gone)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	cookie := func(v string) string { return auth.SessionCookie + "=" + v }
	cases := map[string][]string{
		"nothing":                            {},
		"an expired token":                   {"Authorization", "Bearer " + expiredToken},
		"an expired session":                 {"Cookie", cookie(expiredSession)},
		"a session nobody used for too long": {"Cookie", cookie(idleSession)},
		"the session of a deleted user":      {"Cookie", cookie(goneSession.cookie)},
		"a token that was never issued":      {"Authorization", "Bearer " + strings.Replace(tk.Secret, tk.Secret[len(tk.Secret)-4:], "AAAA", 1)},
		"a token cut short":                  {"Authorization", "Bearer " + tk.Secret[:len(tk.Secret)-1]},
		"a token without its prefix":         {"Authorization", "Bearer " + strings.TrimPrefix(tk.Secret, auth.TokenPrefix)},
		"a token as a session":               {"Cookie", cookie(tk.Secret)},
		"a session as a token":               {"Authorization", "Bearer " + good.cookie},
		"the hash of a token":                {"Authorization", "Bearer " + auth.HashSecret(tk.Secret)},
		"a token under another scheme":       {"Authorization", "Basic " + tk.Secret},
		"a token without a scheme":           {"Authorization", tk.Secret},
		"an empty bearer":                    {"Authorization", "Bearer "},
		"two Authorization headers":          {"Authorization", "Bearer " + tk.Secret, "Authorization", "Bearer " + tk.Secret},
		"a valid token and a valid session":  {"Authorization", "Bearer " + tk.Secret, "Cookie", cookie(good.cookie)},
		"a valid token and a bad session":    {"Authorization", "Bearer " + tk.Secret, "Cookie", cookie("x")},
		"two session cookies":                {"Cookie", cookie(good.cookie) + "; " + cookie(good.cookie)},
		"the session under another name":     {"Cookie", "minosd-session=" + good.cookie},
		"the token in the URL":               {"X-Test-Query", "access_token=" + tk.Secret},
	}
	for name, header := range cases {
		path := "/api/v1alpha1/clusters"
		if len(header) == 2 && header[0] == "X-Test-Query" {
			path, header = path+"?"+header[1], nil
		}
		for _, method := range []string{http.MethodGet, http.MethodPost} {
			body := ""
			if method == http.MethodPost {
				body = `{"name":"made-with-a-refused-credential"}`
			}
			got, resp := status(t, h, nil, method, path, body, header...)
			var p client.Problem
			if got != http.StatusUnauthorized || json.Unmarshal([]byte(resp), &p) != nil || p.Detail == nil || *p.Detail != "the session or token is missing, invalid or expired; sign in again" {
				t.Errorf("%s with %s: %d %s; want the one 401", method, name, got, resp)
			}
			for _, secret := range []string{tk.Secret, good.cookie, expiredToken} {
				if strings.Contains(resp, secret) {
					t.Errorf("%s with %s: the answer repeats a credential", method, name)
				}
			}
		}
	}
	// The two that are valid, each alone.
	for name, cred := range map[string]*credential{"the token": {bearer: tk.Secret}, "the session": good} {
		if got, resp := status(t, h, cred, http.MethodGet, "/api/v1alpha1/clusters", ""); got != http.StatusOK {
			t.Errorf("%s alone: %d %s", name, got, resp)
		}
	}
	if list, _ := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{Name: &[]string{"made-with-a-refused-credential"}}); len(list.JSON200.Items) != 0 {
		t.Error("a refused credential created a cluster")
	}
}

// TestIdempotencyKeyBelongsToItsCaller: the same key sent by another caller
// is another request, and is never answered with the first caller's answer.
func TestIdempotencyKeyBelongsToItsCaller(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	other := h.hub.user(t, "idem-other")
	bind(t, h, client.SubjectKindUser, other, client.Admin)
	second := as(t, h, h.hub.session(t, other))
	key := &client.CreateUserParams{IdempotencyKey: ptr("one-key")}
	body := client.UserCreate{Issuer: testIssuer, Subject: "idem-subject"}

	first, err := h.c.CreateUserWithResponse(ctx, key, body)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "first caller", first.StatusCode(), http.StatusCreated, first.Body)
	replay, _ := h.c.CreateUserWithResponse(ctx, key, body)
	wantStatus(t, "first caller again", replay.StatusCode(), http.StatusCreated, replay.Body)
	if replay.JSON201.Id != first.JSON201.Id {
		t.Errorf("the first caller's retry made another user")
	}
	// The second caller's request with the same key and body is not a
	// retry of the first caller's: it is tried, and finds the user there.
	theirs, _ := second.CreateUserWithResponse(ctx, key, body)
	wantStatus(t, "second caller, same key and body", theirs.StatusCode(), http.StatusConflict, theirs.Body)
	// And with another body it is not "the key was used with a different
	// request": it is simply the second caller's first request.
	another, _ := second.CreateUserWithResponse(ctx, key, client.UserCreate{Issuer: testIssuer, Subject: "idem-subject-2"})
	wantStatus(t, "second caller, same key, another body", another.StatusCode(), http.StatusCreated, another.Body)
	mismatch, _ := h.c.CreateUserWithResponse(ctx, key, client.UserCreate{Issuer: testIssuer, Subject: "idem-subject-3"})
	wantStatus(t, "first caller, same key, another body", mismatch.StatusCode(), http.StatusUnprocessableEntity, mismatch.Body)
}

// TestCrossSiteRequestsAreRefused: a request that a page of another site
// makes a signed-in browser send changes nothing.
func TestCrossSiteRequestsAreRefused(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "csrf")
	session := h.hub.session(t, h.userID)
	host := strings.TrimPrefix(h.base, "http://")

	count := func() int {
		ops, _ := h.c.ListOperationsWithResponse(ctx, nil)
		clusters, _ := h.c.ListClustersWithResponse(ctx, nil)
		return len(ops.JSON200.Items) + len(clusters.JSON200.Items)
	}
	before := count()
	for name, header := range map[string][]string{
		"another site, as the browser reports it": {"Sec-Fetch-Site", "cross-site"},
		"a sibling site":                       {"Sec-Fetch-Site", "same-site"},
		"another origin, for an older browser": {"Origin", "https://evil.example"},
		"another port of this host":            {"Origin", "http://" + strings.Split(host, ":")[0] + ":1"},
	} {
		// A refresh takes no body, so a browser sends it without asking
		// first; a create is what a form can post.
		for path, body := range map[string]string{"/clusters/" + cl.Id + "/refresh": "", "/clusters": `{"name":"made-across-sites"}`} {
			got, resp := status(t, h, session, http.MethodPost, "/api/v1alpha1"+path, body, header...)
			if got != http.StatusForbidden || !strings.Contains(resp, "cross-site requests are refused") {
				t.Errorf("POST %s from %s: %d %s", path, name, got, resp)
			}
		}
		if got, _ := status(t, h, session, http.MethodPost, "/auth/logout", "", header...); got != http.StatusForbidden {
			t.Errorf("sign-out from %s: %d", name, got)
		}
	}
	if after := count(); after != before {
		t.Errorf("cross-site requests changed something: %d objects before, %d after", before, after)
	}
	if got, _ := status(t, h, session, http.MethodGet, "/api/v1alpha1/clusters", ""); got != http.StatusOK {
		t.Errorf("the session was ended by a cross-site sign-out: %d", got)
	}
	// The same requests from the hub's own pages, and from a program that
	// sends neither header, go through.
	for name, header := range map[string][]string{
		"this origin, as the browser reports it": {"Sec-Fetch-Site", "same-origin"},
		"this origin, for an older browser":      {"Origin", "http://" + host},
		"a program":                              {},
	} {
		if got, resp := status(t, h, session, http.MethodPost, "/api/v1alpha1/clusters/"+cl.Id+"/refresh", "", header...); got != http.StatusAccepted {
			t.Errorf("a refresh from %s: %d %s", name, got, resp)
		}
	}
	// A read is not refused: it changes nothing, and what it returns
	// another site cannot read.
	if got, _ := status(t, h, session, http.MethodGet, "/api/v1alpha1/clusters", "", "Sec-Fetch-Site", "cross-site"); got != http.StatusOK {
		t.Errorf("a cross-site read: %d", got)
	}
	// Sign-out from this origin ends the session.
	if got, _ := status(t, h, session, http.MethodPost, "/auth/logout", "", "Sec-Fetch-Site", "same-origin"); got != http.StatusSeeOther {
		t.Errorf("sign-out: %d", got)
	}
	if got, _ := status(t, h, session, http.MethodGet, "/api/v1alpha1/clusters", ""); got != http.StatusUnauthorized {
		t.Errorf("the session after sign-out: %d", got)
	}
	log, _ := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{Action: &[]string{"signOut"}})
	if len(log.JSON200.Items) != 1 || log.JSON200.Items[0].Actor.Id == nil || *log.JSON200.Items[0].Actor.Id != h.userID {
		t.Errorf("the audit entries of the sign-out: %s", log.Body)
	}
}

// TestBodiesThatAreNotJSONAreRefused: a body a page of another site can make
// a browser send without asking first (text/plain, a form) is refused with
// 415 on every method that changes something, also when the browser sends no
// Sec-Fetch-Site or Origin, so that a request the cross-site check cannot
// tell apart changes nothing. Without a body any Content-Type passes.
func TestBodiesThatAreNotJSONAreRefused(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)
	cl := attach(t, h, "json-only")
	session := h.hub.session(t, h.userID)

	send := func(method, path, contentType, body string) (int, string) {
		t.Helper()
		var rd io.Reader
		if body != "" {
			rd = strings.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, h.base+path, rd)
		if err != nil {
			t.Fatal(err)
		}
		if contentType != "" {
			req.Header.Set("Content-Type", contentType)
		}
		resp, err := h.hub.client(t, session).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(b)
	}
	count := func() int {
		ops, _ := h.c.ListOperationsWithResponse(ctx, nil)
		clusters, _ := h.c.ListClustersWithResponse(ctx, nil)
		return len(ops.JSON200.Items) + len(clusters.JSON200.Items)
	}
	before := count()
	for _, c := range []struct{ method, path, contentType, body string }{
		{http.MethodPost, "/api/v1alpha1/clusters", "text/plain", `{"name":"made-as-text"}`},
		{http.MethodPost, "/api/v1alpha1/clusters", "text/plain; charset=utf-8", `{"name":"made-as-text"}`},
		{http.MethodPost, "/api/v1alpha1/clusters", "application/x-www-form-urlencoded", `{"name":"made-as-a-form"}`},
		{http.MethodPost, "/api/v1alpha1/clusters", "multipart/form-data; boundary=x", "--x--"},
		{http.MethodPost, "/api/v1alpha1/clusters", "", `{"name":"made-without-a-type"}`},
		// A refresh takes no body; one sent as text is still refused.
		{http.MethodPost, "/api/v1alpha1/clusters/" + cl.Id + "/refresh", "text/plain", "x"},
		{http.MethodDelete, "/api/v1alpha1/clusters/" + cl.Id, "text/plain", "x"},
		{http.MethodPost, "/auth/logout", "text/plain", "x"},
	} {
		if got, resp := send(c.method, c.path, c.contentType, c.body); got != http.StatusUnsupportedMediaType || !strings.Contains(resp, "application/json") {
			t.Errorf("%s %s as %q: %d %s", c.method, c.path, c.contentType, got, resp)
		}
	}
	if after := count(); after != before {
		t.Errorf("bodies that are not JSON changed something: %d objects before, %d after", before, after)
	}
	if got, _ := send(http.MethodGet, "/api/v1alpha1/clusters", "", ""); got != http.StatusOK {
		t.Errorf("the session after the refused requests: %d", got)
	}
	// JSON with parameters goes through; so does a request without a body
	// whatever its Content-Type.
	if got, resp := send(http.MethodPost, "/api/v1alpha1/clusters", "application/json; charset=utf-8", `{"name":"made-as-json"}`); got != http.StatusCreated {
		t.Errorf("a create as JSON with a charset: %d %s", got, resp)
	}
	if got, resp := send(http.MethodPost, "/api/v1alpha1/clusters/"+cl.Id+"/refresh", "text/plain", ""); got != http.StatusAccepted {
		t.Errorf("a refresh without a body: %d %s", got, resp)
	}
}

// TestGroupsCountWhatGrants checks that what the API shows of groups is what
// they grant: a group counts a user only while the hub believes the groups
// of the user's last sign-in and the user is not disabled; a group nobody it
// grants to carries is still listed, with 0; and a user's read shows the
// groups of their last sign-in only while they are believed, as /me does.
func TestGroupsCountWhatGrants(t *testing.T) {
	ctx := context.Background()
	h := newHarnessOf(t, stored)

	now := time.Now().UTC().Truncate(time.Second)
	fresh, old, off := h.hub.user(t, "gr-fresh"), h.hub.user(t, "gr-old"), h.hub.user(t, "gr-off")
	// mid signed in longer ago than a session lasts and within groupsMaxAge:
	// only a hub that reads the right setting believes mid's groups.
	mid := h.hub.user(t, "gr-mid")
	for _, si := range []struct {
		id     string
		at     time.Time
		groups []string
	}{
		{fresh, now.Add(-time.Minute), []string{"gr-shared", "gr-fresh"}},
		{old, now.Add(-groupsMaxAge - time.Minute), []string{"gr-shared", "gr-old"}},
		{off, now.Add(-2 * time.Minute), []string{"gr-shared", "gr-off"}},
		{mid, now.Add(-groupsMaxAge + time.Hour), []string{"gr-mid"}},
	} {
		if err := h.hub.SignIn(si.id, si.groups, si.at); err != nil {
			t.Fatal(err)
		}
	}
	u, err := h.c.GetUserWithResponse(ctx, off)
	if err != nil || u.JSON200 == nil {
		t.Fatalf("read the user to disable: %v", err)
	}
	disabled, err := h.c.ReplaceUserWithResponse(ctx, off, &client.ReplaceUserParams{IfMatch: `"` + u.JSON200.Etag + `"`}, client.UserReplace{Disabled: true})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "disable a user", disabled.StatusCode(), http.StatusOK, disabled.Body)

	list, err := h.c.ListGroupsWithResponse(ctx, &client.ListGroupsParams{NamePrefix: ptr("gr-")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "list groups", list.StatusCode(), http.StatusOK, list.Body)
	got := map[string]string{}
	for _, g := range list.JSON200.Items {
		got[g.Name] = fmt.Sprintf("%d %s", g.Users, g.LastSignInAt.UTC().Format(time.RFC3339))
	}
	at := func(d time.Duration) string { return now.Add(d).Format(time.RFC3339) }
	want := map[string]string{
		"gr-shared": "1 " + at(-time.Minute),
		"gr-fresh":  "1 " + at(-time.Minute),
		"gr-old":    "0 " + at(-groupsMaxAge-time.Minute),
		"gr-off":    "0 " + at(-2*time.Minute),
		"gr-mid":    "1 " + at(-groupsMaxAge+time.Hour),
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("groups (users, last sign-in):\n got %v\nwant %v", got, want)
	}

	groupsOf := func(id string) string {
		t.Helper()
		r, err := h.c.GetUserWithResponse(ctx, id)
		if err != nil || r.JSON200 == nil {
			t.Fatalf("read user %s: %v", id, err)
		}
		v := r.JSON200
		if v.Groups == nil || v.GroupsClaim == nil || *v.GroupsClaim != client.Present || v.GroupsLeftOut == nil || *v.GroupsLeftOut != 0 {
			t.Errorf("user %s: groups, their claim and what was left out must all be given: %s", id, r.Body)
			return ""
		}
		l, err := h.c.ListUsersWithResponse(ctx, &client.ListUsersParams{Subject: &[]string{v.Subject}})
		if err != nil || l.JSON200 == nil || len(l.JSON200.Items) != 1 || !slices.Equal(*l.JSON200.Items[0].Groups, *v.Groups) {
			t.Errorf("user %s: the list does not show the groups the read shows: %s", id, l.Body)
		}
		return strings.Join(*v.Groups, ",")
	}
	for id, want := range map[string]string{fresh: "gr-fresh,gr-shared", old: "", off: "gr-off,gr-shared", mid: "gr-mid"} {
		if got := groupsOf(id); got != want {
			t.Errorf("groups of %s: got %q, want %q", id, got, want)
		}
	}

	// The shown group and the grant go together: a binding to mid's group
	// lets mid read the clusters, one to old's group grants old nothing.
	bind(t, h, client.SubjectKindGroup, "gr-mid", client.Viewer)
	bind(t, h, client.SubjectKindGroup, "gr-old", client.Viewer)
	for id, want := range map[string]int{mid: http.StatusOK, old: http.StatusForbidden} {
		if got, _ := status(t, h, h.hub.session(t, id), http.MethodGet, "/api/v1alpha1/clusters", ""); got != want {
			t.Errorf("user %s, bound through a group, reads the clusters: %d, want %d", id, got, want)
		}
	}
}

// permDescription is a description's write whose one layer sets a sysctl
// to the caller's name.
func permDescription(key string) string {
	return `{"file":"cluster.yaml","files":[{"path":"cluster.yaml","text":"apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata:\n  name: perm\nspec:\n  endpoint: https://10.9.0.10:6443\n  versions: {talos: v1.14.7, kubernetes: v1.36.3, contract: v1.14}\n  base: generated\n  machines:\n    - {name: w-1, match: {hostname: w-1}, role: worker}\n  layers:\n    - {to: all, file: all.yaml}\n"},` +
		`{"path":"all.yaml","text":"machine:\n  sysctls:\n    ` + key + `: \"%CALLER%\"\n"}]}`
}
