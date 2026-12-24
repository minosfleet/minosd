package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"log/slog"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// chosenHub is a hub whose cluster cl-1 takes apply requests, with an
// agent in the manage mode (that takes chosen machines when chooses), an
// intent of version 1, and machines at the addresses given, the first a
// control plane.
type chosenHub struct {
	extra int64 // the differences not named in the reports handValues makes
	t     *testing.T
	ctx   context.Context
	db    store.Store
	s     *Server
	link  *ApplyLink
	clock time.Time
	ids   []string
}

func newChosenHub(t *testing.T, chooses bool, addrs ...string) *chosenHub {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	h := &chosenHub{t: t, ctx: ctx, db: db, link: &ApplyLink{}, clock: time.Date(2026, 11, 27, 1, 0, 0, 0, time.UTC)}
	text := "machine:\n  nodeLabels:\n    example.com/apply: \"1\"\n"
	h.write(func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(h.clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		if _, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, chooses, 0, 0); err != nil {
			return err
		}
		for i, a := range addrs {
			role := server.Worker
			if i == 0 {
				role = server.Controlplane
			}
			id := MachineID("cl-1", a)
			h.ids = append(h.ids, id)
			// The view names a machine by its host name and reads it at the
			// first of its addresses, from which its id is made.
			doc, err := json.Marshal(server.Machine{Id: id, ClusterId: "cl-1", Hostname: "node-" + strconv.Itoa(i), Role: role, Addresses: []string{a, "10.99.0." + strconv.Itoa(i+1)}, LastSeenAt: h.clock,
				Versions: server.MachineVersions{Talos: "v1.14.5", Extensions: []server.MachineExtension{}}, Stage: server.MachineStageRunning})
			if err != nil {
				return err
			}
			if err := q.UpsertMachine(ctx, store.Machine{ID: id, ClusterID: "cl-1", Doc: string(doc)}); err != nil {
				return err
			}
		}
		row := h.settingsRow(text, 1)
		row.Etag = "e"
		return q.PutClusterIntent(ctx, row)
	})
	s, err := New(Options{Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s.now = func() time.Time { return h.clock }
	h.s = s
	epoch := h.agentSays(true)
	h.write(func(q store.Queries) error { _, err := q.SetClusterAgentIntentMembers(ctx, "cl-1", epoch); return err })
	if !chooses {
		h.write(func(q store.Queries) error {
			_, err := h.link.Mode(ctx, q, "cl-1", true, false, 0, 0, h.clock)
			return err
		})
	}
	h.compared(1, h.ids...)
	return h
}

// settingsRow is an intent of the text at a version, over Talos 1.14's
// base, covering every machine of the hub.
func (h *chosenHub) settingsRow(text string, version int64) store.ClusterIntent {
	return store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: version, Digest: intent.Digest(text), Form: intent.FormSettings, Contract: "1.14",
		SavedByKind: "anonymous", Etag: "e2", MachineIds: h.covers(), CoversBy: store.CoversImport}
}

// compared keeps a comparison of the intent now, at the version, for each
// machine, with the paths that differ.
func (h *chosenHub) compared(version int64, ids ...string) {
	h.t.Helper()
	h.comparedWith(version, nil, ids...)
}

func (h *chosenHub) comparedWith(version int64, paths []server.IntentPathResult, ids ...string) {
	h.t.Helper()
	b, err := json.Marshal(append([]server.IntentPathResult{}, paths...))
	if err != nil {
		h.t.Fatal(err)
	}
	h.write(func(q store.Queries) error {
		set, _, err := readIntentSet(h.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err := q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: version, IntentDigest: set.digest,
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock), Paths: string(b)}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (h *chosenHub) write(fn func(q store.Queries) error) {
	h.t.Helper()
	if err := h.db.Write(h.ctx, fn); err != nil {
		h.t.Fatal(err)
	}
}

func (h *chosenHub) create(ids ...string) server.CreateApplyRequestResponseObject {
	h.t.Helper()
	body := &server.ApplyRequestCreate{IntentVersion: 1}
	if ids != nil {
		body.MachineIds = &ids
	}
	key := "k-" + time.Now().Format("150405.000000000")
	resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: body,
		Params: server.CreateApplyRequestParams{IdempotencyKey: &key}})
	if err != nil {
		h.t.Fatal(err)
	}
	return resp
}

func (h *chosenHub) made(resp server.CreateApplyRequestResponseObject) server.ApplyRequest {
	h.t.Helper()
	r, ok := resp.(server.CreateApplyRequest201JSONResponse)
	if !ok {
		h.t.Fatalf("the request was not made: %#v", resp)
	}
	return r.Body
}

func (h *chosenHub) offer() *linkv1alpha1.ApplyOffer {
	h.t.Helper()
	var o *linkv1alpha1.ApplyOffer
	h.write(func(q store.Queries) (err error) {
		o, _, err = h.link.Offer(h.ctx, q, "cl-1", 1, h.clock)
		return err
	})
	return o
}

