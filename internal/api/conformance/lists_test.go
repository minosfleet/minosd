package conformance_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// TestListConventions checks the list convention on every list of the
// contract, on a server of its own whose contents it sets up: each sort value
// orders the items by its field, ascending or with "-" descending, ties
// broken by id; leaving sort out is the documented default; pages of two
// give the same items as one page; a cursor is refused with another sort,
// another filter or another parent; and each filter keeps exactly the items
// that match it, and nothing when no item can match.
func TestListConventions(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		h := newHarnessOf(t, kind)
		f := newListFixture(t, h)

		checks := map[string]func(*testing.T){
			"listClusters":              clusterListSpec(h, f).run,
			"listJoinTokens":            joinTokenListSpec(h, f).run,
			"listAttachLinks":           attachLinkListSpec(h, f).run,
			"listClusterMachines":       clusterMachineListSpec(h, f).run,
			"listMachines":              machineListSpec(h, f).run,
			"listChanges":               changeListSpec(h, f).run,
			"listUsers":                 userListSpec(h, f).run,
			"listGroups":                groupListSpec(h).run,
			"listRoleBindings":          roleBindingListSpec(h, f).run,
			"listTokens":                tokenListSpec(h, f).run,
			"listAuditEvents":           auditListSpec(h, f).run,
			"listOperations":            operationListSpec(h, f).run,
			"listIntentPaths":           intentPathListSpec(t, h, f).run,
			"listIntentReports":         intentReportListSpec(h, f).run,
			"listClusterIntentVersions": intentVersionListSpec(t, h, f).run,
			"listIntentLayers":          intentLayerListSpec(t, h, f).run,
			"listApplyRequests":         applyRequestListSpec(h, f).run,
			"listFleetApplyRequests":    fleetApplyRequestListSpec(h, f).run,
			"listFleetUpgradeRequests":  fleetUpgradeRequestListSpec(h).run,
			"listAgentUpdates":          agentUpdateListSpec(h, f).run,
			"listConfigImports":         configImportListSpec(t, h, f).run,
			"listUpgradeRequests":       upgradeRequestListSpec(h, f).run,
			"listUpgradeChecks":         upgradeCheckListSpec(h, f).run,
			"listClusterAccess":         clusterAccessListSpec(t, h, f).run,
			// After the versions, which the history lists with a's change.
			"listClusterHistory": historyListSpec(h, f).run,
			"listNotifications":  notificationListSpec(h).run,
		}
		for _, op := range slices.Sorted(func(yield func(string) bool) {
			for op := range checks {
				if !yield(op) {
					return
				}
			}
		}) {
			t.Run(op, checks[op])
		}

		// The same rule as the list-convention lint rule: a GET on a path that
		// does not end in a parameter is a list, except these.
		notAList := []string{"getClusterHealth", "getClusterComponents", "getClusterSettings", "streamEvents", "getMe", "getClusterIntent", "getClusterDescription", "getClusterDescriptionExport", "getClusterLead", "getMachineIntentReport", "getTalosAccessPatches", "getAgentImages", "getLinkCA", "getHub", "getTalosLineFields", "getNotificationReadMark", "getUpgradeTargets", "getConfigImportProposal", "getConfigImportDescription", "renderClusterIntent"}
		t.Run("every list of the contract is checked", func(t *testing.T) {
			for path, item := range h.doc.Paths.Map() {
				op := item.Get
				if op == nil || strings.HasSuffix(path, "}") || slices.Contains(notAList, op.OperationID) {
					continue
				}
				if _, ok := checks[op.OperationID]; !ok {
					t.Errorf("list %s (GET %s) has no check in TestListConventions", op.OperationID, path)
				}
			}
		})
	})
}

// ---------------------------------------------------------------------------
// The generic check

// listPage is one page of a list as the client received it.
type listPage[T any] struct {
	status int
	body   []byte
	items  []T
	next   *string
}

// listSpec describes one list: how to call it, and what the contract says
// its sorts and filters do. P is the generated parameter struct.
type listSpec[T, P any] struct {
	list func(p *P) (listPage[T], error)

	// listOther calls the same list under another parent object; nil for a
	// top-level list.
	listOther func(p *P) (listPage[T], error)

	// paging sets sort ("" for none), cursor and page size.
	paging func(p *P, sort string, cursor *string, size *int32)

	id          func(T) string
	defaultSort string

	// sorts maps each sort field, without "-", to the key it orders by.
	sorts map[string]func(T) string

	filters []filterSpec[T, P]

	// search sets q, on the lists that take one; searchMany is a q that
	// keeps at least two items and not all.
	search     func(p *P, q string)
	searchMany string
}

// filterSpec is one filter case.
type filterSpec[T, P any] struct {
	name string

	// set puts a value into the parameters that some items match, and match
	// says which. nil when no item of the fixture can carry a matching value.
	set   func(p *P)
	match func(T) bool

	// allMatch is true when the value is one every item has (an enum with one
	// value, for example), so that keeping everything is right.
	allMatch bool

	// none puts a value that no item matches; nil when every value of the
	// filter is present in the fixture.
	none func(p *P)
}

func (s listSpec[T, P]) call(t *testing.T, list func(*P) (listPage[T], error), p *P) listPage[T] {
	t.Helper()
	pg, err := list(p)
	if err != nil {
		t.Fatal(err)
	}
	return pg
}

// walk reads a whole list in pages of size, with sort and the parameters
// set sets, and returns the items and the number of pages.
func (s listSpec[T, P]) walk(t *testing.T, sort string, size int32, set func(*P)) ([]T, int) {
	t.Helper()
	var out []T
	var cursor *string
	for pages := 1; ; pages++ {
		var p P
		if set != nil {
			set(&p)
		}
		s.paging(&p, sort, cursor, &size)
		pg := s.call(t, s.list, &p)
		wantStatus(t, "list", pg.status, http.StatusOK, pg.body)
		if len(pg.items) > int(size) {
			t.Fatalf("a page of %d items for page size %d", len(pg.items), size)
		}
		out = append(out, pg.items...)
		if pg.next == nil {
			return out, pages
		}
		if pages > 1000 {
			t.Fatal("the list does not end")
		}
		cursor = pg.next
	}
}

func (s listSpec[T, P]) ids(items []T) []string {
	out := make([]string, len(items))
	for i, v := range items {
		out[i] = s.id(v)
	}
	return out
}

// ordered returns items sorted by key, descending when desc, ties broken by
// id ascending: the order the convention promises.
func (s listSpec[T, P]) ordered(items []T, key func(T) string, desc bool) []string {
	sorted := slices.Clone(items)
	slices.SortStableFunc(sorted, func(a, b T) int {
		if c := strings.Compare(key(a), key(b)); c != 0 {
			if desc {
				return -c
			}
			return c
		}
		return strings.Compare(s.id(a), s.id(b))
	})
	return s.ids(sorted)
}

func (s listSpec[T, P]) run(t *testing.T) {
	all, _ := s.walk(t, "", 200, nil)
	if len(all) < 2 {
		t.Fatalf("the fixture has %d items in this list; the checks need at least two", len(all))
	}

	t.Run("each sort, ascending and descending", func(t *testing.T) {
		for field, key := range s.sorts {
			distinct := map[string]bool{}
			for _, v := range all {
				distinct[key(v)] = true
			}
			if len(distinct) < 2 {
				t.Fatalf("sort %s: every item has the same key, so the fixture cannot tell the orders apart", field)
			}
			for _, desc := range []bool{false, true} {
				sort := field
				if desc {
					sort = "-" + field
				}
				got, _ := s.walk(t, sort, 200, nil)
				if want := s.ordered(all, key, desc); !slices.Equal(s.ids(got), want) {
					t.Errorf("sort %s:\n got %v\nwant %v", sort, s.ids(got), want)
				}
			}
		}
	})

	t.Run("without sort, the default sort", func(t *testing.T) {
		got, _ := s.walk(t, s.defaultSort, 200, nil)
		if !slices.Equal(s.ids(got), s.ids(all)) {
			t.Errorf("sort %s gives %v, no sort %v", s.defaultSort, s.ids(got), s.ids(all))
		}
	})

	t.Run("pages of two give the same items as one page", func(t *testing.T) {
		got, pages := s.walk(t, "", 2, nil)
		if want := (len(all) + 1) / 2; pages != want {
			t.Errorf("%d pages of two for %d items, want %d", pages, len(all), want)
		}
		if !slices.Equal(s.ids(got), s.ids(all)) {
			t.Errorf("in pages of two %v, in one page %v", s.ids(got), s.ids(all))
		}
	})

	t.Run("a cursor works only with its own sort, filters and parent", func(t *testing.T) {
		var p P
		s.paging(&p, "", nil, ptr(int32(1)))
		first := s.call(t, s.list, &p)
		wantStatus(t, "first page", first.status, http.StatusOK, first.body)
		if first.next == nil {
			t.Fatal("no cursor after the first page of one")
		}
		other := "-" + s.defaultSort
		if strings.HasPrefix(s.defaultSort, "-") {
			other = strings.TrimPrefix(s.defaultSort, "-")
		}
		cases := map[string]func(*P){
			"another sort": func(p *P) { s.paging(p, other, first.next, nil) },
			"not a cursor": func(p *P) { s.paging(p, "", ptr("bm90LWEtY3Vyc29y"), nil) },
		}
		if len(s.filters) > 0 {
			add := s.filters[0].set
			if add == nil {
				add = s.filters[0].none
			}
			cases["another filter"] = func(p *P) { add(p); s.paging(p, "", first.next, nil) }
		}
		if s.search != nil {
			cases["another search"] = func(p *P) { s.search(p, "another"); s.paging(p, "", first.next, nil) }
		}
		for name, set := range cases {
			var p P
			set(&p)
			pg := s.call(t, s.list, &p)
			wantStatus(t, name, pg.status, http.StatusBadRequest, pg.body)
		}
		if s.listOther != nil {
			var p P
			s.paging(&p, "", first.next, nil)
			pg := s.call(t, s.listOther, &p)
			wantStatus(t, "another parent", pg.status, http.StatusBadRequest, pg.body)
		}
	})

	if s.search != nil {
		t.Run("a search pages like the whole list", func(t *testing.T) {
			set := func(p *P) { s.search(p, s.searchMany) }
			whole, _ := s.walk(t, "", 200, set)
			if len(whole) < 2 || len(whole) == len(all) {
				t.Fatalf("q %q keeps %d of %d items; the case needs at least two and not all", s.searchMany, len(whole), len(all))
			}
			got, pages := s.walk(t, "", 1, set)
			if pages != len(whole) || !slices.Equal(s.ids(got), s.ids(whole)) {
				t.Errorf("q %q in pages of one: %v in %d pages, in one page %v", s.searchMany, s.ids(got), pages, s.ids(whole))
			}
			// A cursor made with the search is bound to it.
			var p P
			set(&p)
			s.paging(&p, "", nil, ptr(int32(1)))
			first := s.call(t, s.list, &p)
			if first.next == nil {
				t.Fatal("no cursor after the first page of one")
			}
			var without P
			s.paging(&without, "", first.next, nil)
			pg := s.call(t, s.list, &without)
			wantStatus(t, "the search's cursor without the search", pg.status, http.StatusBadRequest, pg.body)
		})
	}

	t.Run("each filter keeps exactly what matches", func(t *testing.T) {
		for _, fc := range s.filters {
			if fc.set != nil {
				var want []T
				for _, v := range all {
					if fc.match(v) {
						want = append(want, v)
					}
				}
				switch {
				case len(want) == 0:
					t.Errorf("filter %s: no item of the fixture matches, so the case proves nothing", fc.name)
				case len(want) == len(all) && !fc.allMatch:
					t.Errorf("filter %s: every item matches, so the case proves nothing", fc.name)
				}
				got, _ := s.walk(t, "", 200, fc.set)
				if !slices.Equal(s.ids(got), s.ids(want)) {
					t.Errorf("filter %s:\n got %v\nwant %v", fc.name, s.ids(got), s.ids(want))
				}
			}
			if fc.none != nil {
				if got, _ := s.walk(t, "", 200, fc.none); len(got) != 0 {
					t.Errorf("filter %s with a value nothing has: %v", fc.name, s.ids(got))
				}
			}
		}
	})
}

