package conformance_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// The lists that take a search q: those whose rows a person reads and
// filters. Every other list is filtered by its parameters alone.
var searchedLists = []string{
	"listAuditEvents", "listChanges", "listClusterMachines", "listClusters",
	"listGroups", "listMachines", "listRoleBindings", "listUsers",
}

// TestTheSearchedListsTakeQ checks the contract: exactly the lists above
// take q, an optional string of at most 200 characters.
func TestTheSearchedListsTakeQ(t *testing.T) {
	h := newHarnessOf(t, inMemory)
	var have []string
	for path, item := range h.doc.Paths.Map() {
		op := item.Get
		if op == nil {
			continue
		}
		p := op.Parameters.GetByInAndName("query", "q")
		if p == nil {
			continue
		}
		have = append(have, op.OperationID)
		s := p.Schema.Value
		switch {
		case p.Required:
			t.Errorf("GET %s: q is required", path)
		case s == nil || !s.Type.Is("string"):
			t.Errorf("GET %s: q is not a string", path)
		case s.MaxLength == nil || *s.MaxLength != 200:
			t.Errorf("GET %s: q is not bounded at 200 characters", path)
		}
	}
	sort.Strings(have)
	if !slices.Equal(have, searchedLists) {
		t.Errorf("the lists that take q are %v, want %v", have, searchedLists)
	}
}

// TestSearch checks what the person who reported it asked for: typing a
// part of a name finds the row, in any case, also outside ASCII.
func TestSearch(t *testing.T) {
	eachBackend(t, func(t *testing.T, kind string) {
		h := newHarnessOf(t, kind)
		ctx := context.Background()
		mk := func(name, description string) client.Cluster {
			create := client.ClusterCreate{Name: name}
			if description != "" {
				create.Description = ptr(description)
			}
			r, err := h.c.CreateClusterWithResponse(ctx, nil, create)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "create "+name, r.StatusCode(), http.StatusCreated, r.Body)
			return *r.JSON201
		}
		mk("minosd-stand", "Rechenzentrum Köln")
		mk("minosd-stand13", "ΣΟΦΊΑ rack")
		mk("prod-eu-core", "")
		names := func(q string) []string {
			t.Helper()
			r, err := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{Q: ptr(q)})
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "list "+q, r.StatusCode(), http.StatusOK, r.Body)
			var out []string
			for _, c := range r.JSON200.Items {
				out = append(out, c.Name)
			}
			return out
		}
		for q, want := range map[string][]string{
			"13":            {"minosd-stand13"},
			"STAND":         {"minosd-stand", "minosd-stand13"},
			"stand 13":      {"minosd-stand13"},
			"köln":          {"minosd-stand"},
			"KÖLN":          {"minosd-stand"},
			"σοφία":         {"minosd-stand13"},
			"  core   eu  ": {"prod-eu-core"},
			"stand core":    nil,
			"":              {"minosd-stand", "minosd-stand13", "prod-eu-core"},
		} {
			if got := names(q); !slices.Equal(got, want) {
				t.Errorf("q %q: %v, want %v", q, got, want)
			}
		}
		// Longer than the contract allows: refused, not cut.
		r, err := h.c.ListClustersWithResponse(ctx, &client.ListClustersParams{Q: ptr(fmt.Sprintf("%201s", "x"))})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "a q of 201 characters", r.StatusCode(), http.StatusBadRequest, r.Body)
	})
}

