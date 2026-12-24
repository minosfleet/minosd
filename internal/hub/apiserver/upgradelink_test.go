package apiserver

import (
	"context"
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

// The store takes the states and reasons of an upgrade request the
// contract names, and no other: the CHECK of the newest migration that
// writes each.
func TestTheStoresUpgradeWordsAreTheContracts(t *testing.T) {
	gen, err := os.ReadFile("../../api/server/server.gen.go")
	if err != nil {
		t.Fatal(err)
	}
	words := func(typ string) map[string]bool {
		out := map[string]bool{}
		for _, m := range regexp.MustCompile(` `+typ+` = "([A-Za-z]+)"`).FindAllStringSubmatch(string(gen), -1) {
			out[m[1]] = true
		}
		return out
	}
	for _, d := range []string{"sqlite", "postgres"} {
		for typ, c := range map[string]struct{ file, re string }{
			"UpgradeRequestState":  {"00027_upgrade_requests.sql", `state +TEXT NOT NULL CHECK \(state IN \(([^)]*)\)\)`},
			"UpgradeRequestReason": {"00035_upgrade_manifests.sql", `CHECK \(reason IN \(([^)]*)\)\)`},
			"UpgradeStepPart":      {"00035_upgrade_manifests.sql", `CHECK \(next_part IS NULL OR next_part IN \(([^)]*)\)\)`},
			"UpgradeKind":          {"00033_upgrade_kubernetes.sql", `CHECK \(kind IN \(([^)]*)\)\)`},
		} {
			text, err := os.ReadFile("../../store/" + d + "/migrations/" + c.file)
			if err != nil {
				t.Fatal(err)
			}
			m := regexp.MustCompile(c.re).FindSubmatch(text)
			if m == nil {
				t.Fatalf("%s: no CHECK of %s", d, typ)
			}
			got := map[string]bool{}
			for _, v := range strings.Split(string(m[1]), ",") {
				got[strings.Trim(strings.TrimSpace(v), "'")] = true
			}
			if want := words(typ); len(want) == 0 || !maps.Equal(got, want) {
				t.Errorf("%s: the store's %s %v are not the contract's %v", d, typ, got, want)
			}
		}
	}
	// The agent's ends are reasons of the contract.
	for w := range agentUpgradeEnds {
		if w != "" && !words("UpgradeRequestReason")[w] {
			t.Errorf("the agent's end %s is not a reason of the contract", w)
		}
	}
}

// A read shows at once the end a request came to by waiting: pending past
// its bound, notTaken; given and unheard past its bound, agentLost, except a
// pause nobody canceled; each at the moment its bound ran out. Before the
// bound, as it is.
func TestAReadShowsTheEndOfARequestThatWaited(t *testing.T) {
	created := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	row := func(state string, heard time.Time) store.UpgradeRequest {
		r := store.UpgradeRequest{ID: "up-000000000000000000000001", ClusterID: "cl-1", Kind: "talos", ToVersion: "v1.14.7", State: state,
			RequestedByKind: "anonymous", CreatedAt: store.Micros(created), UpdatedAt: store.Micros(created), Machines: "[]"}
		if !heard.IsZero() {
			r.SentAt = sql.NullInt64{Int64: store.Micros(created), Valid: true}
			r.HeardAt = sql.NullInt64{Int64: store.Micros(heard), Valid: true}
		}
		return r
	}
	heard := created.Add(5 * time.Minute)
	canceled := func(r store.UpgradeRequest) store.UpgradeRequest {
		r.CancelRequested, r.CancelAt, r.DrainTimeoutSeconds = true, sql.NullInt64{Int64: store.Micros(heard), Valid: true}, 600
		return r
	}
	for name, c := range map[string]struct {
		r      store.UpgradeRequest
		at     time.Time
		state  server.UpgradeRequestState
		reason server.UpgradeRequestReason
		ended  time.Time
	}{
		"pending, before": {row("pending", time.Time{}), created.Add(UpgradeNotTaken - time.Microsecond), server.UpgradePending, "", time.Time{}},
		"pending, after":  {row("pending", time.Time{}), created.Add(time.Hour), server.UpgradeFailed, server.UpgradeReasonNotTaken, created.Add(UpgradeNotTaken)},
		"running, before": {row("running", heard), heard.Add(ApplyLost - time.Microsecond), server.UpgradeRunning, "", time.Time{}},
		"running, after":  {row("running", heard), heard.Add(time.Hour), server.UpgradeFailed, server.UpgradeReasonAgentLost, heard.Add(ApplyLost)},
		// A pause waits for a caller: no bound ends it, a canceled one
		// only at the bound of a quiet agent.
		"paused, much later": {row("paused", heard), heard.Add(90 * 24 * time.Hour), server.UpgradePaused, "", time.Time{}},
		"paused and canceled, after": {canceled(row("paused", heard)), heard.Add(ApplyLost), server.UpgradeFailed, server.UpgradeReasonAgentLost,
			heard.Add(ApplyLost)},
		"sent, after":      {row("sent", created), created.Add(ApplyLost), server.UpgradeFailed, server.UpgradeReasonAgentLost, created.Add(ApplyLost)},
		"done, much later": {row("done", heard), heard.Add(48 * time.Hour), server.UpgradeDone, "", time.Time{}},
	} {
		v, err := upgradeView(c.r, c.at, UpgradeNotTaken, ApplyLost, nil)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case v.State != c.state:
			t.Errorf("%s: state %s, want %s", name, v.State, c.state)
		case c.reason == "" && v.Reason != nil:
			t.Errorf("%s: a reason %s", name, *v.Reason)
		case c.reason != "" && (v.Reason == nil || *v.Reason != c.reason):
			t.Errorf("%s: reason %v, want %s", name, v.Reason, c.reason)
		case !c.ended.IsZero() && (v.EndedAt == nil || !v.EndedAt.Equal(c.ended)):
			t.Errorf("%s: ended %v, want %v", name, v.EndedAt, c.ended)
		}
	}
}

