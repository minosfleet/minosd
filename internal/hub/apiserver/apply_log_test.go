package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// logStand is a hub with one cluster in the manage mode, its intent, and a
// request given to its agent.
type logStand struct {
	t       *testing.T
	ctx     context.Context
	db      store.Store
	s       *Server
	link    *ApplyLink
	clock   time.Time
	request string
	path    intent.Path
}

const logIntent = "machine:\n  nodeLabels:\n    example.com/apply: \"1\"\n"

func newLogStand(t *testing.T) *logStand {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	st := &logStand{t: t, ctx: ctx, db: db, link: &ApplyLink{}, clock: time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)}
	st.putIntent(1, logIntent)
	if err := db.Write(ctx, func(q store.Queries) error {
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		_, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0, 0)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	st.s, err = New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	st.s.now = func() time.Time { return st.clock }
	created, err := st.s.CreateApplyRequest(ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 1}})
	if err != nil {
		t.Fatal(err)
	}
	r, ok := created.(server.CreateApplyRequest201JSONResponse)
	if !ok {
		t.Fatalf("create: %T", created)
	}
	st.request = r.Body.Id
	if err := db.Write(ctx, func(q store.Queries) error { _, _, err := st.link.Offer(ctx, q, "cl-1", 1, st.clock); return err }); err != nil {
		t.Fatal(err)
	}
	paths, err := intent.SetPaths(logIntent)
	if err != nil || len(paths) != 1 {
		t.Fatalf("the intent's paths: %v %v", paths, err)
	}
	st.path = paths[0]
	return st
}

func (st *logStand) putIntent(version int64, text string) {
	st.t.Helper()
	if err := st.db.Write(st.ctx, func(q store.Queries) error {
		if version == 1 {
			if err := q.InsertCluster(st.ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(st.clock), AttachmentState: "connected"}); err != nil {
				return err
			}
		}
		return q.PutClusterIntent(st.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: version, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e"})
	}); err != nil {
		st.t.Fatal(err)
	}
}

func (st *logStand) report(steps ...*linkv1alpha1.ApplyLogStep) error {
	req := &linkv1alpha1.ApplyProgressRequest{Epoch: 1, Stream: "s", Request: st.request, Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING,
		Machines: []*linkv1alpha1.MachineStep{{Machine: "10.5.0.2", ControlPlane: true, State: "applying", Steps: steps, StepsLeftOut: 2}}}
	return st.db.Write(st.ctx, func(q store.Queries) error {
		_, _, _, err := st.link.Progress(st.ctx, q, "cl-1", req, st.clock)
		return err
	})
}

func (st *logStand) read() server.MachineApplyProgress {
	st.t.Helper()
	got, err := st.s.GetApplyRequest(st.ctx, server.GetApplyRequestRequestObject{ClusterId: "cl-1", Id: st.request})
	if err != nil {
		st.t.Fatal(err)
	}
	v, ok := got.(server.GetApplyRequest200JSONResponse)
	if !ok || len(v.Machines) != 1 {
		st.t.Fatalf("read: %T %+v", got, got)
	}
	return v.Machines[0]
}

func (st *logStand) at(s int) int64 {
	return store.Micros(st.clock.Add(time.Duration(s) * time.Second))
}

func (st *logStand) fullLog() []*linkv1alpha1.ApplyLogStep {
	return []*linkv1alpha1.ApplyLogStep{
		{Step: "planned", Outcome: "done", AtMicros: st.at(-60)},
		{Step: "built", Outcome: "done", AtMicros: st.at(-50), Paths: []*linkv1alpha1.ApplyLogPath{{Document: st.path.Document, Path: st.path.Path}}, PathsLeftOut: 1},
		{Step: "sentTry", Outcome: "done", AtMicros: st.at(-40), Seconds: 150},
		{Step: "checksAfter", Outcome: "failed", AtMicros: st.at(-10), Reason: "gatesFailed", Gate: "kubeletNotReady", GateMachine: "10.5.0.3"},
	}
}

