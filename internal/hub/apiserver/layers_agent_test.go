package apiserver

import (
	"errors"
	"testing"

	"github.com/minosfleet/minosd/internal/api/server"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

func layerLabel(key, v string) string {
	return "machine:\n  nodeLabels:\n    " + key + ": \"" + v + "\"\n"
}

// withLayers gives the chosen hub's intent (version 1) layers: one for the
// workers, one for the first worker, one for a machine that left.
func withLayers(h *chosenHub) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		for _, l := range []store.IntentLayer{
			// Written in another order than they take effect.
			{ID: "ly-m", Target: `{"kind":"machine","machineId":"` + h.ids[1] + `"}`, Patches: layerLabel("example.com/apply", "3") + "    example.com/m: x\n"},
			{ID: "ly-gone", Target: `{"kind":"machine","machineId":"mc-0000000000000000"}`, Patches: layerLabel("example.com/gone", "1")},
			{ID: "ly-r", Target: `{"kind":"role","role":"worker"}`, Patches: layerLabel("example.com/apply", "2")},
			{ID: "ly-l", Target: `{"kind":"labels","labels":{"pool":"a"}}`, Patches: layerLabel("example.com/pool", "a")},
		} {
			l.ClusterID, l.SavedByKind, l.Etag = "cl-1", "anonymous", "e"
			if err := q.PutIntentLayer(h.ctx, l); err != nil {
				return err
			}
		}
		return nil
	})
}

func (h *chosenHub) linkIntent() (*linkv1alpha1.ClusterIntent, bool) {
	h.t.Helper()
	var (
		in     *linkv1alpha1.ClusterIntent
		layers bool
	)
	if err := h.db.Read(h.ctx, func(q store.Queries) (err error) {
		in, layers, err = LinkIntent(h.ctx, q, "cl-1")
		return err
	}); err != nil {
		h.t.Fatal(err)
	}
	return in, layers
}

// agentSays is a Hello of the cluster's agent: a new session, in which the
// agent says that it builds from settings, and whether it takes layers. It
// returns the session's epoch.
func (h *chosenHub) agentSays(layers bool) int64 { h.t.Helper(); return h.agentSession(layers, true) }

// agentSession is agentSays, with whether the agent builds from settings.
func (h *chosenHub) agentSession(layers, settings bool) int64 {
	h.t.Helper()
	var epoch int64
	h.write(func(q store.Queries) (err error) {
		if _, err := q.GetLinkBinding(h.ctx, "b0000000000000000000000000000001"); errors.Is(err, store.ErrNotFound) {
			if err := q.InsertLinkBinding(h.ctx, "b0000000000000000000000000000001", "cl-1", store.Micros(h.clock)); err != nil {
				return err
			}
			if _, err := q.ActivateLinkBinding(h.ctx, "b0000000000000000000000000000001"); err != nil {
				return err
			}
		}
		if epoch, err = q.OpenLinkSession(h.ctx, "cl-1", "b0000000000000000000000000000001", "s1"); err != nil {
			return err
		}
		var said int64
		if layers {
			said = epoch
		}
		if _, err = h.link.Mode(h.ctx, q, "cl-1", true, true, said, 0, h.clock); err != nil || !settings {
			return err
		}
		_, err = q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch)
		return err
	})
	return epoch
}

// The agent is given the layers in the order they take effect, each target
// resolved to what it can match: a machine to the address the agent's
// snapshots name it by, a machine the hub cannot resolve to none. The set
// is named by a digest of its own, and the link is told whether the agent
// said it takes layers.
func TestTheAgentIsGivenTheLayersResolved(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	text, _ := h.linkIntent()
	withLayers(h)
	h.agentSays(false)
	in, takes := h.linkIntent()
	if takes {
		t.Error("an agent that did not say so takes layers")
	}
	var order []string
	for _, l := range in.GetLayers() {
		order = append(order, l.GetId())
	}
	if want := []string{"ly-r", "ly-l", "ly-gone", "ly-m"}; !equal(order, want) {
		t.Errorf("the layers in the order %v, want %v", order, want)
	}
	for _, l := range in.GetLayers() {
		switch l.GetId() {
		case "ly-m":
			if l.GetMachine().GetAddress() != "10.5.0.3" || l.GetRank() != 3 {
				t.Errorf("the machine layer: %v", l)
			}
		case "ly-gone":
			if l.GetMachine() == nil || l.GetMachine().GetAddress() != "" {
				t.Errorf("a machine layer of a machine that left: %v", l)
			}
		case "ly-r":
			if l.GetRole().GetRole() != "worker" || l.GetRank() != 1 {
				t.Errorf("the role layer: %v", l)
			}
		case "ly-l":
			if l.GetLabels().GetLabels()["pool"] != "a" || l.GetRank() != 2 {
				t.Errorf("the label layer: %v", l)
			}
		}
		if l.GetDigest() != intent.Digest(l.GetPatches()) {
			t.Errorf("layer %s: its digest is not its text's", l.GetId())
		}
	}
	if in.GetDigest() == text.GetDigest() || in.GetDigest() == intent.Digest(in.GetPatches()) {
		t.Error("the set with layers is named by the text's digest")
	}
	h.agentSays(true)
	if _, takes := h.linkIntent(); !takes {
		t.Error("the agent said it takes layers and the link is not told")
	}
}