// upFixture is a hub with one cluster whose agent manages, in a session of
// the link, and the hub's upgrade hooks.
type upFixture struct {
	t       *testing.T
	ctx     context.Context
	db      store.Store
	s       *Server
	link    *UpgradeLink
	clock   time.Time
	woken   []string
	epoch   int64
	binding string
	// path is the store's file.
	path string
	// noSchematic: the agent's Hello does not say that it takes a named
	// schematic (an agent of an earlier release).
	noSchematic bool
	// kubernetes: the agent's Hello says that it runs requests of kind
	// kubernetes (the manage agent of this release does).
	kubernetes bool
	// steps: the agent's Hello says that it runs requests in steps (the
	// manage agent of this release does).
	steps bool
	// noHolds: with steps, the agent's Hello does not say that it pauses
	// on a held drain (an agent of an earlier release).
	noHolds bool
	// checks: the agent's Hello says that it answers checks (the manage
	// agent of this release does).
	checks bool
}

func newUpFixture(t *testing.T) *upFixture {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "minosd.db")
	db, err := sqlite.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &upFixture{t: t, ctx: ctx, db: db, path: path, clock: time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC), binding: string(pki.NewBinding())}
	f.write(func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(f.clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		if _, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0, 0); err != nil {
			return err
		}
		if err := q.InsertLinkBinding(ctx, f.binding, "cl-1", 1); err != nil {
			return err
		}
		// One machine in the view, named by its address: a request of
		// every machine is given for it.
		id := MachineID("cl-1", "10.5.0.2")
		if err := q.UpsertMachine(ctx, store.Machine{ID: id, ClusterID: "cl-1", Doc: `{"id":"` + id + `","addresses":["10.5.0.2"]}`}); err != nil {
			return err
		}
		_, err := q.ActivateLinkBinding(ctx, f.binding)
		return err
	})
	f.s, err = New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute,
		GroupsMaxAge: time.Hour, ApplyWord: func(id string) { f.woken = append(f.woken, id) }})
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return f.clock }
	f.link = &UpgradeLink{Audit: audit.NewRecorder(db, nil, slog.New(slog.DiscardHandler))}
	f.hello(true)
	return f
}

func (f *upFixture) write(fn func(q store.Queries) error) {
	f.t.Helper()
	if err := f.db.Write(f.ctx, fn); err != nil {
		f.t.Fatal(err)
	}
}

// hello opens a new session of the cluster's agent; when hooked, its Hello
// says to the upgrade hooks whether it runs upgrade requests, as a hub
// without them says nothing.
func (f *upFixture) helloThrough(hooked, runs bool) {
	f.t.Helper()
	f.write(func(q store.Queries) (err error) {
		if f.epoch, err = q.OpenLinkSession(f.ctx, "cl-1", f.binding, "s1"); err != nil || !hooked {
			return err
		}
		_, err = f.link.Hello(f.ctx, q, "cl-1", f.epoch, runs, runs && !f.noSchematic, runs && f.kubernetes, runs && f.steps, runs && f.steps && !f.noHolds, runs && f.checks, f.clock)
		return err
	})
}

func (f *upFixture) hello(runs bool) { f.helloThrough(true, runs) }