// ---------------------------------------------------------------------------
// The fixture

// listFixture is what TestListConventions lists. Everything is chosen so
// that each sort gives a different order from the others and from the ids,
// and each filter keeps some items and drops others.
type listFixture struct {
	t0 time.Time

	// Clusters, created in the order c, a, d, b so that name order and
	// creation order differ. a and c are attached and observed, d is
	// attached and not observed, b is pending.
	a, b, c, d client.Cluster

	// Join tokens of d: d1 expires last and was used, d2 first, d3 second.
	d1, d2, d3 string

	// Machine ids by hostname.
	machines map[string]string

	users struct{ zed, amy, max client.User }

	// The time of the audit entry of the createUser of max.
	maxCreated time.Time
}

func newListFixture(t *testing.T, h *harness) *listFixture {
	t.Helper()
	ctx := context.Background()
	f := &listFixture{t0: time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC), machines: map[string]string{}}

	mk := func(name string, labels client.Labels) client.Cluster {
		resp, err := h.c.CreateClusterWithResponse(ctx, nil, client.ClusterCreate{Name: name, Labels: &labels})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create cluster "+name, resp.StatusCode(), http.StatusCreated, resp.Body)
		return *resp.JSON201
	}
	token := func(cl client.Cluster, in time.Duration) client.JoinTokenIssued {
		resp, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(in)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "join token", resp.StatusCode(), http.StatusCreated, resp.Body)
		return *resp.JSON201
	}
	join := func(secret string) {
		if _, err := h.srv.UseJoinToken(secret); err != nil {
			t.Fatal(err)
		}
	}
	f.c = mk("list-c", map[string]string{"env": "prod", "tier": "1"})
	f.a = mk("list-a", map[string]string{"env": "prod"})
	f.d = mk("list-d", map[string]string{})
	f.b = mk("list-b", map[string]string{"env": "dev"})
	join(token(f.a, time.Hour).Secret)
	join(token(f.c, time.Hour).Secret)
	d1 := token(f.d, 3*time.Hour)
	f.d1, f.d2, f.d3 = d1.Id, token(f.d, time.Hour).Id, token(f.d, 2*time.Hour).Id
	join(d1.Secret)
	// Attach links of d, ending in three hours, one and two; the first two
	// fetched (a new link ends the ones not fetched).
	for i, seconds := range []int32{3 * 3600, 3600, 2 * 3600} {
		resp, err := h.c.CreateAttachLinkWithResponse(ctx, f.d.Id, nil, client.AttachLinkCreate{ExpiresInSeconds: ptr(seconds)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "attach link", resp.StatusCode(), http.StatusCreated, resp.Body)
		if i < 2 {
			u := resp.JSON201.SecretUrl
			if err := h.srv.FetchAttachLink(u[strings.LastIndex(u, "/")+1:]); err != nil {
				t.Fatal(err)
			}
		}
	}

	t0 := f.t0
	machine := func(cl client.Cluster, uid, host string, role server.MachineRole, talos string, stage server.MachineStage, ready bool, seen time.Duration) memory.ObservedMachine {
		f.machines[host] = memory.MachineID(cl.Id, uid)
		return memory.ObservedMachine{UID: uid, Machine: server.Machine{
			Hostname: host, Role: role, Stage: stage, Ready: ready,
			Versions:   server.MachineVersions{Talos: talos, Extensions: []server.MachineExtension{}},
			Addresses:  []string{},
			LastSeenAt: t0.Add(seen),
		}}
	}
	obsA := memory.Observation{
		Machines: []memory.ObservedMachine{
			machine(f.a, "a1", "a-cp-1", server.Controlplane, "v1.14.5", server.MachineStageRunning, true, 3*time.Minute),
			machine(f.a, "a2", "a-w-1", server.Worker, "v1.14.5", server.MachineStageBooting, false, time.Minute),
		},
		Health: server.ClusterHealth{Status: server.HealthStatusHealthy},
	}
	obsA.Changes = []server.Change{{MachineId: ptr(f.machines["a-cp-1"]), ObservedAt: t0.Add(time.Minute), Path: "machine.install.image", Kind: server.Modified,
		Before: clearValue("ghcr.io/siderolabs/installer:v1.14.4"), After: clearValue("ghcr.io/siderolabs/installer:v1.14.5")}}
	if err := h.srv.Observe(f.a.Id, obsA); err != nil {
		t.Fatal(err)
	}
	// a's agent runs in the manage mode; the others observe.
	if err := h.srv.SetAgentMode(f.a.Id, true, true); err != nil {
		t.Fatal(err)
	}

	obsC := memory.Observation{
		Machines: []memory.ObservedMachine{
			machine(f.c, "c1", "c-cp-1", server.Controlplane, "v1.13.12", server.MachineStageRunning, true, 2*time.Minute),
			machine(f.c, "c2", "c-cp-2", server.Controlplane, "v1.14.5", server.MachineStageRunning, true, 5*time.Minute),
			machine(f.c, "c3", "c-w-1", server.Worker, "v1.14.5", server.MachineStageUpgrading, true, 4*time.Minute),
			machine(f.c, "c4", "c-w-2", server.Worker, "v1.14.5", server.MachineStageRunning, true, 6*time.Minute),
		},
		Health: server.ClusterHealth{Status: server.HealthStatusDegraded},
	}
	m := f.machines
	obsC.Changes = []server.Change{
		{MachineId: ptr(m["c-cp-1"]), ObservedAt: t0.Add(3 * time.Minute), Path: "machine.kubelet.image", Kind: server.Added,
			After: clearValue("ghcr.io/siderolabs/kubelet:v1.35.1")},
		{ObservedAt: t0.Add(2 * time.Minute), Path: "cluster.network.cni.name", Kind: server.Removed, Before: clearValue("flannel")},
	}
	if err := h.srv.Observe(f.c.Id, obsC); err != nil {
		t.Fatal(err)
	}

	user := func(issuer, subject, name string, disabled bool) client.User {
		resp, err := h.c.CreateUserWithResponse(ctx, nil, client.UserCreate{Issuer: issuer, Subject: subject, DisplayName: ptr(name), Disabled: disabled})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create user", resp.StatusCode(), http.StatusCreated, resp.Body)
		return *resp.JSON201
	}
	f.users.zed = user("https://a.example.test", "s-1", "Zed", false)
	f.users.amy = user("https://b.example.test", "s-2", "Amy", true)
	f.users.max = user("https://a.example.test", "s-3", "Max", false)

	// Their sign-ins, recent enough that the hub still believes their
	// groups. Amy is disabled: her groups are listed and count nobody. ops
	// counts 2, dev and qa 1, eng 0; the latest sign-in of ops is Max's.
	now := time.Now().UTC().Truncate(time.Second)
	for _, si := range []struct {
		id     string
		groups []string
		at     time.Time
	}{
		{f.users.zed.Id, []string{"ops", "dev"}, now.Add(-3 * time.Minute)},
		{f.users.amy.Id, []string{"ops", "eng"}, now.Add(-2 * time.Minute)},
		{f.users.max.Id, []string{"qa", "ops"}, now.Add(-time.Minute)},
	} {
		if err := h.srv.SignIn(si.id, si.groups, si.at); err != nil {
			t.Fatal(err)
		}
	}

	for _, b := range []client.RoleBindingCreate{
		{Subject: client.Subject{Kind: client.SubjectKindGroup, Id: "g1"}, Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}},
		{Subject: client.Subject{Kind: client.SubjectKindUser, Id: f.users.zed.Id}, Role: client.Admin, Scope: client.ScopeFleet, ClusterIds: []string{}},
		{Subject: client.Subject{Kind: client.SubjectKindGroup, Id: "g2"}, Role: client.Operator, Scope: client.ScopeClusters, ClusterIds: []string{f.c.Id}},
	} {
		resp, err := h.c.CreateRoleBindingWithResponse(ctx, nil, b)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create role binding", resp.StatusCode(), http.StatusCreated, resp.Body)
	}

	for _, tk := range []client.TokenCreate{
		{Description: "one", Role: client.Viewer, Scope: client.ScopeFleet, ClusterIds: []string{}, ExpiresAt: later(10 * 24 * time.Hour)},
		{Description: "two", Role: client.Admin, Scope: client.ScopeClusters, ClusterIds: []string{f.a.Id}, ExpiresAt: later(5 * 24 * time.Hour)},
		{Description: "three", Role: client.Operator, Scope: client.ScopeFleet, ClusterIds: []string{}, ExpiresAt: later(20 * 24 * time.Hour)},
	} {
		resp, err := h.c.CreateTokenWithResponse(ctx, nil, tk)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create token", resp.StatusCode(), http.StatusCreated, resp.Body)
	}

	for _, cl := range []client.Cluster{f.a, f.b} {
		resp, err := h.c.RefreshClusterWithResponse(ctx, cl.Id, nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "refresh", resp.StatusCode(), http.StatusAccepted, resp.Body)
		waitOperation(t, h, *resp.JSON202)
	}

	// One failed call, for the outcome filter of the audit log.
	resp, err := h.c.DeleteClusterWithResponse(ctx, "cl-none")
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "delete an unknown cluster", resp.StatusCode(), http.StatusNotFound, resp.Body)

	audit, err := h.c.ListAuditEventsWithResponse(ctx, &client.ListAuditEventsParams{ResourceId: &[]string{f.users.max.Id}})
	if err != nil {
		t.Fatal(err)
	}
	if len(audit.JSON200.Items) != 1 {
		t.Fatalf("audit entries for the createUser of max: %s", audit.Body)
	}
	f.maxCreated = audit.JSON200.Items[0].Time
	// Apply requests of d: two canceled, then one pending.
	if r, err := h.c.CreateClusterIntentWithResponse(ctx, f.d.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)}); err != nil || r.JSON201 == nil {
		t.Fatalf("intent of d: %v", err)
	}
	allowApply(t, h, f.d)
	// Agent updates of d, before its apply requests (neither is made while
	// one of the other is open): two refused, then one done.
	imgs, err := h.c.GetAgentImagesWithResponse(ctx)
	if err != nil || imgs.JSON200 == nil || imgs.JSON200.AgentManageImage == nil {
		t.Fatalf("the hub's images: %v", err)
	}
	if err := h.srv.SayAgentImage(f.d.Id, agentimage.Repository(*imgs.JSON200.AgentManageImage)+":older@sha256:"+strings.Repeat("0", 64)); err != nil {
		t.Fatal(err)
	}
	for i := range 3 {
		r, err := h.c.CreateAgentUpdateWithResponse(ctx, f.d.Id, nil)
		if err != nil || r.JSON201 == nil {
			t.Fatalf("agent update of d: %v %s", err, r.Body)
		}
		if i < 2 {
			if err := h.srv.ReportAgentUpdate(r.JSON201.Id, "noRight"); err != nil {
				t.Fatal(err)
			}
			continue
		}
		if err := h.srv.ReportAgentUpdate(r.JSON201.Id, ""); err != nil {
			t.Fatal(err)
		}
		if err := h.srv.SayAgentImage(f.d.Id, *imgs.JSON200.AgentManageImage); err != nil {
			t.Fatal(err)
		}
	}
	// Upgrade requests of a, whose agent manages: two canceled, then one
	// pending.
	allowApply(t, h, f.a)
	for range 3 {
		upgradeCheckOf(t, h, f.a.Id)
	}
	for i := range 3 {
		r := upgradeRequestOf(t, h, f.a.Id)
		if i < 2 {
			if c, err := h.c.CancelUpgradeRequestWithResponse(ctx, f.a.Id, r.Id); err != nil || c.StatusCode() != http.StatusOK {
				t.Fatalf("cancel: %v", err)
			}
		}
	}
	for i := range 3 {
		r := newApplyRequest(t, h, f.d.Id, 1)
		if i < 2 {
			if c, err := h.c.CancelApplyRequestWithResponse(ctx, f.d.Id, r.Id); err != nil || c.StatusCode() != http.StatusOK {
				t.Fatalf("cancel: %v", err)
			}
		}
	}

	return f
}