// An apply request on an intent with layers is refused while the agent has
// not said in its session that it takes them, and fails at the offer when
// the agent's session no longer says it, so that the text is never applied
// without its layers. A layer for a machine the hub cannot name now refuses
// the request at create and fails it at the offer.
func TestNoRequestOnLayersReachesAnAgentThatDoesNotTakeThem(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	withLayers(h)
	conflict := func(want server.ApplyConflict) {
		t.Helper()
		resp := h.create()
		p, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse)
		if !ok || p.Conflict != want {
			t.Fatalf("want 409 %s, got %#v", want, resp)
		}
	}
	reason := func(id string, want server.ApplyRequestReason) {
		t.Helper()
		var row store.ApplyRequest
		if err := h.db.Read(h.ctx, func(q store.Queries) (err error) {
			row, err = q.GetApplyRequest(h.ctx, id)
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if row.State != string(server.ApplyFailed) || row.Reason.String != string(want) {
			t.Errorf("the request after the offer: %s %s, want failed %s", row.State, row.Reason.String, want)
		}
	}
	offerIn := func(epoch int64) *linkv1alpha1.ApplyOffer {
		t.Helper()
		var o *linkv1alpha1.ApplyOffer
		h.write(func(q store.Queries) (err error) {
			o, _, err = h.link.Offer(h.ctx, q, "cl-1", epoch, h.clock)
			return err
		})
		return o
	}
	h.agentSays(false)
	conflict(server.ApplyConflictAgentCannotLayer)
	e1 := h.agentSays(true)
	// ly-gone is for a machine that is not in the cluster's view.
	conflict(server.ApplyConflictMachineLayerUnresolved)
	h.write(func(q store.Queries) error { _, err := q.DeleteIntentLayer(h.ctx, "cl-1", "ly-gone"); return err })
	h.compared(1, h.ids...)
	r := h.made(h.create())
	set, _ := h.linkIntent()
	if o := offerIn(e1); o == nil || o.GetIntentDigest() != set.GetDigest() || o.GetIntentVersion() != 1 {
		t.Fatalf("the offer of a request on layers: %v, the set is %s", o, set.GetDigest())
	}
	// A later Hello that does not say it takes the capability back.
	h.write(func(q store.Queries) error {
		_, err := h.link.Mode(h.ctx, q, "cl-1", true, true, 0, 0, h.clock)
		return err
	})
	conflict(server.ApplyConflictAgentCannotLayer)
	if o := offerIn(e1); o != nil {
		t.Fatalf("offered to an agent that does not take layers: %v", o)
	}
	reason(r.Id, server.ApplyReasonAgentCannotLayer)

	// An intent of layers only takes a request of an agent that takes
	// them; the machine of its machine layer leaves the view before the
	// offer, and the request fails.
	h.write(func(q store.Queries) error {
		row := h.settingsRow("", 1)
		row.Digest = ""
		return q.PutClusterIntent(h.ctx, row)
	})
	h.compared(1, h.ids...)
	e3 := h.agentSays(true)
	r = h.made(h.create())
	h.write(func(q store.Queries) error { _, err := q.DeleteMachine(h.ctx, h.ids[1]); return err })
	if o := offerIn(e3); o != nil {
		t.Fatalf("offered with a machine layer the hub cannot resolve: %v", o)
	}
	reason(r.Id, server.ApplyReasonMachineLayerUnresolved)
}

// A report names each path under the part whose value the machine is held
// to; the hub holds it to what it can tell, and counts a machine only for
// the paths that reach it.
func TestAReportOfLayersIsHeldToWhatReachesTheMachine(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	withLayers(h)
	set, _ := h.linkIntent()
	label := func(key string) intent.Path {
		return intent.Path{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/` + key + `"`}
	}
	apply, m, pool := label("apply"), label("m"), label("pool")
	entry := func(p intent.Path, layer string) *linkv1alpha1.IntentPathResult {
		return &linkv1alpha1.IntentPathResult{Document: p.Document, Path: p.Path, State: linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS, Layer: layer}
	}
	// The role and label layers each machine is reached by.
	reached := map[string][]string{"10.5.0.3": {"ly-r"}, "10.5.0.4": {"ly-r", "ly-l"}}
	reports := &IntentReports{Store: h.db}
	report := func(machine string, es ...*linkv1alpha1.IntentPathResult) error {
		req := &linkv1alpha1.IntentReportRequest{Epoch: 1, Stream: "s", Machine: machine, IntentVersion: 1, IntentDigest: set.GetDigest(), TalosVersion: "v1.14.5", Whole: true, ReachedLayers: reached[machine], Paths: es}
		write, err := reports.Prepare(h.ctx, "cl-1", req, h.clock)
		if err != nil {
			return err
		}
		return h.db.Write(h.ctx, func(q store.Queries) error {
			_, _, err := write(h.ctx, q)
			return err
		})
	}
	for _, c := range []struct {
		name    string
		machine string
		entries []*linkv1alpha1.IntentPathResult
	}{
		{"the text's path where its machine layer wins", "10.5.0.3", []*linkv1alpha1.IntentPathResult{entry(apply, ""), entry(m, "ly-m")}},
		{"a machine layer left out", "10.5.0.3", []*linkv1alpha1.IntentPathResult{entry(apply, "ly-r")}},
		{"another machine's layer", "10.5.0.4", []*linkv1alpha1.IntentPathResult{entry(apply, "ly-m"), entry(m, "ly-m")}},
		{"a layer the intent does not hold", "10.5.0.4", []*linkv1alpha1.IntentPathResult{entry(apply, "ly-x")}},
		{"a role layer's path under the text", "10.5.0.4", []*linkv1alpha1.IntentPathResult{entry(apply, ""), entry(pool, "ly-r")}},
	} {
		if err := report(c.machine, c.entries...); !errors.Is(err, content.ErrRefused) {
			t.Errorf("%s: %v, want refused", c.name, err)
		}
	}
	// Taken: the first worker under its machine layer, the second under
	// the role layer and the pool's, the control plane under the text.
	for machine, es := range map[string][]*linkv1alpha1.IntentPathResult{
		"10.5.0.3": {entry(apply, "ly-m"), entry(m, "ly-m")},
		"10.5.0.4": {entry(apply, "ly-r"), entry(pool, "ly-l")},
		"10.5.0.2": {entry(apply, "")},
	} {
		if err := report(machine, es...); err != nil {
			t.Errorf("the report of %s: %v", machine, err)
		}
	}
	resp, err := h.s.ListIntentPaths(h.ctx, server.ListIntentPathsRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]server.IntentPathSummary{}
	for _, s := range resp.(server.ListIntentPaths200JSONResponse).Items {
		got[strOf(s.LayerId)+" "+s.Path] = s
	}
	for key, want := range map[string][2]int32{
		" " + apply.Path:                {1, 0}, // the control plane; the workers are held to their layers
		"ly-r " + apply.Path:            {1, 0}, // the second worker; the first is held to its machine layer
		"ly-m " + apply.Path:            {1, 0},
		"ly-m " + m.Path:                {1, 0},
		"ly-l " + pool.Path:             {1, 0},
		"ly-gone " + label("gone").Path: {0, 0},
	} {
		s, ok := got[key]
		if !ok || s.Differs != want[0] || s.NotCompared != want[1] {
			t.Errorf("the summary %q: %+v, want differs %d, not compared %d", key, s, want[0], want[1])
		}
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func strOf(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// The word that the agent takes layers belongs to the session it was said
// in: a later session opened through a hub that does not record it (an
// older binary on the same database) is offered no request on layers, also
// one made while the word stood.
func TestTheWordToTakeLayersDoesNotOutliveItsSession(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	withLayers(h)
	h.write(func(q store.Queries) error { _, err := q.DeleteIntentLayer(h.ctx, "cl-1", "ly-gone"); return err })
	h.agentSays(true)
	h.compared(1, h.ids...)
	r := h.made(h.create())
	var e2 int64
	h.write(func(q store.Queries) (err error) {
		if e2, err = q.OpenLinkSession(h.ctx, "cl-1", "b0000000000000000000000000000001", "s1"); err != nil {
			return err
		}
		_, err = q.SetClusterAgentIntentSettings(h.ctx, "cl-1", e2)
		return err
	})
	var o *linkv1alpha1.ApplyOffer
	h.write(func(q store.Queries) (err error) {
		o, _, err = h.link.Offer(h.ctx, q, "cl-1", e2, h.clock)
		return err
	})
	if o != nil {
		t.Fatalf("offered in a session whose Hello did not say it takes layers: %v", o)
	}
	var row store.ApplyRequest
	if err := h.db.Read(h.ctx, func(q store.Queries) (err error) {
		row, err = q.GetApplyRequest(h.ctx, r.Id)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if row.State != string(server.ApplyFailed) || row.Reason.String != string(server.ApplyReasonAgentCannotLayer) {
		t.Errorf("the request after the offer: %s %s, want failed %s", row.State, row.Reason.String, server.ApplyReasonAgentCannotLayer)
	}
}