func (f *upFixture) create() (server.CreateUpgradeRequestResponseObject, error) {
	return f.s.CreateUpgradeRequest(f.ctx, server.CreateUpgradeRequestRequestObject{ClusterId: "cl-1",
		Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7"}})
}

func (f *upFixture) created() server.UpgradeRequest {
	f.t.Helper()
	resp, err := f.create()
	if err != nil {
		f.t.Fatal(err)
	}
	ok, isOK := resp.(server.CreateUpgradeRequest201JSONResponse)
	if !isOK {
		f.t.Fatalf("not created: %+v", resp)
	}
	return ok.Body
}

// A create wakes the cluster's agent, so that it asks now.
func TestACreateWakesTheAgent(t *testing.T) {
	f := newUpFixture(t)
	f.created()
	if len(f.woken) != 1 || f.woken[0] != "cl-1" {
		t.Errorf("woken: %v", f.woken)
	}
}

// The agent's word that it runs upgrade requests counts only in the
// session whose Hello said it: a later Hello through a hub without the
// upgrade hooks leaves another session active, and the hub takes no
// request and offers none.
func TestTheWordIsTheSessions(t *testing.T) {
	f := newUpFixture(t)
	f.helloThrough(false, true)
	resp, err := f.create()
	if err != nil {
		t.Fatal(err)
	}
	if c, ok := resp.(server.CreateUpgradeRequest409ApplicationProblemPlusJSONResponse); !ok || c.Conflict != server.UpgradeConflictAgentCannotUpgrade {
		t.Fatalf("a create after a Hello that did not say it: %+v", resp)
	}
	f.hello(true)
	r := f.created()
	// A Hello through an older hub again: the request is not given in its
	// session.
	f.helloThrough(false, true)
	f.write(func(q store.Queries) error {
		offer, _, _, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		if offer != nil {
			t.Errorf("offered in a session whose Hello did not say it: %v", offer)
		}
		return err
	})
	f.hello(true)
	f.write(func(q store.Queries) error {
		offer, _, _, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		if offer.GetRequest() != r.Id {
			t.Errorf("not offered in a session whose Hello said it: %v", offer)
		}
		return err
	})
}

// Every end the link writes, by the agent's word or by the hub's bound,
// is in the audit log as the hub's.
func TestTheLinksEndsAreAudited(t *testing.T) {
	f := newUpFixture(t)
	a := f.created()
	f.hello(false)
	f.hello(true)
	b := f.created()
	f.write(func(q store.Queries) error {
		_, _, _, _, err := f.link.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
		return err
	})
	f.write(func(q store.Queries) error {
		_, _, _, _, err := f.link.Progress(f.ctx, q, "cl-1", &linkv1alpha1.UpgradeProgressRequest{Epoch: uint64(f.epoch), Stream: "s1", Request: b.Id,
			Phase: linkv1alpha1.UpgradePhase_UPGRADE_PHASE_ENDED, Reason: "pathRefused"}, f.clock)
		return err
	})
	var entries []store.AuditEvent
	f.write(func(q store.Queries) (err error) {
		entries, err = q.ListAuditEvents(f.ctx, store.AuditFromStart(false, 10))
		return err
	})
	want := map[string]string{a.Id: "failed notTaken", b.Id: "failed pathRefused"}
	got := map[string]string{}
	for _, e := range entries {
		if e.Action == auditUpgradeEnd && e.ActorKind == string(audit.ActorSystem) && e.Outcome == string(audit.OutcomeFailed) {
			got[e.ResourceID.String] = e.Reason.String
		}
	}
	if !maps.Equal(got, want) {
		t.Errorf("the audit log: %v, want %v (%+v)", got, want, entries)
	}
}

// No apply request and no agent update is given while an upgrade request of
// the cluster is open: a hub of an earlier version on the same database
// takes them without the rule.
func TestNothingElseIsGivenWhileAnUpgradeIsOpen(t *testing.T) {
	f := newUpFixture(t)
	f.write(func(q store.Queries) error {
		if err := q.PutClusterIntent(f.ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: updText, Version: 1, Digest: intent.Digest(updText), SavedByKind: "anonymous", Etag: "e"}); err != nil {
			return err
		}
		return q.SetAgentImage(f.ctx, store.AgentImage{ClusterID: "cl-1", Image: sql.NullString{String: updOld, Valid: true}, UpdatesEpoch: f.epoch, SaidAt: store.Micros(f.clock)})
	})
	up := f.created()
	now := store.Micros(f.clock)
	end := func(id string) {
		f.write(func(q store.Queries) error {
			r, err := q.GetUpgradeRequest(f.ctx, id)
			if err != nil {
				return err
			}
			r.State, r.EndedAt = "canceled", sql.NullInt64{Int64: now, Valid: true}
			_, err = q.UpdateUpgradeRequest(f.ctx, r)
			return err
		})
	}
	// An apply request beside it.
	f.write(func(q store.Queries) error {
		return q.InsertApplyRequest(f.ctx, store.ApplyRequest{ID: "ar-000000000000000000000001", ClusterID: "cl-1", IntentVersion: 1, IntentDigest: intent.Digest(updText),
			State: "pending", RequestedByKind: "anonymous", CreatedAt: now, UpdatedAt: now, Machines: "[]"})
	})
	apply := &ApplyLink{}
	applyOffer := func() bool {
		var given bool
		f.write(func(q store.Queries) error {
			o, _, err := apply.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
			given = o != nil
			return err
		})
		return given
	}
	if applyOffer() {
		t.Error("an apply request was given while an upgrade request is open")
	}
	end(up.Id)
	if !applyOffer() {
		t.Fatal("the apply request was not given after the upgrade request ended")
	}
	f.write(func(q store.Queries) error {
		r, err := q.GetApplyRequest(f.ctx, "ar-000000000000000000000001")
		if err != nil {
			return err
		}
		r.State, r.EndedAt = "canceled", sql.NullInt64{Int64: now, Valid: true}
		_, err = q.UpdateApplyRequest(f.ctx, r)
		return err
	})
	// An agent update beside a new upgrade request.
	up = f.created()
	f.write(func(q store.Queries) error {
		return q.InsertAgentUpdate(f.ctx, store.AgentUpdate{ID: "au-000000000000000000000001", ClusterID: "cl-1", FromImage: updOld, ToImage: updTarget,
			State: "requested", RequestedByKind: "anonymous", CreatedAt: now, UpdatedAt: now})
	})
	update := &UpdateLink{Images: agentimages.Fixed{Manage: updTarget, ManageBundle: &fakeBundle{b: []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`), known: true}}}
	updateOffer := func() bool {
		var given bool
		f.write(func(q store.Queries) error {
			u, _, err := update.Offer(f.ctx, q, "cl-1", f.epoch, f.clock)
			given = u != nil
			return err
		})
		return given
	}
	if updateOffer() {
		t.Error("an agent update was given while an upgrade request is open")
	}
	end(up.Id)
	if !updateOffer() {
		t.Error("the agent update was not given after the upgrade request ended")
	}
}

// The reasons a report may give a machine are the agent's: the closed list
// of its upgrade engine (internal/agent/upgrade, Reasons), read from its
// source so that neither package imports the other. A tree without the
// engine's file fails: the list would then be held to nothing. The same
// holds for the reasons of the sync of the manifests (ManifestsReasons).
func TestTheMachineReasonsAreTheEngines(t *testing.T) {
	for list, hub := range map[string]map[string]bool{"Reasons": machineUpgradeReasons, "ManifestsReasons": manifestsReasons} {
		t.Run(list, func(t *testing.T) { engineListIsHubs(t, list, hub) })
	}
}

func engineListIsHubs(t *testing.T, listName string, hub map[string]bool) {
	const engine = "../../agent/upgrade/upgrade.go"
	src, err := os.ReadFile(engine)
	if err != nil {
		t.Fatal(err)
	}
	f, err := parser.ParseFile(token.NewFileSet(), engine, src, 0)
	if err != nil {
		t.Fatal(err)
	}
	// The values of the engine's constants of type Reason, by name.
	values := map[string]string{}
	var list []string
	for _, d := range f.Decls {
		g, ok := d.(*ast.GenDecl)
		if !ok {
			continue
		}
		for _, sp := range g.Specs {
			v, ok := sp.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, n := range v.Names {
				switch {
				case g.Tok == token.CONST && i < len(v.Values):
					if id, ok := v.Type.(*ast.Ident); ok && id.Name == "Reason" {
						if lit, ok := v.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
							values[n.Name] = strings.Trim(lit.Value, `"`)
						}
					}
				case g.Tok == token.VAR && n.Name == listName && i < len(v.Values):
					c, ok := v.Values[i].(*ast.CompositeLit)
					if !ok {
						t.Fatalf("%s: %s is not a list", engine, listName)
					}
					for _, el := range c.Elts {
						id, ok := el.(*ast.Ident)
						if !ok {
							t.Fatalf("%s: an element of %s is not a constant's name", engine, listName)
						}
						list = append(list, id.Name)
					}
				}
			}
		}
	}
	if len(list) == 0 {
		t.Fatalf("%s: no list %s", engine, listName)
	}
	want := map[string]bool{}
	for _, name := range list {
		v, ok := values[name]
		if !ok {
			t.Fatalf("%s: %s names %s, which is not a constant of type Reason there", engine, listName, name)
		}
		want[v] = true
	}
	if !maps.Equal(hub, want) {
		for w := range want {
			if !hub[w] {
				t.Errorf("the engine's reason %q is not the hub's", w)
			}
		}
		for w := range hub {
			if !want[w] {
				t.Errorf("the hub's reason %q is not the engine's", w)
			}
		}
	}
}