// tkey renders a time so that the order of the strings is the order of the
// times.
func tkey(t time.Time) string { return t.UTC().Format("2006-01-02T15:04:05.000000000Z") }

func str(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// ---------------------------------------------------------------------------
// The lists

func clusterListSpec(h *harness, f *listFixture) listSpec[client.Cluster, client.ListClustersParams] {
	ctx := context.Background()
	label := func(s string) *client.LabelSelector { l := client.LabelSelector(s); return &l }
	versions := func(c client.Cluster) []string {
		if c.Observed == nil {
			return nil
		}
		return c.Observed.TalosVersions
	}
	health := func(c client.Cluster) client.HealthStatus {
		if c.Observed == nil {
			return client.HealthStatusUnknown
		}
		return c.Observed.Health
	}
	type P = client.ListClustersParams
	return listSpec[client.Cluster, P]{
		list: func(p *P) (listPage[client.Cluster], error) {
			r, err := h.c.ListClustersWithResponse(ctx, p)
			if err != nil {
				return listPage[client.Cluster]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.Cluster]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.Cluster]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.ClusterSort(sort))
			}
		},
		id:          func(c client.Cluster) string { return c.Id },
		defaultSort: "name",
		sorts: map[string]func(client.Cluster) string{
			"name":      func(c client.Cluster) string { return c.Name },
			"createdAt": func(c client.Cluster) string { return tkey(c.CreatedAt) },
		},
		search:     func(p *P, q string) { p.Q = &q },
		searchMany: "prod",
		filters: []filterSpec[client.Cluster, P]{
			{name: "name", set: func(p *P) { p.Name = &[]string{"list-b", "list-d"} },
				match: func(c client.Cluster) bool { return c.Name == "list-b" || c.Name == "list-d" },
				none:  func(p *P) { p.Name = &[]string{"no-such-cluster"} }},
			{name: "label key=value", set: func(p *P) { p.Label = label("env=prod") },
				match: func(c client.Cluster) bool { return c.Labels != nil && (*c.Labels)["env"] == "prod" },
				none:  func(p *P) { p.Label = label("env=staging") }},
			{name: "label key, and key=value", set: func(p *P) { p.Label = label("tier,env=prod") },
				match: func(c client.Cluster) bool {
					_, ok := (*c.Labels)["tier"]
					return ok && (*c.Labels)["env"] == "prod"
				},
				none: func(p *P) { p.Label = label("tier,env=dev") }},
			{name: "attachmentState", set: func(p *P) { p.AttachmentState = &[]client.AttachmentState{client.AttachmentStatePending} },
				match: func(c client.Cluster) bool { return c.Attachment.State == client.AttachmentStatePending },
				none:  func(p *P) { p.AttachmentState = &[]client.AttachmentState{client.AttachmentStateDisconnected} }},
			{name: "health", set: func(p *P) { p.Health = &[]client.HealthStatus{client.HealthStatusDegraded, client.HealthStatusHealthy} },
				match: func(c client.Cluster) bool {
					h := health(c)
					return h == client.HealthStatusDegraded || h == client.HealthStatusHealthy
				},
				none: func(p *P) { p.Health = &[]client.HealthStatus{client.HealthStatusUnhealthy} }},
			{name: "health unknown", set: func(p *P) { p.Health = &[]client.HealthStatus{client.HealthStatusUnknown} },
				match: func(c client.Cluster) bool { return health(c) == client.HealthStatusUnknown }},
			{name: "talosVersion", set: func(p *P) { p.TalosVersion = &[]string{"v1.13.12"} },
				match: func(c client.Cluster) bool { return slices.Contains(versions(c), "v1.13.12") },
				none:  func(p *P) { p.TalosVersion = &[]string{"v0.0.1"} }},
			{name: "mode manage", set: func(p *P) { p.Mode = &[]client.AgentMode{client.Manage} },
				match: func(c client.Cluster) bool { return c.Attachment.Mode == client.Manage }},
			{name: "mode observe", set: func(p *P) { p.Mode = &[]client.AgentMode{client.Observe} },
				match: func(c client.Cluster) bool { return c.Attachment.Mode == client.Observe }},
			// q: a part of what the row shows, ignoring case.
			{name: "q, a part of the name in another case", set: func(p *P) { p.Q = ptr("LIST-C") },
				match: func(c client.Cluster) bool { return c.Name == "list-c" },
				none:  func(p *P) { p.Q = ptr("list-z") }},
			{name: "q, a label as key=value", set: func(p *P) { p.Q = ptr("env=PROD") },
				match: func(c client.Cluster) bool { return c.Labels != nil && (*c.Labels)["env"] == "prod" }},
			{name: "q, two words both found in different fields", set: func(p *P) { p.Q = ptr("list 1.13") },
				match: func(c client.Cluster) bool { return slices.Contains(versions(c), "v1.13.12") },
				none:  func(p *P) { p.Q = ptr("list-a 1.13") }},
			{name: "q, the mode", set: func(p *P) { p.Q = ptr("manage") },
				match: func(c client.Cluster) bool { return c.Attachment.Mode == client.Manage }},
			{name: "q with another filter", set: func(p *P) { p.Q = ptr("1.14"); p.Label = label("tier") },
				match: func(c client.Cluster) bool {
					_, ok := (*c.Labels)["tier"]
					return ok && slices.Contains(versions(c), "v1.14.5")
				},
				none: func(p *P) { p.Q = ptr("1.14"); p.Label = label("env=dev") }},
		},
	}
}