// TestASearchOfAThousandMachines measures the budget's list: 1,000 machines
// over five clusters, searched for a part of their hostnames, the first page
// of 100 as the console asks for it. The budget for a filter is 50 ms; the
// median is held to it (outside the race detector) and the figures logged.
func TestASearchOfAThousandMachines(t *testing.T) {
	h := newHarnessOf(t, stored)
	ctx := context.Background()
	for c := range 5 {
		r, err := h.c.CreateClusterWithResponse(ctx, nil, client.ClusterCreate{Name: fmt.Sprintf("fleet-%d", c)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "create cluster", r.StatusCode(), http.StatusCreated, r.Body)
		cl := *r.JSON201
		tk, err := h.c.CreateJoinTokenWithResponse(ctx, cl.Id, nil, client.JoinTokenCreate{ExpiresAt: later(time.Hour)})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "join token", tk.StatusCode(), http.StatusCreated, tk.Body)
		if _, err := h.srv.UseJoinToken(tk.JSON201.Secret); err != nil {
			t.Fatal(err)
		}
		var o memory.Observation
		o.Health = server.ClusterHealth{Status: server.HealthStatusHealthy}
		for m := range 200 {
			role := server.Worker
			if m < 3 {
				role = server.Controlplane
			}
			o.Machines = append(o.Machines, memory.ObservedMachine{UID: fmt.Sprintf("u%d", m), Machine: server.Machine{
				Hostname: fmt.Sprintf("node-%d-%03d", c, m), Role: role, Stage: server.MachineStageRunning, Ready: true,
				Versions:   server.MachineVersions{Talos: "v1.14.5", Kubelet: ptr("v1.35.1"), Extensions: []server.MachineExtension{}},
				Addresses:  []string{fmt.Sprintf("10.%d.%d.%d", c, m/250, m%250)},
				LastSeenAt: time.Now().UTC(),
			}})
		}
		if err := h.srv.Observe(cl.Id, o); err != nil {
			t.Fatal(err)
		}
	}
	list := func(q *string) (time.Duration, int) {
		t.Helper()
		start := time.Now()
		r, err := h.c.ListMachinesWithResponse(ctx, &client.ListMachinesParams{Q: q, PageSize: ptr(int32(100))})
		took := time.Since(start)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list machines", r.StatusCode(), http.StatusOK, r.Body)
		return took, len(r.JSON200.Items)
	}
	if _, n := list(nil); n != 100 {
		t.Fatalf("a first page of %d machines without a search, want 100", n)
	}
	median := func(q *string, want int) time.Duration {
		var took []time.Duration
		for range 21 {
			d, n := list(q)
			if n != want {
				t.Fatalf("q %v: %d machines, want %d", q, n, want)
			}
			took = append(took, d)
		}
		slices.Sort(took)
		return took[len(took)/2]
	}
	// "0-1" is in the hostnames node-0-1xx and in no other text: 100 of
	// the 1,000; "WORKER fleet-4" is a word of the role and one of the
	// cluster's name.
	plain := median(nil, 100)
	part := median(ptr("0-1"), 100)
	words := median(ptr("WORKER fleet-4"), 100)
	t.Logf("1,000 machines, the first page of 100, median of 21 over HTTP: no search %s, q=0-1 %s, q=\"WORKER fleet-4\" %s (race detector: %v)", plain, part, words, raceBuild)
	if !raceBuild {
		for q, d := range map[string]time.Duration{"0-1": part, "WORKER fleet-4": words} {
			if d > 50*time.Millisecond {
				t.Errorf("q %q: the median is %s, over the budget of 50ms", q, d)
			}
		}
	}
}

// TestTheAuditLogIsSearchedByTheActorsName checks, on the hub, that a user
// who did something is found by the name the console shows for them, which
// the hub reads from the user's record and the entry does not hold.
func TestTheAuditLogIsSearchedByTheActorsName(t *testing.T) {
	h := newHarnessOf(t, stored)
	ctx := context.Background()
	u, err := h.c.GetUserWithResponse(ctx, h.userID)
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "read the admin", u.StatusCode(), http.StatusOK, u.Body)
	r, err := h.c.ReplaceUserWithResponse(ctx, h.userID, &client.ReplaceUserParams{IfMatch: `"` + u.JSON200.Etag + `"`},
		client.UserReplace{DisplayName: ptr("Åsa Ödman")})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "name the admin", r.StatusCode(), http.StatusOK, r.Body)
	if c, err := h.c.CreateClusterWithResponse(ctx, nil, client.ClusterCreate{Name: "searched"}); err != nil || c.StatusCode() != http.StatusCreated {
		t.Fatalf("create a cluster: %v", err)
	}
	ids := func(p client.ListAuditEventsParams) []string {
		t.Helper()
		p.PageSize = ptr(int32(200))
		l, err := h.c.ListAuditEventsWithResponse(ctx, &p)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "list the audit log", l.StatusCode(), http.StatusOK, l.Body)
		var out []string
		for _, e := range l.JSON200.Items {
			out = append(out, e.Id)
		}
		return out
	}
	byName := ids(client.ListAuditEventsParams{Q: ptr("ÅSA ödman")})
	byID := ids(client.ListAuditEventsParams{ActorId: &[]string{h.userID}})
	if len(byName) == 0 || !slices.Equal(byName, byID) {
		t.Errorf("by the actor's name %v, by the actor's id %v", byName, byID)
	}
	if got := ids(client.ListAuditEventsParams{Q: ptr("ödman clusters"), Action: &[]string{"createCluster"}}); len(got) != 1 {
		t.Errorf("the creation of the cluster, by the actor's name and the resource's type: %v", got)
	}
}
