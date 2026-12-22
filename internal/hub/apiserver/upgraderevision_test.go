package apiserver

import (
	"encoding/json"
	"errors"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

const upMachine = "10.5.0.2"

// offered gives the cluster's open request to the session.
func (f *upFixture) offered() *linkv1alpha1.UpgradeOffer {
	f.t.Helper()
	var offer *linkv1alpha1.UpgradeOffer
	f.write(func(q store.Queries) (err error) {
		offer, _, _, _, err = f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		return err
	})
	return offer
}

// report sends a report of the request in the fixture's session; the
// machine is upMachine in state, its Node UID uid.
func (f *upFixture) report(id string, rev uint64, phase linkv1alpha1.UpgradePhase, reason, refused, state, uid string) (known, stop bool, err error) {
	f.t.Helper()
	req := &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: id, Phase: phase, Reason: reason, Refused: refused, Revision: rev}
	if state != "" {
		req.Machines = []*linkv1alpha1.UpgradeMachineStep{{Machine: upMachine, ControlPlane: true, State: state, Reason: "cordonedByRun", NodeUid: uid,
			FromVersion: "v1.14.6", StartedMicros: store.Micros(f.clock)}}
	}
	werr := f.db.Write(f.ctx, func(q store.Queries) (err error) {
		known, stop, _, _, err = f.link.Progress(f.ctx, q, "cl-1", req, f.clock)
		return err
	})
	return known, stop, werr
}

// stored is the request as the store holds it, with its machines.
func (f *upFixture) stored(id string) (store.UpgradeRequest, []upgradeMachine) {
	f.t.Helper()
	var r store.UpgradeRequest
	f.write(func(q store.Queries) (err error) {
		r, err = q.GetUpgradeRequest(f.ctx, id)
		return err
	})
	var ms []upgradeMachine
	if err := json.Unmarshal([]byte(r.Machines), &ms); err != nil {
		f.t.Fatal(err)
	}
	return r, ms
}

const (
	upRun   = linkv1alpha1.UpgradePhase_UPGRADE_PHASE_RUNNING
	upEnd   = linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED
	nodeOne = "0f0e0d0c-0b0a-4908-8706-050403020100"
)

// A report whose revision is not higher than one the hub took of the
// request in its session is answered taken and changes nothing: a late
// copy of an older report never moves a machine back (installed after
// rebooting would let the next session install it again). A takeover's
// session counts from 1 again, and gets the Node UID the run said.
func TestALateOlderReportChangesNothing(t *testing.T) {
	f := newUpFixture(t)
	r := f.created()
	if f.offered().GetRequest() != r.Id {
		t.Fatal("not offered")
	}
	for _, rp := range []struct {
		rev   uint64
		state string
	}{{1, "installing"}, {2, "installed"}, {4, "rebooting"}} {
		if known, stop, err := f.report(r.Id, rp.rev, upRun, "", "", rp.state, nodeOne); err != nil || !known || stop {
			t.Fatalf("revision %d: known %v, stop %v, %v", rp.rev, known, stop, err)
		}
	}
	// Late copies: an older revision, and the same again.
	for _, rp := range []struct {
		rev   uint64
		state string
	}{{3, "installed"}, {2, "installed"}, {4, "installed"}, {0, "installed"}} {
		known, stop, err := f.report(r.Id, rp.rev, upRun, "", "", rp.state, nodeOne)
		if err != nil || !known || stop {
			t.Errorf("a late revision %d: known %v, stop %v, %v", rp.rev, known, stop, err)
		}
		if row, ms := f.stored(r.Id); len(ms) != 1 || ms[0].State != "rebooting" || row.Revision != 4 {
			t.Errorf("a late revision %d moved the checkpoint: revision %d, %+v", rp.rev, row.Revision, ms)
		}
	}
	// A late copy of an end is not an end either.
	if _, _, err := f.report(r.Id, 2, upEnd, "machineFailed", "", "failed", nodeOne); err != nil {
		t.Fatal(err)
	}
	if row, _ := f.stored(r.Id); row.State != "running" {
		t.Errorf("a late end ended the request: %s", row.State)
	}

	// A takeover: the next session after the quiet. Its offer names the
	// Node the run cordoned; its reports count from 1.
	f.hello(true)
	f.clock = f.clock.Add(UpgradeTakeoverQuiet + time.Second)
	offer := f.offered()
	if !offer.GetTakeover() || len(offer.GetLast()) != 1 || offer.GetLast()[0].GetState() != "rebooting" || offer.GetLast()[0].GetNodeUid() != nodeOne {
		t.Fatalf("the takeover: %v", offer)
	}
	if row, _ := f.stored(r.Id); row.Revision != 0 {
		t.Errorf("the takeover kept the revision of the session before: %d", row.Revision)
	}
	if known, _, err := f.report(r.Id, 1, upRun, "", "", "checking", nodeOne); err != nil || !known {
		t.Fatalf("the takeover's first report: %v %v", known, err)
	}
	if row, ms := f.stored(r.Id); ms[0].State != "checking" || row.Revision != 1 {
		t.Errorf("the takeover's first report was not taken: %d %+v", row.Revision, ms)
	}
	// A Node UID that is not one is refused.
	if _, _, err := f.report(r.Id, 2, upRun, "", "", "checking", "node-1"); !errors.Is(err, content.ErrRefused) {
		t.Errorf("a Node UID that is not one: %v", err)
	}
}

