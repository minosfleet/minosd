package apiserver

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// TestAMachineJoiningOrLeavingIsRecorded: a cluster's first report records
// no machine as joined. Later, a machine that appears or goes is a change
// of the cluster's machines with its host name, role and Talos version
// then; the bell says a control plane that joins or leaves, and a machine
// that joins on a Talos older than every other; a worker coming or going
// on the same Talos rings nothing.
func TestAMachineJoiningOrLeavingIsRecorded(t *testing.T) {
	s, c := quietCluster(t, time.Minute, 2*time.Minute)
	ctx := context.Background()
	machine := func(uid, host string, role server.MachineRole, talos string) ObservedMachine {
		return ObservedMachine{UID: uid, Machine: server.Machine{Hostname: host, Role: role, Versions: server.MachineVersions{Talos: talos}, LastSeenAt: c.t}}
	}
	cp1 := machine("10.0.0.1", "cp-1", server.Controlplane, "v1.14.7")
	cp2 := machine("10.0.0.2", "cp-2", server.Controlplane, "v1.14.7")
	w1 := machine("10.0.0.3", "worker-1", server.Worker, "v1.14.7")
	w1old := machine("10.0.0.4", "worker-1", server.Worker, "v1.14.5")
	w2 := machine("10.0.0.5", "worker-2", server.Worker, "v1.14.7")
	report := func(ms ...ObservedMachine) {
		t.Helper()
		c.t = c.t.Add(time.Minute)
		if err := s.Observe(ctx, "cl-1", Observation{Machines: ms, Health: server.ClusterHealth{Status: server.HealthStatusUnknown}}); err != nil {
			t.Fatal(err)
		}
	}
	read := func() (members []server.MachineMembership, bell []string) {
		t.Helper()
		err := s.store.Read(ctx, func(q store.Queries) error {
			rows, err := q.ListClusterChanges(ctx, "cl-1", store.ChangesFromStart(false, MaxChangesKept))
			if err != nil {
				return err
			}
			for _, r := range rows {
				var ch server.Change
				if err := json.Unmarshal([]byte(r.Doc), &ch); err != nil {
					return err
				}
				if ch.Membership != nil {
					if ch.Path != "" || ch.Before != nil || ch.After != nil || ch.MachineId == nil {
						t.Errorf("a membership change carries more: %+v", ch)
					}
					members = append(members, *ch.Membership)
				}
			}
			notes, err := q.ListNotifications(ctx)
			for _, n := range notes {
				bell = append(bell, n.Kind)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		slices.SortFunc(members, func(a, b server.MachineMembership) int {
			return cmpStrings(string(a.Event)+a.Hostname+ptrOr(a.Talos), string(b.Event)+b.Hostname+ptrOr(b.Talos))
		})
		slices.Sort(bell)
		return members, bell
	}

	report(cp1, cp2, w1)
	if m, b := read(); len(m) != 0 || len(b) != 0 {
		t.Fatalf("the first report recorded %+v, rang %v", m, b)
	}
	// A worker goes, the same name comes back on an older Talos, another
	// worker joins on the cluster's Talos.
	report(cp1, cp2, w1old, w2)
	m, b := read()
	want := []server.MachineMembership{
		{Event: server.MembershipJoined, Hostname: "worker-1", Role: server.Worker, Talos: ptr("v1.14.5"), OlderTalos: ptr(true)},
		{Event: server.MembershipJoined, Hostname: "worker-2", Role: server.Worker, Talos: ptr("v1.14.7")},
		{Event: server.MembershipLeft, Hostname: "worker-1", Role: server.Worker, Talos: ptr("v1.14.7")},
	}
	if !equalMembers(m, want) {
		t.Errorf("recorded %s, want %s", mustJSON(m), mustJSON(want))
	}
	if !slices.Equal(b, []string{store.NotificationJoinedOnOlderTalos}) {
		t.Errorf("the bell rang %v", b)
	}
	// A control plane goes: the bell says it.
	report(cp1, w1old, w2)
	if _, b := read(); !slices.Equal(b, []string{store.NotificationControlPlaneLeft, store.NotificationJoinedOnOlderTalos}) {
		t.Errorf("the bell rang %v", b)
	}
	// It comes back: joined, and the bell says it.
	report(cp1, cp2, w1old, w2)
	if _, b := read(); !slices.Equal(b, []string{store.NotificationControlPlaneJoined, store.NotificationControlPlaneLeft, store.NotificationJoinedOnOlderTalos}) {
		t.Errorf("the bell rang %v", b)
	}
	// The same machines again: nothing new.
	before, _ := read()
	report(cp1, cp2, w1old, w2)
	if after, _ := read(); len(after) != len(before) {
		t.Errorf("an unchanged report recorded %d more", len(after)-len(before))
	}
}

func equalMembers(a, b []server.MachineMembership) bool {
	return mustJSON(a) == mustJSON(b)
}

func cmpStrings(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func ptrOr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// TestOlderTalos: older than every other machine whose version was read,
// there being one; a version that is not one is never older.
func TestOlderTalos(t *testing.T) {
	m := func(id, v string) server.Machine {
		return server.Machine{Id: id, Versions: server.MachineVersions{Talos: v}}
	}
	for _, c := range []struct {
		name string
		m    server.Machine
		all  []server.Machine
		want bool
	}{
		{"older than all", m("a", "v1.14.5"), []server.Machine{m("a", "v1.14.5"), m("b", "v1.14.7"), m("c", "v1.15.0")}, true},
		{"as old as one", m("a", "v1.14.5"), []server.Machine{m("a", "v1.14.5"), m("b", "v1.14.5"), m("c", "v1.14.7")}, false},
		{"newer", m("a", "v1.14.8"), []server.Machine{m("a", "v1.14.8"), m("b", "v1.14.7")}, false},
		{"alone", m("a", "v1.14.5"), []server.Machine{m("a", "v1.14.5")}, false},
		{"others unread", m("a", "v1.14.5"), []server.Machine{m("a", "v1.14.5"), m("b", "")}, false},
		{"its own unread", m("a", ""), []server.Machine{m("a", ""), m("b", "v1.14.7")}, false},
	} {
		if got := olderTalos(c.m, c.all); got != c.want {
			t.Errorf("%s: %v", c.name, got)
		}
	}
}

// The agent may say that its list of machines is not all of them. A machine
// that is not in such a list has not left: nothing is recorded, and it stays
// as one that did not answer, with the time it was last seen. The next whole
// list says who left.
func TestAPartialListIsNoMachineLeaving(t *testing.T) {
	const cp, w1, w2 = "10.0.0.1", "10.0.0.2", "10.0.0.3"
	list := func(addrs ...string) View {
		v := View{}
		for _, a := range addrs {
			isCP := "false"
			if a == cp {
				isCP = "true"
			}
			v.Objects = append(v.Objects, obj(a, content.KindMember, "", "controlPlane", isCP, "addresses[0]", a),
				obj(a, content.KindVersion, "", "tag", "v1.14.7"), obj(a, content.KindMachineStatus, "", "stage", "running", "ready", "true"))
		}
		return v
	}
	for _, code := range []string{"permission-denied", "too-many", "members-partial"} {
		t.Run(code, func(t *testing.T) {
			s, c := quietCluster(t, time.Minute, 2*time.Minute)
			ctx := asFleetAdmin()
			recorded := func() (out []string) {
				t.Helper()
				resp, err := s.ListChanges(ctx, server.ListChangesRequestObject{})
				if err != nil {
					t.Fatal(err)
				}
				for _, ch := range resp.(server.ListChanges200JSONResponse).Items {
					if ch.Membership != nil {
						out = append(out, string(ch.Membership.Event)+" "+ch.Membership.Hostname)
					}
				}
				return out
			}
			reportView(t, s, c, list(cp, w1, w2))
			whole := c.t
			partial := list(cp)
			partial.Problems = []*linkv1alpha1.Problem{{What: content.KindMember, Code: code}}
			for range 2 {
				reportView(t, s, c, partial)
			}
			if got := recorded(); len(got) != 0 {
				t.Errorf("a partial list recorded %v", got)
			}
			resp, err := s.GetMachine(ctx, server.GetMachineRequestObject{Id: MachineID("cl-1", w1)})
			if err != nil {
				t.Fatal(err)
			}
			if m, ok := resp.(server.GetMachine200JSONResponse); !ok || !m.LastSeenAt.Equal(whole) || m.Ready || m.Stage != server.MachineStageUnknown ||
				m.Versions.Talos != "v1.14.7" || m.Role != server.Worker || !slices.Equal(m.Addresses, []string{w1}) {
				t.Errorf("a machine the partial list leaves out reads %+v", resp)
			}
			one, err := s.GetCluster(ctx, server.GetClusterRequestObject{Id: "cl-1"})
			if err != nil {
				t.Fatal(err)
			}
			if n := one.(server.GetCluster200JSONResponse).Body.Observed.Machines; n.Total != 3 || n.Worker != 2 || n.Ready != 1 {
				t.Errorf("the cluster counts %+v", n)
			}
			// The whole list again, without the second worker.
			reportView(t, s, c, list(cp, w1))
			if got := recorded(); !slices.Equal(got, []string{"left " + w2}) {
				t.Errorf("the whole list recorded %v, want the one that left", got)
			}
		})
	}
}

// The machines a partial list leaves out are kept up to the most a view
// holds, the last seen first.
func TestTheMachinesKeptBesideAPartialListAreBounded(t *testing.T) {
	known := map[string]server.Machine{}
	at := time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC)
	for i := range MaxViewMachines + 2 {
		id := MachineID("cl-1", addr(i))
		known[id] = server.Machine{Id: id, LastSeenAt: at.Add(time.Duration(i) * time.Second)}
	}
	listed := MachineID("cl-1", addr(MaxViewMachines+1))
	got := notListed(known, map[string]bool{listed: true})
	if len(got) != MaxViewMachines || got[0].Id != MachineID("cl-1", addr(MaxViewMachines)) || got[len(got)-1].Id != MachineID("cl-1", addr(1)) {
		t.Errorf("%d kept, from %s to %s", len(got), got[0].LastSeenAt, got[len(got)-1].LastSeenAt)
	}
}