// A machine's log is kept with the request and served on its read as it
// was sent; the store gives it back after the hub is gone.
func TestTheLogIsKeptAndServed(t *testing.T) {
	st := newLogStand(t)
	if err := st.report(st.fullLog()...); err != nil {
		t.Fatal(err)
	}
	check := func(m server.MachineApplyProgress) {
		t.Helper()
		if m.Steps == nil || len(*m.Steps) != 4 || m.StepsLeftOut == nil || *m.StepsLeftOut != 2 {
			t.Fatalf("the machine's log reads %+v", m)
		}
		s := *m.Steps
		if s[0].Step != server.ApplyStepPlanned || s[0].Outcome != server.ApplyStepDone || !s[0].At.Equal(st.clock.Add(-60*time.Second)) {
			t.Errorf("step 0 reads %+v", s[0])
		}
		if s[1].Paths == nil || len(*s[1].Paths) != 1 || (*s[1].Paths)[0].Path != st.path.Path || (*s[1].Paths)[0].Document != st.path.Document ||
			s[1].PathsLeftOut == nil || *s[1].PathsLeftOut != 1 {
			t.Errorf("step 1 reads %+v", s[1])
		}
		if s[2].Seconds == nil || *s[2].Seconds != 150 {
			t.Errorf("step 2 reads %+v", s[2])
		}
		if s[3].Gate == nil || *s[3].Gate != server.ApplyGateKubeletNotReady || s[3].GateMachine == nil || *s[3].GateMachine != "10.5.0.3" ||
			s[3].Reason == nil || *s[3].Reason != server.MachineApplyReasonGatesFailed || s[3].Outcome != server.ApplyStepFailed {
			t.Errorf("step 3 reads %+v", s[3])
		}
	}
	check(st.read())
	// A fresh hub on the same store reads the same log.
	s2, err := New(Options{PatchesStart: true, Store: st.db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	s2.now = st.s.now
	st.s = s2
	check(st.read())
}

// An older agent sends no log: the machine has its state only.
func TestAMachineWithoutALog(t *testing.T) {
	st := newLogStand(t)
	if err := st.report(); err != nil {
		t.Fatal(err)
	}
	if m := st.read(); m.Steps != nil || m.State != server.MachineApplyApplying {
		t.Errorf("a machine without a log reads %+v", m)
	}
}

// A log with a word outside its closed list, past its bounds, or a path
// that is not the intent's is refused whole, and nothing of it is kept.
func TestALogOutsideItsListsIsRefused(t *testing.T) {
	ok := func(st *logStand) *linkv1alpha1.ApplyLogStep {
		return &linkv1alpha1.ApplyLogStep{Step: "checksAfter", Outcome: "failed", AtMicros: st.at(-1), Gate: "etcdUnhealthy", GateMachine: "10.5.0.2"}
	}
	cases := []struct {
		name string
		edit func(st *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep
	}{
		{"an unknown step", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Step = "rebooted"
			return nil
		}},
		{"an unknown outcome", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Outcome = "maybe"
			return nil
		}},
		{"an unknown gate", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Gate = "diskFull"
			return nil
		}},
		{"an unknown reason", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Reason = "talosSaidSo"
			return nil
		}},
		{"a gate on a step done", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Outcome = "done"
			return nil
		}},
		{"a gate machine that is no address", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.GateMachine = "node-a"
			return nil
		}},
		{"a gate machine without a gate", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Gate = ""
			return nil
		}},
		{"no time", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.AtMicros = 0
			return nil
		}},
		{"paths on a step that builds nothing", func(st *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Paths = []*linkv1alpha1.ApplyLogPath{{Document: st.path.Document, Path: st.path.Path}}
			return nil
		}},
		{"a path that is not the intent's", func(_ *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Step, s.Outcome, s.Gate, s.GateMachine = "built", "done", "", ""
			s.Paths = []*linkv1alpha1.ApplyLogPath{{Document: "v1alpha1", Path: "machine.token"}}
			return nil
		}},
		{"too many paths", func(st *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			s.Step, s.Outcome, s.Gate, s.GateMachine = "built", "done", "", ""
			for range apply.MaxStepPaths + 1 {
				s.Paths = append(s.Paths, &linkv1alpha1.ApplyLogPath{Document: st.path.Document, Path: st.path.Path})
			}
			return nil
		}},
		{"too many steps", func(st *logStand, s *linkv1alpha1.ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
			var out []*linkv1alpha1.ApplyLogStep
			for range apply.MaxSteps + 1 {
				out = append(out, ok(st))
			}
			return out
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			st := newLogStand(t)
			if err := st.report(ok(st)); err != nil {
				t.Fatalf("the log before the case is refused: %v", err)
			}
			s := ok(st)
			steps := c.edit(st, s)
			if steps == nil {
				steps = []*linkv1alpha1.ApplyLogStep{s}
			}
			err := st.report(steps...)
			if !errors.Is(err, ErrApplyReportRefused) {
				t.Fatalf("the report is taken: %v", err)
			}
			if strings.Contains(err.Error(), "machine.token") || strings.Contains(err.Error(), "talosSaidSo") {
				t.Error("the refusal quotes what the agent sent")
			}
			if m := st.read(); m.Steps == nil || len(*m.Steps) != 1 || (*m.Steps)[0].Gate == nil || *(*m.Steps)[0].Gate != server.ApplyGateEtcdUnhealthy {
				t.Errorf("the log kept after the refusal reads %+v", m.Steps)
			}
		})
	}
}

