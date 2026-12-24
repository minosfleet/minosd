package apiserver

import (
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// rang are the kinds of the cluster's notifications, oldest first, a waiting
// version with its number.
func (h *chosenHub) rang() (out []string) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		ns, err := q.ListNotifications(h.ctx)
		for _, n := range slices.Backward(ns) {
			k := n.Kind
			if v := notificationView(n); v.IntentVersion != nil {
				k += string(rune('0' + *v.IntentVersion))
			}
			out = append(out, k)
		}
		return err
	})
	return out
}

func (h *chosenHub) wantRang(what string, want ...string) {
	h.t.Helper()
	if got := h.rang(); !slices.Equal(got, want) {
		h.t.Errorf("%s: rang %v, want %v", what, got, want)
	}
}

func (h *chosenHub) lead(by string) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		return q.PutClusterLead(h.ctx, store.ClusterLead{ClusterID: "cl-1", LeadBy: by, State: store.LeadActive, Source: "git: fleet", TokenID: "tk-1",
			ChangedAt: store.Micros(h.clock), ChangedByKind: "anonymous", Etag: "e-lead"})
	})
}

// The bell rings when the first machine of a cluster differs by a change
// made outside minosd: not for the next machine, not for the same machine
// read again after a gap, and not again within the hour.
func TestTheBellRingsOnceWhenAClusterLeavesItsConfiguration(t *testing.T) {
	h := handHub(t, "role")
	reached := []string{"ly-1"}
	at := func(d time.Duration) time.Time { return h.clock.Add(d) }
	for _, id := range h.ids[:2] {
		h.handReport(id, server.IntentMatches, reached, at(-3*time.Hour))
	}
	h.wantRang("in sync")
	h.handReport(h.ids[0], server.IntentDiffers, reached, at(-150*time.Minute))
	h.wantRang("the first machine", "outOfSync")
	h.handReport(h.ids[1], server.IntentDiffers, reached, at(-89*time.Minute))
	h.wantRang("the second, later than an hour", "outOfSync")
	// Alone, and set aside while it could not be read.
	h.handReport(h.ids[1], server.IntentMatches, reached, at(-85*time.Minute))
	h.handNotCompared(h.ids[0])
	h.handReport(h.ids[0], server.IntentDiffers, reached, at(-80*time.Minute))
	h.wantRang("the same machine after a gap", "outOfSync")
	h.handReport(h.ids[0], server.IntentMatches, reached, at(-79*time.Minute))
	h.handReport(h.ids[0], server.IntentDiffers, reached, at(-70*time.Minute))
	h.wantRang("back in sync and out again, later than an hour", "outOfSync", "outOfSync")
	h.handReport(h.ids[0], server.IntentMatches, reached, at(-65*time.Minute))
	h.handReport(h.ids[0], server.IntentDiffers, reached, at(-60*time.Minute))
	h.wantRang("within the hour", "outOfSync", "outOfSync")
}

// A version rings when an external writer sent it and it would change a
// machine, once; one saved in the hub does not: who saved it is about to
// apply it.
func TestTheBellRingsForAVersionFromOutside(t *testing.T) {
	reached := []string{"ly-1"}
	h := handHub(t, "role")
	h.handReport(h.ids[0], server.IntentMatches, reached, h.clock.Add(-9*time.Minute))
	h.handVersion(2)
	h.handReport(h.ids[0], server.IntentDiffers, reached, h.clock.Add(-8*time.Minute))
	h.wantRang("a version saved in the hub")
	h.lead(store.LeadExternal)
	h.handVersion(3)
	h.handReport(h.ids[1], server.IntentMatches, reached, h.clock.Add(-7*time.Minute))
	h.wantRang("a version that changes nothing there")
	h.handReport(h.ids[0], server.IntentDiffers, reached, h.clock.Add(-6*time.Minute))
	h.handReport(h.ids[1], server.IntentDiffers, reached, h.clock.Add(-5*time.Minute))
	h.wantRang("the version, then a change by hand", "versionWaits3", "outOfSync")
}

// While an apply is open the machines change by it.
func TestTheBellIsSilentWhileAnApplyRuns(t *testing.T) {
	h := handHub(t, "role")
	reached := []string{"ly-1"}
	h.lead(store.LeadExternal)
	h.handReport(h.ids[0], server.IntentMatches, reached, h.clock.Add(-9*time.Minute))
	h.write(func(q store.Queries) error {
		at := store.Micros(h.clock.Add(-8 * time.Minute))
		return q.InsertApplyRequest(h.ctx, store.ApplyRequest{ID: "ar-open", ClusterID: "cl-1", IntentVersion: 1, IntentDigest: "d", State: string(server.ApplyPending),
			RequestedByKind: "anonymous", CreatedAt: at, UpdatedAt: at, Machines: "[]"})
	})
	h.handReport(h.ids[0], server.IntentDiffers, reached, h.clock.Add(-7*time.Minute))
	h.wantRang("an open apply")
}

// A cluster's read says who leads its configuration.
func TestAClusterSaysWhoLeadsIt(t *testing.T) {
	h := handHub(t, "role")
	reads := func(want server.LeadBy) {
		t.Helper()
		r, err := h.s.GetCluster(h.ctx, server.GetClusterRequestObject{Id: "cl-1"})
		c, ok := r.(server.GetCluster200JSONResponse)
		if err != nil || !ok || c.Body.LeadBy != want {
			t.Errorf("read %+v (%v), want led by %s", r, err, want)
		}
	}
	reads(server.LeadByHub)
	h.lead(store.LeadExternal)
	reads(server.LeadByExternal)
}