func joinTokenListSpec(h *harness, f *listFixture) listSpec[client.JoinToken, client.ListJoinTokensParams] {
	ctx := context.Background()
	type P = client.ListJoinTokensParams
	in := func(cluster string) func(p *P) (listPage[client.JoinToken], error) {
		return func(p *P) (listPage[client.JoinToken], error) {
			r, err := h.c.ListJoinTokensWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.JoinToken]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.JoinToken]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.JoinToken]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	state := func(s client.JoinTokenState) func(client.JoinToken) bool {
		return func(t client.JoinToken) bool { return t.State == s }
	}
	return listSpec[client.JoinToken, P]{
		list:      in(f.d.Id),
		listOther: in(f.a.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.JoinTokenSort(sort))
			}
		},
		id:          func(t client.JoinToken) string { return t.Id },
		defaultSort: "createdAt",
		sorts: map[string]func(client.JoinToken) string{
			"createdAt": func(t client.JoinToken) string { return tkey(t.CreatedAt) },
			"expiresAt": func(t client.JoinToken) string { return tkey(t.ExpiresAt) },
		},
		filters: []filterSpec[client.JoinToken, P]{
			{name: "state used", set: func(p *P) { p.State = &[]client.JoinTokenState{client.Used} }, match: state(client.Used),
				none: func(p *P) { p.State = &[]client.JoinTokenState{client.Expired} }},
			{name: "state active", set: func(p *P) { p.State = &[]client.JoinTokenState{client.Active} }, match: state(client.Active)},
		},
	}
}

func attachLinkListSpec(h *harness, f *listFixture) listSpec[client.AttachLink, client.ListAttachLinksParams] {
	ctx := context.Background()
	type P = client.ListAttachLinksParams
	in := func(cluster string) func(p *P) (listPage[client.AttachLink], error) {
		return func(p *P) (listPage[client.AttachLink], error) {
			r, err := h.c.ListAttachLinksWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.AttachLink]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.AttachLink]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.AttachLink]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	state := func(s client.AttachLinkState) func(client.AttachLink) bool {
		return func(l client.AttachLink) bool { return l.State == s }
	}
	return listSpec[client.AttachLink, P]{
		list:      in(f.d.Id),
		listOther: in(f.a.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.AttachLinkSort(sort))
			}
		},
		id:          func(l client.AttachLink) string { return l.Id },
		defaultSort: "createdAt",
		sorts: map[string]func(client.AttachLink) string{
			"createdAt": func(l client.AttachLink) string { return tkey(l.CreatedAt) },
			"expiresAt": func(l client.AttachLink) string { return tkey(l.ExpiresAt) },
		},
		filters: []filterSpec[client.AttachLink, P]{
			{name: "state used", set: func(p *P) { p.State = &[]client.AttachLinkState{client.AttachLinkUsed} }, match: state(client.AttachLinkUsed),
				none: func(p *P) { p.State = &[]client.AttachLinkState{client.AttachLinkExpired} }},
			{name: "state active", set: func(p *P) { p.State = &[]client.AttachLinkState{client.AttachLinkActive} }, match: state(client.AttachLinkActive)},
		},
	}
}

// machineSorts and machineFilters are shared by the fleet-wide and the
// per-cluster machine lists, which take the same filters.
var machineSorts = map[string]func(client.Machine) string{
	"hostname":   func(m client.Machine) string { return m.Hostname },
	"lastSeenAt": func(m client.Machine) string { return tkey(m.LastSeenAt) },
}

func machineListSpec(h *harness, f *listFixture) listSpec[client.Machine, client.ListMachinesParams] {
	ctx := context.Background()
	type P = client.ListMachinesParams
	return listSpec[client.Machine, P]{
		list: func(p *P) (listPage[client.Machine], error) {
			r, err := h.c.ListMachinesWithResponse(ctx, p)
			if err != nil {
				return listPage[client.Machine]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.Machine]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.Machine]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.MachineSort(sort))
			}
		},
		id:          func(m client.Machine) string { return m.Id },
		defaultSort: "hostname",
		sorts:       machineSorts,
		search:      func(p *P, q string) { p.Q = &q },
		searchMany:  "cp",
		filters: []filterSpec[client.Machine, P]{
			{name: "hostname", set: func(p *P) { p.Hostname = &[]string{"a-w-1", "c-w-2"} },
				match: func(m client.Machine) bool { return m.Hostname == "a-w-1" || m.Hostname == "c-w-2" },
				none:  func(p *P) { p.Hostname = &[]string{"zz"} }},
			{name: "role", set: func(p *P) { p.Role = &[]client.MachineRole{client.Worker} },
				match: func(m client.Machine) bool { return m.Role == client.Worker }},
			{name: "stage", set: func(p *P) { p.Stage = &[]client.MachineStage{client.MachineStageBooting, client.MachineStageUpgrading} },
				match: func(m client.Machine) bool {
					return m.Stage == client.MachineStageBooting || m.Stage == client.MachineStageUpgrading
				},
				none: func(p *P) { p.Stage = &[]client.MachineStage{client.MachineStageMaintenance} }},
			{name: "ready false", set: func(p *P) { p.Ready = ptr(false) }, match: func(m client.Machine) bool { return !m.Ready }},
			{name: "ready true", set: func(p *P) { p.Ready = ptr(true) }, match: func(m client.Machine) bool { return m.Ready }},
			{name: "talosVersion", set: func(p *P) { p.TalosVersion = &[]string{"v1.13.12"} },
				match: func(m client.Machine) bool { return m.Versions.Talos == "v1.13.12" },
				none:  func(p *P) { p.TalosVersion = &[]string{"v0.0.1"} }},
			{name: "clusterId", set: func(p *P) { p.ClusterId = &[]string{f.c.Id} },
				match: func(m client.Machine) bool { return m.ClusterId == f.c.Id },
				none:  func(p *P) { p.ClusterId = &[]string{"cl-none"} }},
			{name: "q, a part of the hostname in another case", set: func(p *P) { p.Q = ptr("CP") },
				match: func(m client.Machine) bool { return strings.Contains(m.Hostname, "cp") },
				none:  func(p *P) { p.Q = ptr("zz") }},
			{name: "q, the cluster's name and the role", set: func(p *P) { p.Q = ptr("list-c worker") },
				match: func(m client.Machine) bool { return m.ClusterId == f.c.Id && m.Role == client.Worker }},
			{name: "q, not ready", set: func(p *P) { p.Q = ptr("not ready") },
				match: func(m client.Machine) bool { return !m.Ready }},
			{name: "q with another filter", set: func(p *P) { p.Q = ptr("1.14"); p.Role = &[]client.MachineRole{client.Controlplane} },
				match: func(m client.Machine) bool { return m.Versions.Talos == "v1.14.5" && m.Role == client.Controlplane },
				none:  func(p *P) { p.Q = ptr("1.13"); p.Role = &[]client.MachineRole{client.Worker} }},
		},
	}
}

func clusterMachineListSpec(h *harness, f *listFixture) listSpec[client.Machine, client.ListClusterMachinesParams] {
	ctx := context.Background()
	type P = client.ListClusterMachinesParams
	in := func(cluster string) func(p *P) (listPage[client.Machine], error) {
		return func(p *P) (listPage[client.Machine], error) {
			r, err := h.c.ListClusterMachinesWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.Machine]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.Machine]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.Machine]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	// Every machine of list-c is ready: that filter keeps everything with
	// one value and nothing with the other.
	return listSpec[client.Machine, P]{
		list:      in(f.c.Id),
		listOther: in(f.a.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.MachineSort(sort))
			}
		},
		id:          func(m client.Machine) string { return m.Id },
		defaultSort: "hostname",
		sorts:       machineSorts,
		search:      func(p *P, q string) { p.Q = &q },
		searchMany:  "cp",
		filters: []filterSpec[client.Machine, P]{
			{name: "hostname", set: func(p *P) { p.Hostname = &[]string{"c-w-2"} },
				match: func(m client.Machine) bool { return m.Hostname == "c-w-2" },
				none:  func(p *P) { p.Hostname = &[]string{"a-w-1"} }},
			{name: "role", set: func(p *P) { p.Role = &[]client.MachineRole{client.Worker} },
				match: func(m client.Machine) bool { return m.Role == client.Worker }},
			{name: "stage", set: func(p *P) { p.Stage = &[]client.MachineStage{client.MachineStageUpgrading} },
				match: func(m client.Machine) bool { return m.Stage == client.MachineStageUpgrading },
				none:  func(p *P) { p.Stage = &[]client.MachineStage{client.MachineStageBooting} }},
			{name: "ready", set: func(p *P) { p.Ready = ptr(true) }, match: func(m client.Machine) bool { return m.Ready }, allMatch: true,
				none: func(p *P) { p.Ready = ptr(false) }},
			{name: "talosVersion", set: func(p *P) { p.TalosVersion = &[]string{"v1.13.12"} },
				match: func(m client.Machine) bool { return m.Versions.Talos == "v1.13.12" },
				none:  func(p *P) { p.TalosVersion = &[]string{"v0.0.1"} }},
			{name: "q, a part of the hostname in another case", set: func(p *P) { p.Q = ptr("CP") },
				match: func(m client.Machine) bool { return strings.Contains(m.Hostname, "cp") },
				none:  func(p *P) { p.Q = ptr("a-cp") }},
			{name: "q, two words", set: func(p *P) { p.Q = ptr("w upgrading") },
				match: func(m client.Machine) bool { return m.Stage == client.MachineStageUpgrading }},
		},
	}
}

// fixtureIntent is the intent of list-c: position, path and document
// orders all differ.
const fixtureIntent = `machine:
  sysctls:
    vm.b: "1"
  certSANs: [x.example]
  kubelet:
    extraArgs:
      a-arg: "1"
---
apiVersion: v1alpha1
kind: KubeletConfig
extraArgs:
  max-pods: "200"
`