// When the cluster's intent is no longer the version the request applies,
// the hub cannot hold the paths to it: they are not kept, only counted.
func TestPathsOfAnotherVersionAreCountedNotKept(t *testing.T) {
	st := newLogStand(t)
	st.putIntent(2, "machine:\n  nodeLabels:\n    example.com/other: \"1\"\n")
	if err := st.report(st.fullLog()...); err != nil {
		t.Fatal(err)
	}
	m := st.read()
	if m.Steps == nil || len(*m.Steps) != 4 {
		t.Fatalf("the log reads %+v", m.Steps)
	}
	b := (*m.Steps)[1]
	if b.Paths != nil || b.PathsLeftOut == nil || *b.PathsLeftOut != 2 {
		t.Errorf("the built step of another version reads %+v", b)
	}
}

// The hub's bounds of a log are the agent's.
func TestTheHubsLogBoundsAreTheAgents(t *testing.T) {
	if maxLogSteps != apply.MaxSteps || maxLogStepPaths != apply.MaxStepPaths {
		t.Errorf("the hub keeps %d steps of %d paths, the agent sends %d of %d", maxLogSteps, maxLogStepPaths, apply.MaxSteps, apply.MaxStepPaths)
	}
}

// A machine reported notChosen carries no log: a report that gives it
// steps is refused, as one that changed it would be.
func TestStepsOnAMachineNotChosenAreRefused(t *testing.T) {
	r := &linkv1alpha1.ApplyProgressRequest{}
	chosen := []string{"10.5.0.3"}
	steps := []applyStep{
		{Machine: "10.5.0.2", State: string(server.MachineApplyNotChosen)},
		{Machine: "10.5.0.3", State: string(server.MachineApplyApplying), Steps: []applyLogStep{{Step: "planned", Outcome: "done"}}},
	}
	if err := chosenSteps(r, steps, chosen); err != nil {
		t.Fatalf("a notChosen machine without steps: %v", err)
	}
	steps[0].Steps = []applyLogStep{{Step: "planned", Outcome: "done"}}
	if err := chosenSteps(r, steps, chosen); err == nil {
		t.Error("steps on a machine not chosen were taken")
	}
	steps[0].Steps, steps[0].StepsLeftOut = nil, 3
	if err := chosenSteps(r, steps, chosen); err == nil {
		t.Error("steps left out on a machine not chosen were taken")
	}
}