func (h *chosenHub) progress(r *linkv1alpha1.ApplyProgressRequest) error {
	h.t.Helper()
	return h.db.Write(h.ctx, func(q store.Queries) error {
		_, _, _, err := h.link.Progress(h.ctx, q, "cl-1", r, h.clock)
		return err
	})
}

func (h *chosenHub) read(id string) server.ApplyRequest {
	h.t.Helper()
	got, err := h.s.GetApplyRequest(h.ctx, server.GetApplyRequestRequestObject{ClusterId: "cl-1", Id: id})
	if err != nil {
		h.t.Fatal(err)
	}
	return server.ApplyRequest(got.(server.GetApplyRequest200JSONResponse))
}

// A request names machines by their ids; the hub keeps them, reads them
// back as sent, and offers the agent the addresses it names them by, in a
// reply of their own.
func TestARequestOfChosenMachinesIsKeptAndOffered(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	r := h.made(h.create(h.ids[2], h.ids[0]))
	if r.MachineIds == nil || !slices.Equal(*r.MachineIds, []string{h.ids[2], h.ids[0]}) {
		t.Errorf("the request's machines: %v", r.MachineIds)
	}
	if got := h.read(r.Id); got.MachineIds == nil || !slices.Equal(*got.MachineIds, []string{h.ids[2], h.ids[0]}) {
		t.Errorf("the machines read back: %v", got.MachineIds)
	}
	o := h.offer()
	if o == nil || !slices.Equal(o.GetMachines(), []string{"10.5.0.4", "10.5.0.2"}) {
		t.Errorf("the offer: %v", o)
	}

	// A request that names none is of every machine the intent covers, and
	// is kept and offered as those: a machine that joins later is not in it.
	h = newChosenHub(t, true, "10.5.0.2")
	if r := h.made(h.create()); r.MachineIds == nil || !slices.Equal(*r.MachineIds, h.ids) {
		t.Errorf("a request of every machine: %v", r.MachineIds)
	}
	if o := h.offer(); o == nil || !slices.Equal(o.GetMachines(), []string{"10.5.0.2"}) {
		t.Errorf("the offer of every machine: %v", o)
	}
}

// Machines that are not the cluster's now, or named twice, are refused
// with 422 and the rule; nothing is made.
func TestChosenMachinesAreHeldToTheCluster(t *testing.T) {
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	other := MachineID("cl-2", "10.5.0.3")
	// A machine whose id is not the one its address makes: the hub cannot
	// tell the agent which machine it is, and does not take it.
	stray := MachineID("cl-1", "uuid-of-another")
	byName := MachineID("cl-1", "10.5.0.8")
	h.write(func(q store.Queries) error {
		doc, err := json.Marshal(server.Machine{Id: stray, ClusterId: "cl-1", Hostname: "10.5.0.9", Role: server.Worker, Addresses: []string{"10.5.0.9"},
			LastSeenAt: h.clock, Versions: server.MachineVersions{Talos: "v1.14.5", Extensions: []server.MachineExtension{}}, Stage: server.MachineStageRunning})
		if err != nil {
			return err
		}
		if err := q.UpsertMachine(h.ctx, store.Machine{ID: stray, ClusterID: "cl-1", Doc: string(doc)}); err != nil {
			return err
		}
		// A machine whose host name is the address its id is made from, and
		// whose first address is another: the host name is never taken for
		// the address.
		doc, err = json.Marshal(server.Machine{Id: byName, ClusterId: "cl-1", Hostname: "10.5.0.8", Role: server.Worker, Addresses: []string{"10.5.0.7"},
			LastSeenAt: h.clock, Versions: server.MachineVersions{Talos: "v1.14.5", Extensions: []server.MachineExtension{}}, Stage: server.MachineStageRunning})
		if err != nil {
			return err
		}
		return q.UpsertMachine(h.ctx, store.Machine{ID: byName, ClusterID: "cl-1", Doc: string(doc)})
	})
	for name, c := range map[string]struct {
		ids  []string
		rule server.ApplyMachinesRule
	}{
		"unknown":                          {[]string{h.ids[0], "mc-0000000000000000"}, server.ApplyMachinesUnknown},
		"of another cluster":               {[]string{other}, server.ApplyMachinesUnknown},
		"not named by its address":         {[]string{stray}, server.ApplyMachinesUnknown},
		"an address only as its host name": {[]string{byName}, server.ApplyMachinesUnknown},
		// An empty list is no choice, never a request of every machine,
		// also without the contract's validator in front.
		"none":                   {[]string{}, server.ApplyMachinesNone},
		"twice":                  {[]string{h.ids[1], h.ids[1]}, server.ApplyMachinesTwice},
		"twice and also unknown": {[]string{"mc-x", "mc-x"}, server.ApplyMachinesTwice},
	} {
		resp := h.create(c.ids...)
		p, ok := resp.(server.CreateApplyRequest422ApplicationProblemPlusJSONResponse)
		if !ok || p.Rule == nil || *p.Rule != c.rule {
			t.Errorf("%s: %#v", name, resp)
		}
	}
	if o := h.offer(); o != nil {
		t.Errorf("a refused request was made: %v", o)
	}
}