func intentPathListSpec(t *testing.T, h *harness, f *listFixture) listSpec[client.IntentPathSummary, client.ListIntentPathsParams] {
	ctx := context.Background()
	type P = client.ListIntentPathsParams
	resp, err := h.c.CreateClusterIntentWithResponse(ctx, f.c.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(fixtureIntent)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create intent", resp.StatusCode(), http.StatusCreated, resp.Body)
	in := func(cluster string) func(p *P) (listPage[client.IntentPathSummary], error) {
		return func(p *P) (listPage[client.IntentPathSummary], error) {
			r, err := h.c.ListIntentPathsWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.IntentPathSummary]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.IntentPathSummary]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.IntentPathSummary]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	position := func(s client.IntentPathSummary) string { return fmt.Sprintf("%010d", s.Position) }
	// Nothing reports against an intent yet, so no path has a machine in
	// any state: the state filter can only keep nothing.
	return listSpec[client.IntentPathSummary, P]{
		list:      in(f.c.Id),
		listOther: in(f.a.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.IntentPathSort(sort))
			}
		},
		id:          position,
		defaultSort: "position",
		sorts: map[string]func(client.IntentPathSummary) string{
			"position": position,
			"path":     func(s client.IntentPathSummary) string { return s.Path },
		},
		filters: []filterSpec[client.IntentPathSummary, P]{
			{name: "document", set: func(p *P) { p.Document = &[]string{"KubeletConfig"} },
				match: func(s client.IntentPathSummary) bool { return s.Document == "KubeletConfig" },
				none:  func(p *P) { p.Document = &[]string{"NoSuchConfig"} }},
			{name: "pathPrefix", set: func(p *P) { p.PathPrefix = ptr("machine.") },
				match: func(s client.IntentPathSummary) bool { return strings.HasPrefix(s.Path, "machine.") },
				none:  func(p *P) { p.PathPrefix = ptr("nothing.") }},
			{name: "state", none: func(p *P) { p.State = &[]client.IntentPathState{client.IntentDiffers, client.IntentMatches} }},
		},
	}
}

func intentVersionListSpec(t *testing.T, h *harness, f *listFixture) listSpec[client.ClusterIntentVersion, client.ListClusterIntentVersionsParams] {
	ctx := context.Background()
	type P = client.ListClusterIntentVersionsParams
	// Three versions of a's intent: created, replaced, replaced back.
	resp, err := h.c.CreateClusterIntentWithResponse(ctx, f.a.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create intent", resp.StatusCode(), http.StatusCreated, resp.Body)
	etag := resp.JSON201.Etag
	for _, text := range []string{intentV2, intentV1} {
		r, err := h.c.ReplaceClusterIntentWithResponse(ctx, f.a.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(etag)}, client.ClusterIntentReplace{Patches: ptr(text)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "replace intent", r.StatusCode(), http.StatusOK, r.Body)
		etag = r.JSON200.Etag
	}
	in := func(cluster string) func(p *P) (listPage[client.ClusterIntentVersion], error) {
		return func(p *P) (listPage[client.ClusterIntentVersion], error) {
			r, err := h.c.ListClusterIntentVersionsWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.ClusterIntentVersion]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.ClusterIntentVersion]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.ClusterIntentVersion]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	version := func(v client.ClusterIntentVersion) string { return fmt.Sprintf("%020d", v.Version) }
	return listSpec[client.ClusterIntentVersion, P]{
		list:      in(f.a.Id),
		listOther: in(f.b.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.IntentVersionSort(sort))
			}
		},
		id:          version,
		defaultSort: "-version",
		sorts:       map[string]func(client.ClusterIntentVersion) string{"version": version},
	}
}

// layerOrder is the key of the order layers take effect in: rank, then
// position.
func layerOrder(l client.IntentLayer) string {
	kind, _ := l.Target.Discriminator()
	rank := map[string]int{"role": 1, "labels": 2, "machine": 3}[kind]
	return fmt.Sprintf("%d/%011d", rank, int64(l.Position)+1<<31)
}

// intentLayerListSpec lists the layers of b's intent.
func intentLayerListSpec(t *testing.T, h *harness, f *listFixture) listSpec[client.IntentLayer, client.ListIntentLayersParams] {
	ctx := context.Background()
	type P = client.ListIntentLayersParams
	emptyIntent(t, h, f.b.Id)
	for i, target := range []client.IntentLayerTarget{
		labelsTarget(t, map[string]string{"zone": "a"}), roleTarget(t, client.Worker), roleTarget(t, client.Controlplane), labelsTarget(t, map[string]string{"zone": "b"}),
	} {
		newLayer(t, h, f.b.Id, client.IntentLayerWrite{Target: target, Patches: layerText(fmt.Sprint("list", i)), Position: ptr(int32(i))})
	}
	in := func(cluster string) func(p *P) (listPage[client.IntentLayer], error) {
		return func(p *P) (listPage[client.IntentLayer], error) {
			r, err := h.c.ListIntentLayersWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.IntentLayer]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.IntentLayer]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.IntentLayer]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	return listSpec[client.IntentLayer, P]{
		list:      in(f.b.Id),
		listOther: in(f.d.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.IntentLayerSort(sort))
			}
		},
		id:          func(l client.IntentLayer) string { return l.Id },
		defaultSort: "order",
		sorts:       map[string]func(client.IntentLayer) string{"order": layerOrder},
	}
}

func intentReportListSpec(h *harness, f *listFixture) listSpec[client.IntentReport, client.ListIntentReportsParams] {
	ctx := context.Background()
	type P = client.ListIntentReportsParams
	in := func(cluster string) func(p *P) (listPage[client.IntentReport], error) {
		return func(p *P) (listPage[client.IntentReport], error) {
			r, err := h.c.ListIntentReportsWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.IntentReport]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.IntentReport]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.IntentReport]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	// Nothing reports against an intent yet: every report is "none", has no
	// entries and no time, so the sort by reportedAt cannot be told apart
	// from the order of ids here, and the path and state filters keep
	// nothing. They are checked when the agent's reports come.
	return listSpec[client.IntentReport, P]{
		list:      in(f.c.Id),
		listOther: in(f.a.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.IntentReportSort(sort))
			}
		},
		id:          func(r client.IntentReport) string { return r.MachineId },
		defaultSort: "hostname",
		sorts:       map[string]func(client.IntentReport) string{"hostname": func(r client.IntentReport) string { return r.Hostname }},
		filters: []filterSpec[client.IntentReport, P]{
			{name: "machineId", set: func(p *P) { p.MachineId = &[]string{f.machines["c-w-1"]} },
				match: func(r client.IntentReport) bool { return r.MachineId == f.machines["c-w-1"] },
				none:  func(p *P) { p.MachineId = &[]string{"mc-none"} }},
			{name: "comparison", set: func(p *P) { p.Comparison = &[]client.IntentComparison{client.None} },
				match: func(r client.IntentReport) bool { return r.Comparison == client.None }, allMatch: true,
				none: func(p *P) { p.Comparison = &[]client.IntentComparison{client.Current, client.Outdated} }},
			{name: "path", none: func(p *P) { p.Path = &[]string{"machine.certSANs"} }},
			{name: "state", none: func(p *P) { p.State = &[]client.IntentPathState{client.IntentDiffers} }},
		},
	}
}

func changeListSpec(h *harness, f *listFixture) listSpec[client.Change, client.ListChangesParams] {
	ctx := context.Background()
	type P = client.ListChangesParams
	at := f.t0.Add(2 * time.Minute)
	return listSpec[client.Change, P]{
		list: func(p *P) (listPage[client.Change], error) {
			r, err := h.c.ListChangesWithResponse(ctx, p)
			if err != nil {
				return listPage[client.Change]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.Change]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.Change]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.ChangeSort(sort))
			}
		},
		id:          func(c client.Change) string { return c.Id },
		defaultSort: "-observedAt",
		sorts:       map[string]func(client.Change) string{"observedAt": func(c client.Change) string { return tkey(c.ObservedAt) }},
		search:      func(p *P, q string) { p.Q = &q },
		searchMany:  "image",
		filters: []filterSpec[client.Change, P]{
			{name: "clusterId", set: func(p *P) { p.ClusterId = &[]string{f.a.Id} },
				match: func(c client.Change) bool { return c.ClusterId == f.a.Id },
				none:  func(p *P) { p.ClusterId = &[]string{"cl-none"} }},
			{name: "machineId", set: func(p *P) { p.MachineId = &[]string{f.machines["c-cp-1"]} },
				match: func(c client.Change) bool { return str(c.MachineId) == f.machines["c-cp-1"] },
				none:  func(p *P) { p.MachineId = &[]string{"mc-none"} }},
			{name: "kind", set: func(p *P) { p.Kind = &[]client.ChangeKind{client.Added, client.Removed} },
				match: func(c client.Change) bool { return c.Kind == client.Added || c.Kind == client.Removed }},
			{name: "pathPrefix", set: func(p *P) { p.PathPrefix = ptr("machine.") },
				match: func(c client.Change) bool { return strings.HasPrefix(c.Path, "machine.") },
				none:  func(p *P) { p.PathPrefix = ptr("zz") }},
			{name: "since", set: func(p *P) { p.Since = ptr(at) },
				match: func(c client.Change) bool { return !c.ObservedAt.Before(at) },
				none:  func(p *P) { p.Since = ptr(f.t0.Add(time.Hour)) }},
			{name: "until", set: func(p *P) { p.Until = ptr(at) },
				match: func(c client.Change) bool { return c.ObservedAt.Before(at) },
				none:  func(p *P) { p.Until = ptr(f.t0) }},
			{name: "q, a part of the path in another case", set: func(p *P) { p.Q = ptr("KUBELET") },
				match: func(c client.Change) bool { return c.Path == "machine.kubelet.image" },
				none:  func(p *P) { p.Q = ptr("etcd") }},
			{name: "q, the cluster's name", set: func(p *P) { p.Q = ptr("list-c") },
				match: func(c client.Change) bool { return c.ClusterId == f.c.Id }},
			{name: "q, two words", set: func(p *P) { p.Q = ptr("image list-a") },
				match: func(c client.Change) bool { return c.ClusterId == f.a.Id },
				none:  func(p *P) { p.Q = ptr("cni list-a") }},
			{name: "q with another filter", set: func(p *P) { p.Q = ptr("image"); p.Kind = &[]client.ChangeKind{client.Added} },
				match: func(c client.Change) bool { return c.Kind == client.Added }},
		},
	}
}

