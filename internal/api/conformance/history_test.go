package conformance_test

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// testHistory holds the cluster's history: one feed of its versions, its
// apply requests and its observed changes, newest first across the kinds;
// what changed between versions in words with the new value only; and an
// observed change marked through minosd only when an apply request sent
// the machine a configuration at that time.
func testHistory(t *testing.T, h *harness) {
	ctx := context.Background()
	cl := attach(t, h, "historied")
	booted := time.Date(2026, 11, 21, 0, 0, 0, 0, time.UTC)
	obs := observation(cl.Id, booted)
	// A machine the agent names by its address, as an apply request does.
	addressed := obs.Machines[0]
	addressed.UID, addressed.Machine.Hostname, addressed.Machine.Addresses = "10.5.0.2", "cp-addr", []string{"10.5.0.2"}
	second := addressed
	second.UID, second.Machine.Hostname, second.Machine.Role, second.Machine.Addresses = "10.5.0.3", "w-addr", server.Worker, []string{"10.5.0.3"}
	obs.Machines = append(obs.Machines, addressed, second)
	obs.Changes = nil
	if err := h.srv.Observe(cl.Id, obs); err != nil {
		t.Fatal(err)
	}
	byAddress, other := memory.MachineID(cl.Id, "10.5.0.2"), memory.MachineID(cl.Id, "uuid-cp-1")

	list := func(t *testing.T, p *client.ListClusterHistoryParams) []client.HistoryEntry {
		t.Helper()
		var out []client.HistoryEntry
		for {
			r, err := h.c.ListClusterHistoryWithResponse(ctx, cl.Id, p)
			if err != nil {
				t.Fatal(err)
			}
			wantStatus(t, "history", r.StatusCode(), http.StatusOK, r.Body)
			out = append(out, r.JSON200.Items...)
			if r.JSON200.NextCursor == nil {
				return out
			}
			if p == nil {
				p = &client.ListClusterHistoryParams{}
			}
			p.Cursor = r.JSON200.NextCursor
		}
	}

	if got := list(t, nil); len(got) != 0 {
		t.Fatalf("a cluster with nothing kept has a history: %d entries", len(got))
	}

	// Version 1, then a change by hand, then version 2, an apply of it,
	// and two changes of the machine it reached: one in the step's time
	// and one long after.
	created, err := h.c.CreateClusterIntentWithResponse(ctx, cl.Id, nil, client.ClusterIntentCreate{Contract: ptr("1.14"), Patches: ptr(intentV1)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "create intent", created.StatusCode(), http.StatusCreated, created.Body)
	time.Sleep(5 * time.Millisecond)
	byHand := time.Now().UTC().Truncate(time.Microsecond)
	time.Sleep(5 * time.Millisecond)
	replaced, err := h.c.ReplaceClusterIntentWithResponse(ctx, cl.Id, &client.ReplaceClusterIntentParams{IfMatch: quoted(created.JSON201.Etag)}, client.ClusterIntentReplace{Patches: ptr(intentV2)})
	if err != nil {
		t.Fatal(err)
	}
	wantStatus(t, "replace intent", replaced.StatusCode(), http.StatusOK, replaced.Body)
	allowApply(t, h, cl)
	time.Sleep(5 * time.Millisecond)
	req := newApplyRequest(t, h, cl.Id, 2, importAddresses[:2]...)
	began := time.Now().UTC().Truncate(time.Microsecond)
	ended := began.Add(time.Second)
	done := []server.MachineApplyProgress{
		{Machine: "10.5.0.2", ControlPlane: true, State: server.MachineApplyConfirmed, StartedAt: &began, EndedAt: &ended},
		{Machine: "10.5.0.3", ControlPlane: false, State: server.MachineApplyRefused, Reason: ptr(server.MachineApplyReasonNoChange)},
	}
	if err := h.srv.ReportApply(req.Id, server.ApplyRunning, nil, done); err != nil {
		t.Fatal(err)
	}
	if err := h.srv.ReportApply(req.Id, server.ApplyDone, nil, done); err != nil {
		t.Fatal(err)
	}
	inStep, late := ended.Add(time.Minute), ended.Add(10*time.Minute)
	obs.Changes = []server.Change{
		{MachineId: &other, ObservedAt: byHand, Path: "machine.install.image", Kind: server.Modified},
		{MachineId: &byAddress, ObservedAt: inStep, Path: "machine.certSANs", Kind: server.Removed},
		{MachineId: &byAddress, ObservedAt: inStep, Path: "machine.install.image", Kind: server.Modified},
		{MachineId: &byAddress, ObservedAt: late, Path: "machine.install.disk", Kind: server.Modified},
	}
	if err := h.srv.Observe(cl.Id, obs); err != nil {
		t.Fatal(err)
	}

	got := list(t, nil)
	var order []string
	for _, e := range got {
		kind, _, _ := historyEntry(e)
		order = append(order, kind)
	}
	if want := []string{"change", "change", "apply", "version", "change", "version"}; !slices.Equal(order, want) {
		t.Errorf("the feed is not newest first across its kinds:\n got %v\nwant %v", order, want)
	}

	t.Run("pages of one give the same feed", func(t *testing.T) {
		paged := list(t, &client.ListClusterHistoryParams{PageSize: ptr(int32(1))})
		ids := func(es []client.HistoryEntry) (out []string) {
			for _, e := range es {
				_, id, _ := historyEntry(e)
				out = append(out, id)
			}
			return out
		}
		if !slices.Equal(ids(paged), ids(got)) {
			t.Errorf("in pages of one %v, in one page %v", ids(paged), ids(got))
		}
		asc := list(t, &client.ListClusterHistoryParams{Sort: ptr(client.HistoryAscending)})
		rev := ids(got)
		slices.Reverse(rev)
		if !slices.Equal(ids(asc), rev) {
			t.Errorf("oldest first %v, newest first reversed %v", ids(asc), rev)
		}
	})

	t.Run("an observed change is through minosd only within an apply's step on its machine", func(t *testing.T) {
		want := []struct {
			at      time.Time
			machine string
			through bool
			paths   []string
		}{
			{late, byAddress, false, []string{"machine.install.disk"}},
			{inStep, byAddress, true, []string{"machine.certSANs", "machine.install.image"}},
			{byHand, other, false, []string{"machine.install.image"}},
		}
		var changes []client.HistoryChangeEntry
		for _, e := range list(t, &client.ListClusterHistoryParams{Kind: &[]client.HistoryKind{client.HistoryKindChange}}) {
			c, err := e.AsHistoryChangeEntry()
			if err != nil || c.Kind != client.HistoryEntryChange {
				t.Fatalf("a kind filter of change gave another kind: %v", err)
			}
			changes = append(changes, c)
		}
		if len(changes) != len(want) {
			t.Fatalf("%d change entries, want %d: %+v", len(changes), len(want), changes)
		}
		for i, w := range want {
			c := changes[i]
			var paths []string
			for _, p := range c.Paths {
				paths = append(paths, p.Path)
				if p.Value != nil || p.Document != nil {
					t.Errorf("an observed change gives a value or a document: %+v", p)
				}
			}
			if !c.At.Equal(w.at) || str(c.MachineId) != w.machine || c.ThroughMinosd != w.through || !slices.Equal(paths, w.paths) {
				t.Errorf("change %d: at %s machine %s through %v paths %v; want %s %s %v %v", i, c.At, str(c.MachineId), c.ThroughMinosd, paths, w.at, w.machine, w.through, w.paths)
			}
			if w.through != (c.ApplyRequestId != nil && *c.ApplyRequestId == req.Id) {
				t.Errorf("change %d: the request that explains it is %v, want %v", i, c.ApplyRequestId, w.through)
			}
		}
	})

	t.Run("a version lists what changed against the one before, with the new value only", func(t *testing.T) {
		var versions []client.HistoryVersionEntry
		for _, e := range list(t, &client.ListClusterHistoryParams{Kind: &[]client.HistoryKind{client.HistoryKindVersion}}) {
			v, err := e.AsHistoryVersionEntry()
			if err != nil {
				t.Fatal(err)
			}
			versions = append(versions, v)
		}
		if len(versions) != 2 || versions[0].Version != 2 || versions[1].Version != 1 {
			t.Fatalf("versions: %+v", versions)
		}
		v2, v1 := versions[0], versions[1]
		if v2.ComparedWith == nil || *v2.ComparedWith != 1 || v1.ComparedWith != nil || v2.PathsNotShown != nil || v1.PathsNotShown != nil {
			t.Errorf("compared with: v2 %v, v1 %v", v2.ComparedWith, v1.ComparedWith)
		}
		if v2.SavedBy.Kind == "" || !v2.At.After(v1.At) {
			t.Errorf("v2 saved by %+v at %s, v1 at %s", v2.SavedBy, v2.At, v1.At)
		}
		describe := func(ps []client.HistoryPath) (out []string) {
			for _, p := range ps {
				out = append(out, string(p.Change)+" "+p.Path+" = "+str(p.Value))
			}
			return out
		}
		sysctl := `machine.sysctls."net.ipv4.ip_forward"`
		if got, want := describe(v1.Paths), []string{"added " + sysctl + ` = "1"`, `added machine.certSANs = ["a.example"]`}; !slices.Equal(got, want) {
			t.Errorf("v1:\n got %q\nwant %q", got, want)
		}
		if got, want := describe(v2.Paths), []string{"changed " + sysctl + ` = "0"`, "removed machine.certSANs = "}; !slices.Equal(got, want) {
			t.Errorf("v2:\n got %q\nwant %q", got, want)
		}
		// Named in words from the schema of the cluster's newest line, where it has the field.
		for _, p := range v2.Paths {
			if p.Path == "machine.certSANs" && !strings.HasPrefix(str(p.Name), "Extra certificate subject alternative names") {
				t.Errorf("certSANs is named %q", str(p.Name))
			}
			if str(p.Document) != "v1alpha1" {
				t.Errorf("%s: document %q", p.Path, str(p.Document))
			}
		}
	})

	t.Run("an apply's entry is its request", func(t *testing.T) {
		es := list(t, &client.ListClusterHistoryParams{Kind: &[]client.HistoryKind{client.HistoryKindApply}})
		if len(es) != 1 {
			t.Fatalf("%d apply entries", len(es))
		}
		a, err := es[0].AsHistoryApplyEntry()
		if err != nil || a.Id != req.Id || a.Request.Id != req.Id || a.Request.State != client.ApplyDone || len(a.Request.Machines) != 2 || !a.At.Equal(req.CreatedAt) {
			t.Errorf("the apply entry: %+v (%v)", a, err)
		}
	})

	t.Run("a cluster the hub does not have", func(t *testing.T) {
		r, err := h.c.ListClusterHistoryWithResponse(ctx, "cl-none", nil)
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "unknown cluster", r.StatusCode(), http.StatusNotFound, r.Body)
		bad, err := h.c.ListClusterHistoryWithResponse(ctx, cl.Id, &client.ListClusterHistoryParams{Cursor: ptr("bm90LWEtY3Vyc29y")})
		if err != nil {
			t.Fatal(err)
		}
		wantStatus(t, "not a cursor", bad.StatusCode(), http.StatusBadRequest, bad.Body)
	})
}