// An agent that did not say it takes chosen machines is given no request,
// each being of chosen machines: the create is refused, and one made before its agent changed
// fails at the offer, never offered as a request of every machine.
func TestAnAgentThatCannotChooseIsGivenNoChosenRequest(t *testing.T) {
	h := newChosenHub(t, false, "10.5.0.2", "10.5.0.3")
	for _, resp := range []server.CreateApplyRequestResponseObject{h.create(h.ids[1]), h.create()} {
		if c, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.ApplyConflictAgentCannotChoose {
			t.Errorf("a request of an agent that cannot choose: %#v", resp)
		}
	}

	h = newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	r := h.made(h.create(h.ids[1]))
	h.write(func(q store.Queries) error {
		_, err := h.link.Mode(h.ctx, q, "cl-1", true, false, 0, 0, h.clock)
		return err
	})
	if o := h.offer(); o != nil {
		t.Errorf("a chosen request was offered to an agent that cannot choose: %v", o)
	}
	if got := h.read(r.Id); got.State != server.ApplyFailed || got.Reason == nil || *got.Reason != server.ApplyReasonAgentCannotChoose {
		t.Errorf("the request: %s %v", got.State, got.Reason)
	}
}

// What the agent reports of a request of chosen machines is held to them:
// a machine not chosen is reported notChosen and nothing else, a chosen
// one never notChosen, and the end names every chosen machine. It ends
// done with the others not chosen.
func TestReportsAreHeldToTheChosenMachines(t *testing.T) {
	step := func(m, state string) *linkv1alpha1.MachineStep {
		return &linkv1alpha1.MachineStep{Machine: m, State: state}
	}
	report := func(id string, ended bool, refused string, ms ...*linkv1alpha1.MachineStep) *linkv1alpha1.ApplyProgressRequest {
		p := linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING
		if ended {
			p = linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED
		}
		return &linkv1alpha1.ApplyProgressRequest{Epoch: 1, Stream: "s", Request: id, Phase: p, Machines: ms, Refused: refused}
	}
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3", "10.5.0.4")
	r := h.made(h.create(h.ids[1]))
	h.offer()
	for name, p := range map[string]*linkv1alpha1.ApplyProgressRequest{
		"a machine not chosen applying":  report(r.Id, false, "", step("10.5.0.2", "applying")),
		"a machine not chosen confirmed": report(r.Id, true, "", step("10.5.0.2", "confirmed"), step("10.5.0.3", "confirmed")),
		"the chosen machine not chosen":  report(r.Id, false, "", step("10.5.0.3", "notChosen")),
		"an end without the chosen":      report(r.Id, true, "", step("10.5.0.2", "notChosen"), step("10.5.0.4", "notChosen")),
		"an end of no machine at all":    report(r.Id, true, ""),
	} {
		if err := h.progress(p); err == nil {
			t.Errorf("%s: kept", name)
		}
	}
	if got := h.read(r.Id); got.State != server.ApplySent {
		t.Errorf("a refused report changed the request: %s", got.State)
	}
	if err := h.progress(report(r.Id, false, "", step("10.5.0.3", "applying"))); err != nil {
		t.Errorf("the chosen machine's step: %v", err)
	}
	if err := h.progress(report(r.Id, true, "", step("10.5.0.2", "notChosen"), step("10.5.0.3", "confirmed"), step("10.5.0.4", "notChosen"))); err != nil {
		t.Errorf("the end: %v", err)
	}
	got := h.read(r.Id)
	if got.State != server.ApplyDone || len(got.Machines) != 3 || got.Machines[0].State != server.MachineApplyNotChosen ||
		got.Machines[0].MachineId == nil || *got.Machines[0].MachineId != h.ids[0] {
		t.Errorf("the end of the request: %+v", got)
	}

	// The agent's refusal of a chosen machine that is gone ends it failed
	// with that reason.
	h = newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	r = h.made(h.create(h.ids[1]))
	h.offer()
	if err := h.progress(report(r.Id, true, string(server.ApplyReasonChosenMachineGone))); err != nil {
		t.Fatal(err)
	}
	if got := h.read(r.Id); got.State != server.ApplyFailed || got.Reason == nil || *got.Reason != server.ApplyReasonChosenMachineGone {
		t.Errorf("a chosen machine gone: %s %v", got.State, got.Reason)
	}
}

// covers is every machine of the hub as the machines an intent of the
// whole form covers.
func (h *chosenHub) covers() sql.NullString {
	b, err := json.Marshal(h.ids)
	if err != nil {
		h.t.Fatal(err)
	}
	return sql.NullString{String: string(b), Valid: true}
}