func userListSpec(h *harness, f *listFixture) listSpec[client.User, client.ListUsersParams] {
	ctx := context.Background()
	type P = client.ListUsersParams
	return listSpec[client.User, P]{
		list: func(p *P) (listPage[client.User], error) {
			r, err := h.c.ListUsersWithResponse(ctx, p)
			if err != nil {
				return listPage[client.User]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.User]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.User]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.UserSort(sort))
			}
		},
		id:          func(u client.User) string { return u.Id },
		defaultSort: "createdAt",
		sorts: map[string]func(client.User) string{
			"displayName": func(u client.User) string { return str(u.DisplayName) },
			"createdAt":   func(u client.User) string { return tkey(u.CreatedAt) },
		},
		search:     func(p *P, q string) { p.Q = &q },
		searchMany: "a.example",
		filters: []filterSpec[client.User, P]{
			{name: "issuer", set: func(p *P) { p.Issuer = &[]string{"https://b.example.test"} },
				match: func(u client.User) bool { return u.Issuer == "https://b.example.test" },
				none:  func(p *P) { p.Issuer = &[]string{"https://c.example.test"} }},
			{name: "subject", set: func(p *P) { p.Subject = &[]string{"s-3", "s-1"} },
				match: func(u client.User) bool { return u.Subject == "s-3" || u.Subject == "s-1" },
				none:  func(p *P) { p.Subject = &[]string{"s-9"} }},
			{name: "disabled true", set: func(p *P) { p.Disabled = ptr(true) }, match: func(u client.User) bool { return u.Disabled }},
			{name: "disabled false", set: func(p *P) { p.Disabled = ptr(false) }, match: func(u client.User) bool { return !u.Disabled }},
			{name: "q, a part of the name in another case", set: func(p *P) { p.Q = ptr("AMY") },
				match: func(u client.User) bool { return str(u.DisplayName) == "Amy" },
				none:  func(p *P) { p.Q = ptr("bob") }},
			{name: "q, the state", set: func(p *P) { p.Q = ptr("disabled") },
				match: func(u client.User) bool { return u.Disabled }},
			{name: "q, two words", set: func(p *P) { p.Q = ptr("a.example max") },
				match: func(u client.User) bool { return str(u.DisplayName) == "Max" }},
			{name: "q with another filter", set: func(p *P) { p.Q = ptr("example"); p.Disabled = ptr(false) },
				match: func(u client.User) bool { return !u.Disabled }},
		},
	}
}

func groupListSpec(h *harness) listSpec[client.Group, client.ListGroupsParams] {
	ctx := context.Background()
	type P = client.ListGroupsParams
	return listSpec[client.Group, P]{
		list: func(p *P) (listPage[client.Group], error) {
			r, err := h.c.ListGroupsWithResponse(ctx, p)
			if err != nil {
				return listPage[client.Group]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.Group]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.Group]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.GroupSort(sort))
			}
		},
		id:          func(g client.Group) string { return g.Name },
		defaultSort: "name",
		sorts: map[string]func(client.Group) string{
			"name":         func(g client.Group) string { return g.Name },
			"users":        func(g client.Group) string { return fmt.Sprintf("%010d", g.Users) },
			"lastSignInAt": func(g client.Group) string { return tkey(g.LastSignInAt) },
		},
		search:     func(p *P, q string) { p.Q = &q },
		searchMany: "e",
		filters: []filterSpec[client.Group, P]{
			{name: "namePrefix", set: func(p *P) { p.NamePrefix = ptr("e") },
				match: func(g client.Group) bool { return strings.HasPrefix(g.Name, "e") },
				none:  func(p *P) { p.NamePrefix = ptr("zz") }},
			{name: "q, a part of the name in another case", set: func(p *P) { p.Q = ptr("E") },
				match: func(g client.Group) bool { return strings.Contains(g.Name, "e") },
				none:  func(p *P) { p.Q = ptr("x") }},
			{name: "q with another filter", set: func(p *P) { p.Q = ptr("e"); p.NamePrefix = ptr("d") },
				match: func(g client.Group) bool { return g.Name == "dev" }},
		},
	}
}

func roleBindingListSpec(h *harness, f *listFixture) listSpec[client.RoleBinding, client.ListRoleBindingsParams] {
	ctx := context.Background()
	type P = client.ListRoleBindingsParams
	// A fleet binding covers every cluster, so no cluster id matches nothing.
	return listSpec[client.RoleBinding, P]{
		list: func(p *P) (listPage[client.RoleBinding], error) {
			r, err := h.c.ListRoleBindingsWithResponse(ctx, p)
			if err != nil {
				return listPage[client.RoleBinding]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.RoleBinding]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.RoleBinding]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.RoleBindingSort(sort))
			}
		},
		id:          func(b client.RoleBinding) string { return b.Id },
		defaultSort: "createdAt",
		sorts:       map[string]func(client.RoleBinding) string{"createdAt": func(b client.RoleBinding) string { return tkey(b.CreatedAt) }},
		search:      func(p *P, q string) { p.Q = &q },
		searchMany:  "group",
		filters: []filterSpec[client.RoleBinding, P]{
			{name: "subjectKind", set: func(p *P) { p.SubjectKind = &[]client.SubjectKind{client.SubjectKindUser} },
				match: func(b client.RoleBinding) bool { return b.Subject.Kind == client.SubjectKindUser }},
			{name: "subjectId", set: func(p *P) { p.SubjectId = &[]string{"g2"} },
				match: func(b client.RoleBinding) bool { return b.Subject.Id == "g2" },
				none:  func(p *P) { p.SubjectId = &[]string{"nobody"} }},
			{name: "role", set: func(p *P) { p.Role = &[]client.Role{client.Admin, client.Operator} },
				match: func(b client.RoleBinding) bool { return b.Role == client.Admin || b.Role == client.Operator }},
			{name: "clusterId covers", set: func(p *P) { p.ClusterId = &[]string{f.a.Id} },
				match: func(b client.RoleBinding) bool {
					return b.Scope == client.ScopeFleet || slices.Contains(b.ClusterIds, f.a.Id)
				}},
			{name: "q, a user's name in another case", set: func(p *P) { p.Q = ptr("ZED") },
				match: func(b client.RoleBinding) bool { return b.Subject.Id == f.users.zed.Id },
				none:  func(p *P) { p.Q = ptr("amy") }},
			{name: "q, the name of a cluster", set: func(p *P) { p.Q = ptr("list-c") },
				match: func(b client.RoleBinding) bool { return slices.Contains(b.ClusterIds, f.c.Id) }},
			{name: "q, two words", set: func(p *P) { p.Q = ptr("fleet group") },
				match: func(b client.RoleBinding) bool {
					return b.Scope == client.ScopeFleet && b.Subject.Kind == client.SubjectKindGroup
				}},
			{name: "q with another filter", set: func(p *P) { p.Q = ptr("fleet"); p.Role = &[]client.Role{client.Admin} },
				match: func(b client.RoleBinding) bool { return b.Scope == client.ScopeFleet && b.Role == client.Admin }},
		},
	}
}

func tokenListSpec(h *harness, f *listFixture) listSpec[client.Token, client.ListTokensParams] {
	ctx := context.Background()
	type P = client.ListTokensParams
	return listSpec[client.Token, P]{
		list: func(p *P) (listPage[client.Token], error) {
			r, err := h.c.ListTokensWithResponse(ctx, p)
			if err != nil {
				return listPage[client.Token]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.Token]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.Token]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.TokenSort(sort))
			}
		},
		id:          func(t client.Token) string { return t.Id },
		defaultSort: "createdAt",
		sorts: map[string]func(client.Token) string{
			"createdAt": func(t client.Token) string { return tkey(t.CreatedAt) },
			"expiresAt": func(t client.Token) string { return tkey(t.ExpiresAt) },
		},
		filters: []filterSpec[client.Token, P]{
			{name: "role", set: func(p *P) { p.Role = &[]client.Role{client.Admin} },
				match: func(t client.Token) bool { return t.Role == client.Admin }},
			{name: "role, two values", set: func(p *P) { p.Role = &[]client.Role{client.Viewer, client.Operator} },
				match: func(t client.Token) bool { return t.Role == client.Viewer || t.Role == client.Operator }},
			createdByFilter(h),
		},
	}
}

// createdByFilter: a token records who created it where there is sign-in;
// without it no value of createdBy matches.
func createdByFilter(h *harness) filterSpec[client.Token, client.ListTokensParams] {
	type P = client.ListTokensParams
	f := filterSpec[client.Token, P]{name: "createdBy", none: func(p *P) { p.CreatedBy = &[]string{"us-none"} }}
	if h.userID != "" {
		f.set = func(p *P) { p.CreatedBy = &[]string{h.userID, "us-none"} }
		f.match = func(t client.Token) bool { return t.CreatedBy != nil && *t.CreatedBy == h.userID }
		f.allMatch = true // the harness is one user, who created every token
	}
	return f
}

