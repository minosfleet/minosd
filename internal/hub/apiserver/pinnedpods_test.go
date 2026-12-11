package apiserver

import (
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// The pods a drain cannot move reach the volumes check from the snapshot of
// the agent's current session only, with the mark that the pass read them;
// one of no machine of the view is no machine, and leaves the list said as
// not whole; none of it is a problem of the cluster's health.
func TestTheSnapshotsPinnedPodsReachTheVolumesCheck(t *testing.T) {
	f := newHeldFixture(t, true)
	clear := func(s string) *linkv1alpha1.ObservedValue {
		return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
	}
	pinned := func(machine, uid string) *linkv1alpha1.ObservedObject {
		return &linkv1alpha1.ObservedObject{Machine: machine, Kind: content.KindPinnedPod, Name: clear(uid), Fields: []*linkv1alpha1.ObservedField{
			{Path: "claim", Value: clear("js-nats-0")}, {Path: "controllerKind", Value: clear("StatefulSet")}, {Path: "controllerName", Value: clear("nats")},
			{Path: "namespace", Value: clear("nats")}, {Path: "pod", Value: clear("nats-0")},
		}}
	}
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		{Machine: stepMachine, Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: clear("v1.14.5")}}},
		pinned(stepMachine, heldUID),
		pinned("10.9.9.9", otherUID),
	}}
	if p := PinnedOf("cl-1", v, []string{stepMachine}); p.Read {
		t.Fatal("read without the mark")
	}
	v.Objects = append(v.Objects, &linkv1alpha1.ObservedObject{Kind: content.KindPinnedPodsRead})
	v.Problems = []*linkv1alpha1.Problem{{Machine: stepMachine, What: content.KindPinnedPod, Code: "too-many"}}
	o, _, err := ObservationOf(f.ctx, "cl-1", v, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Machines) != 1 {
		t.Fatalf("machines %+v", o.Machines)
	}
	for _, c := range o.Health.Conditions {
		if c.Type == "observed" {
			t.Fatalf("a pinned pods problem is a condition of the cluster's health: %+v", c)
		}
	}
	if o.Pinned == nil || !o.Pinned.Read || !o.Pinned.Unread {
		t.Fatalf("pinned %+v", o.Pinned)
	}
	o.Pinned.Unread = false
	get := func() server.GetUpgradeTargets200JSONResponse {
		t.Helper()
		f.write(func(q store.Queries) error {
			_, err := WriteObservation(f.ctx, q, "cl-1", o, f.clock)
			return err
		})
		f.s.versions = upgradetargets.Fixed{List: upgradetargets.List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile, ListedAt: f.clock}}
		resp, err := f.s.GetUpgradeTargets(f.ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1"})
		if err != nil {
			t.Fatal(err)
		}
		return resp.(server.GetUpgradeTargets200JSONResponse)
	}
	o.Pinned.Epoch = f.epoch - 1
	if got := get(); got.Volumes.Reason != server.UpgradeCheckReasonPinnedUnread || got.PinnedPods != nil {
		t.Fatalf("pinned pods of an earlier session: %+v", got.Volumes)
	}
	o.Pinned.Epoch = f.epoch
	got := get()
	if got.Volumes.Result != server.UpgradeCheckWarn || got.Volumes.Reason != server.UpgradeCheckReasonPodsPinned || got.PinnedPods == nil || len(*got.PinnedPods) != 1 {
		t.Fatalf("the volumes check: %+v %+v", got.Volumes, got.PinnedPods)
	}
	m := (*got.PinnedPods)[0]
	if m.Machine != stepMachine || len(m.Pods) != 1 || m.Pods[0].PodUid != heldUID || m.Pods[0].Claim != "js-nats-0" || m.Pods[0].ControllerName == nil || *m.Pods[0].ControllerName != "nats" {
		t.Errorf("the pods: %+v", m)
	}
	// What the store keeps of a partial or refused reading reaches the
	// check through the API read: some named and not all read, none named
	// and not read, refused.
	o.Pinned.Unread = true
	if got := get(); got.Volumes.Reason != server.UpgradeCheckReasonPodsPinnedNotAll || got.PinnedPods == nil {
		t.Errorf("a partial reading with pods: %+v", got.Volumes)
	}
	keep := o.Pinned.Machines
	o.Pinned.Machines = nil
	if got := get(); got.Volumes.Reason != server.UpgradeCheckReasonPinnedUnread {
		t.Errorf("a partial reading with none: %+v", got.Volumes)
	}
	o.Pinned.Machines, o.Pinned.Unread, o.Pinned.Denied = keep, false, true
	if got := get(); got.Volumes.Reason != server.UpgradeCheckReasonPinnedDenied {
		t.Errorf("a refused reading: %+v", got.Volumes)
	}
}

// A pinned pod the hub cannot read, or a problem of the whole reading,
// leaves the list said as not whole, never as nothing pinned.
func TestPinnedPodsTheHubCannotReadAreNotNonePinned(t *testing.T) {
	ver := &linkv1alpha1.ObservedObject{Machine: stepMachine, Kind: content.KindVersion}
	for name, v := range map[string]View{
		"no names": {Objects: []*linkv1alpha1.ObservedObject{ver, {Machine: stepMachine, Kind: content.KindPinnedPod}}},
		"the cluster's reading": {Objects: []*linkv1alpha1.ObservedObject{ver},
			Problems: []*linkv1alpha1.Problem{{What: content.KindPinnedPod, Code: "read-failed"}}},
	} {
		if p := PinnedOf("cl-1", v, []string{stepMachine}); !p.Unread || p.Denied || len(p.Machines) != 0 {
			t.Errorf("%s: %+v", name, p)
		}
	}
	// The account may not list volumes: said as such, so that the answer
	// can name the way to the right.
	denied := View{Objects: []*linkv1alpha1.ObservedObject{ver}, Problems: []*linkv1alpha1.Problem{{What: content.KindPinnedPod, Code: "permission-denied"}}}
	if p := PinnedOf("cl-1", denied, []string{stepMachine}); !p.Unread || !p.Denied {
		t.Errorf("denied: %+v", p)
	}
}

// A snapshot of the current session with no mark that its pass read the
// volumes (a manage agent of an earlier build) leaves the check unknown,
// never "no pod pinned".
func TestPinnedPodsWithoutTheReadMarkSayNothing(t *testing.T) {
	f := newHeldFixture(t, true)
	clear := func(s string) *linkv1alpha1.ObservedValue {
		return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
	}
	v := View{Objects: []*linkv1alpha1.ObservedObject{{Machine: stepMachine, Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: clear("v1.14.5")}}}}}
	o, _, err := ObservationOf(f.ctx, "cl-1", v, f.clock)
	if err != nil {
		t.Fatal(err)
	}
	o.Pinned.Epoch = f.epoch
	f.write(func(q store.Queries) error {
		_, err := WriteObservation(f.ctx, q, "cl-1", o, f.clock)
		return err
	})
	f.s.versions = upgradetargets.Fixed{List: upgradetargets.List{Versions: []string{"v1.14.7"}, Source: server.TalosVersionSourceFile, ListedAt: f.clock}}
	resp, err := f.s.GetUpgradeTargets(f.ctx, server.GetUpgradeTargetsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	if got := resp.(server.GetUpgradeTargets200JSONResponse); got.Volumes.Reason != server.UpgradeCheckReasonPinnedUnread {
		t.Fatalf("no mark: %+v", got.Volumes)
	}
}