// wholeLogIntent is a version of the whole form: a value the machine keeps
// and one the version sets.
const wholeLogIntent = "version: v1alpha1\nmachine:\n  token: !kept\n  sysctls:\n    a: \"2\"\n"

// toWhole makes the version the request applies one of the whole form, as
// the hub would have made it, and gives the path it sets.
func (st *logStand) toWhole() intent.Path {
	st.t.Helper()
	st.toWholeSet(wholeLogIntent)
	return intent.Path{Document: "v1alpha1", Path: "machine.sysctls.a"}
}

// toWholeSet makes the version the request applies one of the whole form
// with this text and these layers, the request bound to the set's digest.
func (st *logStand) toWholeSet(text string, layers ...store.IntentLayer) {
	st.t.Helper()
	if err := st.db.Write(st.ctx, func(q store.Queries) error {
		if err := q.PutClusterIntent(st.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Form: string(server.IntentFormWhole),
			Version: 1, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e"}); err != nil {
			return err
		}
		for _, l := range layers {
			if err := q.PutIntentLayer(st.ctx, l); err != nil {
				return err
			}
		}
		set, _, err := readIntentSet(st.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		digest := set.digest
		r, err := q.GetApplyRequest(st.ctx, st.request)
		if err != nil {
			return err
		}
		// The request's digest is the whole form's: the row is written
		// again under a new id, as the store does not change a digest.
		r.ID, r.IntentDigest = "ar-0000000000000000000000ff", digest
		st.request = r.ID
		return q.InsertApplyRequest(st.ctx, r)
	}); err != nil {
		st.t.Fatal(err)
	}
}

// built is a built step naming the paths.
func (st *logStand) built(paths ...intent.Path) *linkv1alpha1.ApplyLogStep {
	s := &linkv1alpha1.ApplyLogStep{Step: "built", Outcome: "done", AtMicros: st.at(-1)}
	for _, p := range paths {
		s.Paths = append(s.Paths, &linkv1alpha1.ApplyLogPath{Document: p.Document, Path: p.Path})
	}
	return s
}

// A document a change adds, named with an empty path as a released agent
// names it, is left out of the log and counted, in either form; the report
// is taken.
func TestAnEmptyPathIsLeftOutOfTheLog(t *testing.T) {
	for _, whole := range []bool{false, true} {
		st := newLogStand(t)
		held := st.path
		if whole {
			held = st.toWhole()
		}
		if err := st.report(st.built(intent.Path{Document: "HostnameConfig"}, held)); err != nil {
			t.Fatalf("whole %v: the report is refused: %v", whole, err)
		}
		m := st.read()
		if m.Steps == nil || len(*m.Steps) != 1 {
			t.Fatalf("whole %v: the log reads %+v", whole, m.Steps)
		}
		b := (*m.Steps)[0]
		if b.Paths == nil || len(*b.Paths) != 1 || (*b.Paths)[0].Document != held.Document || (*b.Paths)[0].Path != held.Path ||
			b.PathsLeftOut == nil || *b.PathsLeftOut != 1 {
			t.Errorf("whole %v: the built step reads %+v", whole, b)
		}
	}
}

// A path of a whole-form log is held to the paths the version renders: one
// it renders is kept, one it does not is left out and counted.
func TestAWholeLogIsHeldToTheVersionsPaths(t *testing.T) {
	st := newLogStand(t)
	held := st.toWhole()
	kept := intent.Path{Document: "v1alpha1", Path: "machine.token"}
	foreign := intent.Path{Document: "v1alpha1", Path: "machine.nodeLabels.x"}
	if err := st.report(st.built(held, kept, foreign)); err != nil {
		t.Fatalf("the report is refused: %v", err)
	}
	m := st.read()
	if m.Steps == nil || len(*m.Steps) != 1 {
		t.Fatalf("the log reads %+v", m.Steps)
	}
	b := (*m.Steps)[0]
	if b.Paths == nil || len(*b.Paths) != 2 || (*b.Paths)[0].Path != held.Path || (*b.Paths)[1].Path != kept.Path {
		t.Errorf("the paths kept: %+v", b.Paths)
	}
	if b.PathsLeftOut == nil || *b.PathsLeftOut != 1 {
		t.Errorf("the paths left out: %v", b.PathsLeftOut)
	}
}

// A layer's paths are kept too: the log is held to every part of the set,
// not to the base alone; a path of no part is still left out.
func TestAWholeLogKeepsALayersPaths(t *testing.T) {
	st := newLogStand(t)
	st.toWholeSet(wholeLogIntent, store.IntentLayer{ID: "ly-l", ClusterID: "cl-1", Target: `{"kind":"labels","labels":{"pool":"a"}}`,
		Patches: "version: v1alpha1\nmachine:\n  sysctls:\n    b: \"3\"\n", SavedByKind: "anonymous", Etag: "e"})
	layer := intent.Path{Document: "v1alpha1", Path: "machine.sysctls.b"}
	foreign := intent.Path{Document: "v1alpha1", Path: "machine.sysctls.c"}
	if err := st.report(st.built(layer, foreign)); err != nil {
		t.Fatalf("the report is refused: %v", err)
	}
	m := st.read()
	if m.Steps == nil || len(*m.Steps) != 1 {
		t.Fatalf("the log reads %+v", m.Steps)
	}
	b := (*m.Steps)[0]
	if b.Paths == nil || len(*b.Paths) != 1 || (*b.Paths)[0].Path != layer.Path {
		t.Errorf("the paths kept: %+v", b.Paths)
	}
	if b.PathsLeftOut == nil || *b.PathsLeftOut != 1 {
		t.Errorf("the paths left out: %v", b.PathsLeftOut)
	}
}

// A set of the whole form this hub no longer takes keeps no path of its
// log: each is counted, though the text names it.
func TestAWholeSetTheHubRefusesKeepsNoPath(t *testing.T) {
	st := newLogStand(t)
	st.toWholeSet("version: v1alpha1\nmachine:\n  token: abcdef.0123456789abcdef\n  sysctls:\n    a: \"2\"\n")
	if err := st.report(st.built(intent.Path{Document: "v1alpha1", Path: "machine.sysctls.a"})); err != nil {
		t.Fatalf("the report is refused: %v", err)
	}
	m := st.read()
	if m.Steps == nil || len(*m.Steps) != 1 {
		t.Fatalf("the log reads %+v", m.Steps)
	}
	b := (*m.Steps)[0]
	if b.Paths != nil && len(*b.Paths) != 0 {
		t.Errorf("paths kept: %+v", *b.Paths)
	}
	if b.PathsLeftOut == nil || *b.PathsLeftOut != 1 {
		t.Errorf("the paths left out: %v", b.PathsLeftOut)
	}
}

// toSettingsSet makes the version the request applies one of the settings
// form with this text and these layers, the request bound to its digest.
func (st *logStand) toSettingsSet(text string, layers ...store.IntentLayer) {
	st.t.Helper()
	st.toSettingsSetOf("1.14", text, layers...)
}

// toSettingsSetOf is toSettingsSet with the set's contract.
func (st *logStand) toSettingsSetOf(contract, text string, layers ...store.IntentLayer) {
	st.t.Helper()
	if err := st.db.Write(st.ctx, func(q store.Queries) error {
		if err := q.PutClusterIntent(st.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Form: string(server.IntentFormSettings), Contract: contract,
			Version: 1, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e"}); err != nil {
			return err
		}
		for _, l := range layers {
			if err := q.PutIntentLayer(st.ctx, l); err != nil {
				return err
			}
		}
		set, _, err := readIntentSet(st.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		r, err := q.GetApplyRequest(st.ctx, st.request)
		if err != nil {
			return err
		}
		r.ID, r.IntentDigest = "ar-0000000000000000000000fe", set.digest
		st.request = r.ID
		return q.InsertApplyRequest(st.ctx, r)
	}); err != nil {
		st.t.Fatal(err)
	}
}

// A log of a request of the settings form keeps only the paths a setting
// of a part names itself: a leaf's own path, a removal's, and those inside
// a map replaced whole. Under a value, a removal or a map that only states
// its path, the name is the agent's, never the hub's: it is left out and
// counted, like a path no part names (a value Talos's base puts back), and
// the report is taken.
func TestASettingsLogIsHeldToTheSettingsPaths(t *testing.T) {
	st := newLogStand(t)
	st.toSettingsSet("machine:\n  sysctls:\n    a: \"1\"\n  nodeLabels: !replace\n    pool: a\n  features:\n    diskQuotaSupport: !remove\n  install: {}\n",
		store.IntentLayer{ID: "ly-w", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`, Patches: "machine:\n  sysctls:\n    b: \"2\"\n", SavedByKind: "anonymous", Etag: "e"})
	v := func(p string) intent.Path { return intent.Path{Document: "v1alpha1", Path: p} }
	kept := []intent.Path{v("machine.sysctls.a"), v("machine.nodeLabels.pool"), v("machine.features.diskQuotaSupport"), v("machine.sysctls.b")}
	out := []intent.Path{
		v("machine.install.wipe"),
		v("machine.sysctls.a.-----BEGIN EC PRIVATE KEY-----\nMHcCAQEEIOg=\n-----END EC PRIVATE KEY-----"),
		v("machine.sysctls.a[token=abcdef.0123456789abcdef]"),
		v("machine.features.diskQuotaSupport.whatever the agent says"),
		v("machine.install.disk"),
	}
	if err := st.report(st.built(append(slices.Clone(kept), out...)...)); err != nil {
		t.Fatalf("the report is refused: %v", err)
	}
	m := st.read()
	if m.Steps == nil || len(*m.Steps) != 1 {
		t.Fatalf("the log reads %+v", m.Steps)
	}
	b := (*m.Steps)[0]
	var got []string
	if b.Paths != nil {
		for _, p := range *b.Paths {
			got = append(got, p.Path)
		}
	}
	var want []string
	for _, p := range kept {
		want = append(want, p.Path)
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the paths kept: %q, want %q", got, want)
	}
	if b.PathsLeftOut == nil || int(*b.PathsLeftOut) != len(out) {
		var n int32
		if b.PathsLeftOut != nil {
			n = *b.PathsLeftOut
		}
		t.Errorf("the paths left out: %d, want %d", n, len(out))
	}
}

// A set of the settings form the hub does not serve (here a layer whose
// text it refuses, or a contract it does not know) keeps no path of a log:
// each is counted, and the report is taken.
func TestASettingsSetTheHubDoesNotServeKeepsNoPath(t *testing.T) {
	for name, c := range map[string]struct{ contract, layer string }{
		"a refused layer":                  {"1.14", "machine:\n  token: abcdef.0123456789abcdef\n"},
		"a contract the hub does not know": {"9.99", "machine:\n  sysctls:\n    b: \"2\"\n"},
	} {
		t.Run(name, func(t *testing.T) {
			st := newLogStand(t)
			st.toSettingsSetOf(c.contract, "machine:\n  sysctls:\n    a: \"1\"\n",
				store.IntentLayer{ID: "ly-w", ClusterID: "cl-1", Target: `{"kind":"role","role":"worker"}`, Patches: c.layer, SavedByKind: "anonymous", Etag: "e"})
			if err := st.report(st.built(intent.Path{Document: "v1alpha1", Path: "machine.sysctls.a"})); err != nil {
				t.Fatalf("the report is refused: %v", err)
			}
			b := (*st.read().Steps)[0]
			if b.Paths != nil && len(*b.Paths) > 0 || b.PathsLeftOut == nil || *b.PathsLeftOut != 1 {
				t.Errorf("kept %v, left out %v", b.Paths, b.PathsLeftOut)
			}
		})
	}
}

// A log of a request of the settings form keeps, and marks, a path no part
// names when the machine's report of the request's intent names it extra
// and marks it talosDefault (a value the change takes back to Talos's
// base): the agent names it only where it names such paths to the hub
// anyway. A marked path of another state, one another machine's report
// marks, or one a report of another digest marks is left out and counted.
// A path kept so stays kept on the run's later reports, after the
// machine's comparison of its new configuration no longer names it.
func TestASettingsLogKeepsAPathBackToTheDefault(t *testing.T) {
	st := newLogStand(t)
	st.toSettingsSet("machine:\n  sysctls:\n    a: \"1\"\n")
	entry := func(p string, state server.IntentPathState) server.IntentPathResult {
		return server.IntentPathResult{Document: "v1alpha1", Path: p, State: state, TalosDefault: ptr(true)}
	}
	put := func(machine string, digest func(intentSet) string, es ...server.IntentPathResult) {
		t.Helper()
		b, err := json.Marshal(es)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.db.Write(st.ctx, func(q store.Queries) error {
			set, _, err := readIntentSet(st.ctx, q, "cl-1")
			if err != nil {
				return err
			}
			id := MachineID("cl-1", machine)
			if err := q.UpsertMachine(st.ctx, store.Machine{ID: id, ClusterID: "cl-1", Doc: "{}"}); err != nil {
				return err
			}
			return q.PutIntentReport(st.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: set.Version, IntentDigest: digest(set),
				TalosVersion: "v1.14.6", ReportedAt: store.Micros(st.clock), Paths: string(b)})
		}); err != nil {
			t.Fatal(err)
		}
	}
	own := func(s intentSet) string { return s.digest }
	put("10.5.0.2", own, entry("machine.sysctls.gone", server.IntentExtra), entry("machine.sysctls.differs", server.IntentDiffers))
	put("10.5.0.3", own, entry("machine.sysctls.other", server.IntentExtra))
	v := func(p string) intent.Path { return intent.Path{Document: "v1alpha1", Path: p} }
	read := func() (map[string]bool, int32) {
		t.Helper()
		b := (*st.read().Steps)[0]
		got := map[string]bool{}
		if b.Paths != nil {
			for _, p := range *b.Paths {
				got[p.Path] = p.TalosDefault != nil && *p.TalosDefault
			}
		}
		var n int32
		if b.PathsLeftOut != nil {
			n = *b.PathsLeftOut
		}
		return got, n
	}
	if err := st.report(st.built(v("machine.sysctls.a"), v("machine.sysctls.gone"), v("machine.sysctls.differs"), v("machine.sysctls.other"))); err != nil {
		t.Fatalf("the report is refused: %v", err)
	}
	got, out := read()
	if d, ok := got["machine.sysctls.a"]; !ok || d {
		t.Errorf("the part's own path: kept %v, marked %v", ok, d)
	}
	if d, ok := got["machine.sysctls.gone"]; !ok || !d {
		t.Errorf("the path back to the default: kept %v, marked %v", ok, d)
	}
	if _, ok := got["machine.sysctls.differs"]; ok {
		t.Error("a marked path the report does not name extra is kept")
	}
	if _, ok := got["machine.sysctls.other"]; ok {
		t.Error("a path another machine's report marks is kept")
	}
	if out != 2 {
		t.Errorf("the paths left out: %d, want 2", out)
	}
	// The machine's next comparison is of another digest and marks another
	// path; the run reports the whole log again.
	put("10.5.0.2", func(intentSet) string { return "another" }, entry("machine.sysctls.stale", server.IntentExtra))
	if err := st.report(st.built(v("machine.sysctls.a"), v("machine.sysctls.gone"), v("machine.sysctls.stale"))); err != nil {
		t.Fatalf("the second report is refused: %v", err)
	}
	got, out = read()
	if d, ok := got["machine.sysctls.gone"]; !ok || !d {
		t.Errorf("the path kept before is lost on the next report: kept %v, marked %v", ok, d)
	}
	if _, ok := got["machine.sysctls.stale"]; ok {
		t.Error("a path a report of another digest marks is kept")
	}
	if out != 1 {
		t.Errorf("the paths left out on the second report: %d, want 1", out)
	}
}