func auditListSpec(h *harness, f *listFixture) listSpec[client.AuditEvent, client.ListAuditEventsParams] {
	ctx := context.Background()
	type P = client.ListAuditEventsParams
	resource := func(e client.AuditEvent) (string, string) {
		if e.Resource == nil {
			return "", ""
		}
		return e.Resource.Type, str(e.Resource.Id)
	}
	return listSpec[client.AuditEvent, P]{
		list: func(p *P) (listPage[client.AuditEvent], error) {
			r, err := h.c.ListAuditEventsWithResponse(ctx, p)
			if err != nil {
				return listPage[client.AuditEvent]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.AuditEvent]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.AuditEvent]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.AuditEventSort(sort))
			}
		},
		id:          func(e client.AuditEvent) string { return e.Id },
		defaultSort: "-time",
		sorts:       map[string]func(client.AuditEvent) string{"time": func(e client.AuditEvent) string { return tkey(e.Time) }},
		search:      func(p *P, q string) { p.Q = &q },
		searchMany:  "createuser",
		filters: []filterSpec[client.AuditEvent, P]{
			{name: "action", set: func(p *P) { p.Action = &[]string{"createUser", "createToken"} },
				match: func(e client.AuditEvent) bool { return e.Action == "createUser" || e.Action == "createToken" },
				none:  func(p *P) { p.Action = &[]string{"signIn"} }},
			{name: "resourceType", set: func(p *P) { p.ResourceType = &[]string{"tokens"} },
				match: func(e client.AuditEvent) bool { typ, _ := resource(e); return typ == "tokens" },
				none:  func(p *P) { p.ResourceType = &[]string{"nothing"} }},
			{name: "resourceId", set: func(p *P) { p.ResourceId = &[]string{f.users.zed.Id} },
				match: func(e client.AuditEvent) bool { _, id := resource(e); return id == f.users.zed.Id },
				none:  func(p *P) { p.ResourceId = &[]string{"us-none"} }},
			{name: "outcome", set: func(p *P) { p.Outcome = &[]client.AuditOutcome{client.AuditOutcomeFailed} },
				match: func(e client.AuditEvent) bool { return e.Outcome == client.AuditOutcomeFailed },
				none:  func(p *P) { p.Outcome = &[]client.AuditOutcome{client.AuditOutcomeDenied} }},
			{name: "since", set: func(p *P) { p.Since = ptr(f.maxCreated) },
				match: func(e client.AuditEvent) bool { return !e.Time.Before(f.maxCreated) },
				none:  func(p *P) { p.Since = ptr(time.Now().Add(time.Hour)) }},
			{name: "until", set: func(p *P) { p.Until = ptr(f.maxCreated) },
				match: func(e client.AuditEvent) bool { return e.Time.Before(f.maxCreated) },
				none:  func(p *P) { p.Until = ptr(f.t0) }},
			actorIDFilter(h),
			{name: "q, a part of the action in another case", set: func(p *P) { p.Q = ptr("CREATEUSER") },
				match: func(e client.AuditEvent) bool { return e.Action == "createUser" },
				none:  func(p *P) { p.Q = ptr("no-such-action") }},
			{name: "q, an action that failed", set: func(p *P) { p.Q = ptr("deleteCluster failed") },
				match: func(e client.AuditEvent) bool {
					return e.Action == "deleteCluster" && e.Outcome == client.AuditOutcomeFailed
				}},
			{name: "q with another filter", set: func(p *P) { p.Q = ptr("user"); p.Action = &[]string{"createUser"} },
				match: func(e client.AuditEvent) bool { return e.Action == "createUser" }},
		},
	}
}

// actorIDFilter: an entry names its actor where there is sign-in; without it
// every entry is anonymous and no actor id matches.
func actorIDFilter(h *harness) filterSpec[client.AuditEvent, client.ListAuditEventsParams] {
	type P = client.ListAuditEventsParams
	f := filterSpec[client.AuditEvent, P]{name: "actorId", none: func(p *P) { p.ActorId = &[]string{"us-none"} }}
	if h.actorID != "" {
		f.set = func(p *P) { p.ActorId = &[]string{h.actorID} }
		f.match = func(e client.AuditEvent) bool { return e.Actor.Id != nil && *e.Actor.Id == h.actorID }
		f.allMatch = true // the harness is one user, who made every call
	}
	return f
}

func operationListSpec(h *harness, f *listFixture) listSpec[client.Operation, client.ListOperationsParams] {
	ctx := context.Background()
	type P = client.ListOperationsParams
	return listSpec[client.Operation, P]{
		list: func(p *P) (listPage[client.Operation], error) {
			r, err := h.c.ListOperationsWithResponse(ctx, p)
			if err != nil {
				return listPage[client.Operation]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.Operation]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.Operation]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.OperationSort(sort))
			}
		},
		id:          func(o client.Operation) string { return o.Id },
		defaultSort: "-createdAt",
		sorts:       map[string]func(client.Operation) string{"createdAt": func(o client.Operation) string { return tkey(o.CreatedAt) }},
		filters: []filterSpec[client.Operation, P]{
			// refresh is the only kind so far.
			{name: "kind", set: func(p *P) { p.Kind = &[]client.OperationKind{client.Refresh} },
				match: func(o client.Operation) bool { return o.Kind == client.Refresh }, allMatch: true},
			{name: "state", set: func(p *P) { p.State = &[]client.OperationState{client.OperationStateFailed} },
				match: func(o client.Operation) bool { return o.State == client.OperationStateFailed },
				none:  func(p *P) { p.State = &[]client.OperationState{client.OperationStateRunning} }},
			{name: "targetId", set: func(p *P) { p.TargetId = &[]string{f.a.Id} },
				match: func(o client.Operation) bool { return o.TargetId == f.a.Id },
				none:  func(p *P) { p.TargetId = &[]string{"cl-none"} }},
		},
	}
}

func applyRequestListSpec(h *harness, f *listFixture) listSpec[client.ApplyRequest, client.ListApplyRequestsParams] {
	ctx := context.Background()
	type P = client.ListApplyRequestsParams
	in := func(cluster string) func(p *P) (listPage[client.ApplyRequest], error) {
		return func(p *P) (listPage[client.ApplyRequest], error) {
			r, err := h.c.ListApplyRequestsWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.ApplyRequest]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.ApplyRequest]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.ApplyRequest]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	state := func(s client.ApplyRequestState) func(client.ApplyRequest) bool {
		return func(r client.ApplyRequest) bool { return r.State == s }
	}
	return listSpec[client.ApplyRequest, P]{
		list:      in(f.d.Id),
		listOther: in(f.a.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.ApplyRequestSort(sort))
			}
		},
		id:          func(r client.ApplyRequest) string { return r.Id },
		defaultSort: "-createdAt",
		sorts: map[string]func(client.ApplyRequest) string{
			"createdAt": func(r client.ApplyRequest) string { return tkey(r.CreatedAt) },
		},
		filters: []filterSpec[client.ApplyRequest, P]{
			{name: "state canceled", set: func(p *P) { p.State = &[]client.ApplyRequestState{client.ApplyCanceled} }, match: state(client.ApplyCanceled),
				none: func(p *P) { p.State = &[]client.ApplyRequestState{client.ApplyDone} }},
			{name: "state pending", set: func(p *P) { p.State = &[]client.ApplyRequestState{client.ApplyPending} }, match: state(client.ApplyPending)},
		},
	}
}

// fleetApplyRequestListSpec lists the requests of the whole fleet: the
// fixture's are d's. Canceled reads every request of every cluster, pending
// the open ones only: the hub reads the two from different queries.
func fleetApplyRequestListSpec(h *harness, f *listFixture) listSpec[client.ApplyRequest, client.ListFleetApplyRequestsParams] {
	ctx := context.Background()
	type P = client.ListFleetApplyRequestsParams
	state := func(s client.ApplyRequestState) func(client.ApplyRequest) bool {
		return func(r client.ApplyRequest) bool { return r.State == s }
	}
	return listSpec[client.ApplyRequest, P]{
		list: func(p *P) (listPage[client.ApplyRequest], error) {
			r, err := h.c.ListFleetApplyRequestsWithResponse(ctx, p)
			if err != nil {
				return listPage[client.ApplyRequest]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.ApplyRequest]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.ApplyRequest]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.ApplyRequestSort(sort))
			}
		},
		id:          func(r client.ApplyRequest) string { return r.Id },
		defaultSort: "-createdAt",
		sorts: map[string]func(client.ApplyRequest) string{
			"createdAt": func(r client.ApplyRequest) string { return tkey(r.CreatedAt) },
		},
		filters: []filterSpec[client.ApplyRequest, P]{
			{name: "state canceled", set: func(p *P) { p.State = &[]client.ApplyRequestState{client.ApplyCanceled} }, match: state(client.ApplyCanceled),
				none: func(p *P) { p.State = &[]client.ApplyRequestState{client.ApplyDone} }},
			{name: "state pending", set: func(p *P) { p.State = &[]client.ApplyRequestState{client.ApplyPending} }, match: state(client.ApplyPending),
				none: func(p *P) { p.State = &[]client.ApplyRequestState{client.ApplyRunning} }},
		},
	}
}

// historyEntry is an entry of a cluster's history: its kind, id and time.
func historyEntry(e client.HistoryEntry) (kind, id string, at time.Time) {
	kind, _ = e.Discriminator()
	switch kind {
	case string(client.HistoryKindVersion):
		v, _ := e.AsHistoryVersionEntry()
		return kind, v.Id, v.At
	case string(client.HistoryKindApply):
		v, _ := e.AsHistoryApplyEntry()
		return kind, v.Id, v.At
	case string(client.HistoryKindChange):
		v, _ := e.AsHistoryChangeEntry()
		return kind, v.Id, v.At
	case string(client.HistoryKindUpgrade):
		v, _ := e.AsHistoryUpgradeEntry()
		return kind, v.Id, v.At
	}
	return kind, "", time.Time{}
}