// An agent of an earlier release numbers nothing (revision 0): its reports
// are taken in the order they come, as before.
func TestReportsWithoutARevisionAreTakenAsBefore(t *testing.T) {
	f := newUpFixture(t)
	r := f.created()
	f.offered()
	for _, s := range []string{"installing", "rebooting", "installed"} {
		if known, _, err := f.report(r.Id, 0, upRun, "", "", s, ""); err != nil || !known {
			t.Fatalf("%s: %v %v", s, known, err)
		}
		if _, ms := f.stored(r.Id); ms[0].State != s {
			t.Errorf("a report without a revision was not taken: %+v", ms)
		}
	}
}

// The word of a whole request's refusal reaches the API as refusedBecause,
// also when the agent decided it on no machine; a word not of the agent's
// list for the run's end, or said without an end, is refused.
func TestARefusalWordReachesTheAPI(t *testing.T) {
	f := newUpFixture(t)
	r := f.created()
	f.offered()
	for _, bad := range []struct {
		phase           linkv1alpha1.UpgradePhase
		reason, refused string
	}{
		{upEnd, "pathRefused", "busy"},
		{upEnd, "refused", "melted"},
		{upEnd, "machineFailed", "busy"},
		{upEnd, "", "busy"},
		{upRun, "", "busy"},
	} {
		if _, _, err := f.report(r.Id, 1, bad.phase, bad.reason, bad.refused, "", ""); !errors.Is(err, content.ErrRefused) {
			t.Errorf("%v %q with %q: %v", bad.phase, bad.reason, bad.refused, err)
		}
	}
	if known, stop, err := f.report(r.Id, 1, upEnd, "refused", "schematicUnknown", "", ""); err != nil || !known || !stop {
		t.Fatalf("the refusal: %v %v %v", known, stop, err)
	}
	row, _ := f.stored(r.Id)
	v, err := upgradeView(row, f.clock, UpgradeNotTaken, ApplyLost, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v.State != "failed" || v.Reason == nil || *v.Reason != "refused" || v.RefusedBecause == nil || *v.RefusedBecause != "schematicUnknown" {
		t.Errorf("the request: state %s, reason %v, refusedBecause %v", v.State, v.Reason, v.RefusedBecause)
	}
	// An agent of an earlier release says no word: none is shown.
	f2 := newUpFixture(t)
	r2 := f2.created()
	f2.offered()
	if _, _, err := f2.report(r2.Id, 0, upEnd, "signatureRefused", "", "", ""); err != nil {
		t.Fatal(err)
	}
	row, _ = f2.stored(r2.Id)
	if v, _ := upgradeView(row, f2.clock, UpgradeNotTaken, ApplyLost, nil); v.RefusedBecause != nil {
		t.Errorf("a word nobody said: %v", *v.RefusedBecause)
	}
}

// The words of a whole request's refusal, each with its end, are the
// agent's: its upgrade engine's endOf (internal/agent/upgrade), read from
// its source, for the reasons whose end says that no machine changed.
func TestTheRefusalWordsAreTheEngines(t *testing.T) {
	const engine = "../../agent/upgrade/upgrade.go"
	src, err := os.ReadFile(engine)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), engine, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]string{}
	var endOf *ast.FuncDecl
	for _, d := range f.Decls {
		switch d := d.(type) {
		case *ast.GenDecl:
			if d.Tok != token.CONST {
				continue
			}
			for _, sp := range d.Specs {
				v, ok := sp.(*ast.ValueSpec)
				if !ok {
					continue
				}
				for i, n := range v.Names {
					if id, ok := v.Type.(*ast.Ident); ok && (id.Name == "Reason" || id.Name == "End") && i < len(v.Values) {
						if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							values[n.Name] = strings.Trim(lit.Value, `"`)
						}
					}
				}
			}
		case *ast.FuncDecl:
			if d.Name.Name == "endOf" {
				endOf = d
			}
		}
	}
	if endOf == nil {
		t.Fatalf("%s: no endOf", engine)
	}
	want := map[string]string{}
	ast.Inspect(endOf.Body, func(n ast.Node) bool {
		cc, ok := n.(*ast.CaseClause)
		if !ok || len(cc.Body) != 1 {
			return true
		}
		ret, ok := cc.Body[0].(*ast.ReturnStmt)
		if !ok || len(ret.Results) != 1 {
			return true
		}
		id, ok := ret.Results[0].(*ast.Ident)
		if !ok {
			return true
		}
		end := values[id.Name]
		if !upgradeRefusalBefore[end] {
			return true
		}
		for _, e := range cc.List {
			r, ok := e.(*ast.Ident)
			if !ok || values[r.Name] == "" {
				t.Fatalf("%s: a case of endOf that is not a reason's constant", engine)
			}
			want[values[r.Name]] = end
		}
		return true
	})
	if len(want) == 0 || !maps.Equal(want, upgradeRefusalWords) {
		for w, e := range want {
			if upgradeRefusalWords[w] != e {
				t.Errorf("the engine's refusal %q (%s) is not the hub's (%q)", w, e, upgradeRefusalWords[w])
			}
		}
		for w := range upgradeRefusalWords {
			if want[w] == "" {
				t.Errorf("the hub's refusal %q is not the engine's", w)
			}
		}
	}
}