// historyListSpec lists a's history: the kept versions of its intent and
// the change its agent observed.
func historyListSpec(h *harness, f *listFixture) listSpec[client.HistoryEntry, client.ListClusterHistoryParams] {
	ctx := context.Background()
	type P = client.ListClusterHistoryParams
	in := func(cluster string) func(p *P) (listPage[client.HistoryEntry], error) {
		return func(p *P) (listPage[client.HistoryEntry], error) {
			r, err := h.c.ListClusterHistoryWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.HistoryEntry]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.HistoryEntry]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.HistoryEntry]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	of := func(k client.HistoryKind) func(client.HistoryEntry) bool {
		return func(e client.HistoryEntry) bool { kind, _, _ := historyEntry(e); return kind == string(k) }
	}
	return listSpec[client.HistoryEntry, P]{
		list:      in(f.a.Id),
		listOther: in(f.b.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.HistorySort(sort))
			}
		},
		id:          func(e client.HistoryEntry) string { _, id, _ := historyEntry(e); return id },
		defaultSort: "-at",
		sorts: map[string]func(client.HistoryEntry) string{
			"at": func(e client.HistoryEntry) string { _, _, at := historyEntry(e); return tkey(at) },
		},
		filters: []filterSpec[client.HistoryEntry, P]{
			{name: "kind version", set: func(p *P) { p.Kind = &[]client.HistoryKind{client.HistoryKindVersion} }, match: of(client.HistoryKindVersion)},
			{name: "kind change", set: func(p *P) { p.Kind = &[]client.HistoryKind{client.HistoryKindChange} }, match: of(client.HistoryKindChange)},
		},
	}
}

func clusterAccessListSpec(t *testing.T, h *harness, f *listFixture) listSpec[client.ClusterAccessEntry, client.ListClusterAccessParams] {
	ctx := context.Background()
	type P = client.ListClusterAccessParams
	// Two groups of two roles on b and on d; the hub adds its bootstrap
	// admin, the in-memory server has none.
	bind(t, h, client.SubjectKindGroup, "access-viewers", client.Viewer, f.b.Id, f.d.Id)
	bind(t, h, client.SubjectKindGroup, "access-operators", client.Operator, f.b.Id, f.d.Id)
	rank := map[client.Role]string{client.Admin: "0", client.Operator: "1", client.Viewer: "2"}
	in := func(cluster string) func(p *P) (listPage[client.ClusterAccessEntry], error) {
		return func(p *P) (listPage[client.ClusterAccessEntry], error) {
			r, err := h.c.ListClusterAccessWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.ClusterAccessEntry]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.ClusterAccessEntry]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.ClusterAccessEntry]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	return listSpec[client.ClusterAccessEntry, P]{
		list:      in(f.b.Id),
		listOther: in(f.d.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.ClusterAccessSort(sort))
			}
		},
		id:          func(e client.ClusterAccessEntry) string { return string(e.Subject.Kind) + ":" + e.Subject.Id },
		defaultSort: "highestRole",
		sorts:       map[string]func(client.ClusterAccessEntry) string{"highestRole": func(e client.ClusterAccessEntry) string { return rank[e.Role] }},
	}
}

func agentUpdateListSpec(h *harness, f *listFixture) listSpec[client.AgentUpdate, client.ListAgentUpdatesParams] {
	ctx := context.Background()
	type P = client.ListAgentUpdatesParams
	in := func(cluster string) func(p *P) (listPage[client.AgentUpdate], error) {
		return func(p *P) (listPage[client.AgentUpdate], error) {
			r, err := h.c.ListAgentUpdatesWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.AgentUpdate]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.AgentUpdate]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.AgentUpdate]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	state := func(s client.AgentUpdateState) func(client.AgentUpdate) bool {
		return func(r client.AgentUpdate) bool { return r.State == s }
	}
	return listSpec[client.AgentUpdate, P]{
		list:      in(f.d.Id),
		listOther: in(f.a.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.AgentUpdateSort(sort))
			}
		},
		id:          func(r client.AgentUpdate) string { return r.Id },
		defaultSort: "-createdAt",
		sorts: map[string]func(client.AgentUpdate) string{
			"createdAt": func(r client.AgentUpdate) string { return tkey(r.CreatedAt) },
		},
		filters: []filterSpec[client.AgentUpdate, P]{
			{name: "state refused", set: func(p *P) { p.State = &[]client.AgentUpdateState{client.AgentUpdateRefused} }, match: state(client.AgentUpdateRefused),
				none: func(p *P) { p.State = &[]client.AgentUpdateState{client.AgentUpdateFailed} }},
			{name: "state done", set: func(p *P) { p.State = &[]client.AgentUpdateState{client.AgentUpdateDone} }, match: state(client.AgentUpdateDone)},
		},
	}
}

// configImportListSpec lists the imports of a cluster whose agent never
// said it reads them: each fails at once, so the list holds them as made.
func configImportListSpec(t *testing.T, h *harness, f *listFixture) listSpec[client.ConfigImport, client.ListConfigImportsParams] {
	ctx := context.Background()
	for range 3 {
		r, err := h.c.CreateConfigImportWithResponse(ctx, f.a.Id, nil, client.ConfigImportCreate{})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create a config import", r.StatusCode(), http.StatusCreated, r.Body)
	}
	type P = client.ListConfigImportsParams
	in := func(cluster string) func(p *P) (listPage[client.ConfigImport], error) {
		return func(p *P) (listPage[client.ConfigImport], error) {
			r, err := h.c.ListConfigImportsWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.ConfigImport]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.ConfigImport]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.ConfigImport]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	return listSpec[client.ConfigImport, P]{
		list:      in(f.a.Id),
		listOther: in(f.d.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.ConfigImportSort(sort))
			}
		},
		id:          func(r client.ConfigImport) string { return r.Id },
		defaultSort: "-createdAt",
		sorts: map[string]func(client.ConfigImport) string{
			"createdAt": func(r client.ConfigImport) string { return tkey(r.CreatedAt) },
		},
	}
}

// fleetUpgradeRequestListSpec lists the upgrade requests of the whole fleet:
// the fixture's are a's. As with the apply requests, the hub reads the open
// ones from another query than the rest.
func fleetUpgradeRequestListSpec(h *harness) listSpec[client.UpgradeRequest, client.ListFleetUpgradeRequestsParams] {
	ctx := context.Background()
	type P = client.ListFleetUpgradeRequestsParams
	state := func(s client.UpgradeRequestState) func(client.UpgradeRequest) bool {
		return func(r client.UpgradeRequest) bool { return r.State == s }
	}
	return listSpec[client.UpgradeRequest, P]{
		list: func(p *P) (listPage[client.UpgradeRequest], error) {
			r, err := h.c.ListFleetUpgradeRequestsWithResponse(ctx, p)
			if err != nil {
				return listPage[client.UpgradeRequest]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.UpgradeRequest]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.UpgradeRequest]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		},
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.UpgradeRequestSort(sort))
			}
		},
		id:          func(r client.UpgradeRequest) string { return r.Id },
		defaultSort: "-createdAt",
		sorts: map[string]func(client.UpgradeRequest) string{
			"createdAt": func(r client.UpgradeRequest) string { return tkey(r.CreatedAt) },
		},
		filters: []filterSpec[client.UpgradeRequest, P]{
			{name: "state canceled", set: func(p *P) { p.State = &[]client.UpgradeRequestState{client.UpgradeCanceled} }, match: state(client.UpgradeCanceled),
				none: func(p *P) { p.State = &[]client.UpgradeRequestState{client.UpgradeDone} }},
			{name: "state pending", set: func(p *P) { p.State = &[]client.UpgradeRequestState{client.UpgradePending} }, match: state(client.UpgradePending),
				none: func(p *P) { p.State = &[]client.UpgradeRequestState{client.UpgradeRunning} }},
		},
	}
}

func upgradeRequestListSpec(h *harness, f *listFixture) listSpec[client.UpgradeRequest, client.ListUpgradeRequestsParams] {
	ctx := context.Background()
	type P = client.ListUpgradeRequestsParams
	in := func(cluster string) func(p *P) (listPage[client.UpgradeRequest], error) {
		return func(p *P) (listPage[client.UpgradeRequest], error) {
			r, err := h.c.ListUpgradeRequestsWithResponse(ctx, cluster, p)
			if err != nil {
				return listPage[client.UpgradeRequest]{}, err
			}
			if r.JSON200 == nil {
				return listPage[client.UpgradeRequest]{status: r.StatusCode(), body: r.Body}, nil
			}
			return listPage[client.UpgradeRequest]{r.StatusCode(), r.Body, r.JSON200.Items, r.JSON200.NextCursor}, nil
		}
	}
	state := func(s client.UpgradeRequestState) func(client.UpgradeRequest) bool {
		return func(r client.UpgradeRequest) bool { return r.State == s }
	}
	return listSpec[client.UpgradeRequest, P]{
		list:      in(f.a.Id),
		listOther: in(f.d.Id),
		paging: func(p *P, sort string, cursor *string, size *int32) {
			p.Sort, p.Cursor, p.PageSize = nil, cursor, size
			if sort != "" {
				p.Sort = ptr(client.UpgradeRequestSort(sort))
			}
		},
		id:          func(r client.UpgradeRequest) string { return r.Id },
		defaultSort: "-createdAt",
		sorts: map[string]func(client.UpgradeRequest) string{
			"createdAt": func(r client.UpgradeRequest) string { return tkey(r.CreatedAt) },
		},
		filters: []filterSpec[client.UpgradeRequest, P]{
			{name: "state canceled", set: func(p *P) { p.State = &[]client.UpgradeRequestState{client.UpgradeCanceled} }, match: state(client.UpgradeCanceled),
				none: func(p *P) { p.State = &[]client.UpgradeRequestState{client.UpgradeDone} }},
			{name: "state pending", set: func(p *P) { p.State = &[]client.UpgradeRequestState{client.UpgradePending} }, match: state(client.UpgradePending)},
		},
	}
}
