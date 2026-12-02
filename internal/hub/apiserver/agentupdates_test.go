package apiserver

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/sqlite"
)

const (
	updRepo   = "registry.example/minosd/minosd-agent-manage"
	updOld    = updRepo + ":v1@sha256:1111111111111111111111111111111111111111111111111111111111111111"
	updTarget = updRepo + ":v2@sha256:2222222222222222222222222222222222222222222222222222222222222222"
)

// updFixture is a hub's API and its side of the link on one SQLite store,
// with one cluster whose agent is in the manage mode and said updOld.
type updFixture struct {
	t     *testing.T
	ctx   context.Context
	db    store.Store
	s     *Server
	link  *UpdateLink
	clock time.Time
}

func newUpdFixture(t *testing.T) *updFixture {
	t.Helper()
	ctx := context.Background()
	db, err := sqlite.Open(ctx, filepath.Join(t.TempDir(), "minosd.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	f := &updFixture{t: t, ctx: ctx, db: db, clock: time.Date(2026, 12, 2, 22, 0, 0, 0, time.UTC)}
	f.write(func(q store.Queries) error {
		if err := q.InsertCluster(ctx, store.Cluster{ID: "cl-1", Name: "one", Etag: "e", CreatedAt: store.Micros(f.clock), AttachmentState: "connected"}); err != nil {
			return err
		}
		_, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0, 0)
		return err
	})
	f.s, err = New(Options{Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour,
		AttachLinks: AttachLinks{AgentManageImage: updTarget}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return f.clock }
	f.link = &UpdateLink{Image: updTarget}
	f.hello(true, updOld, 1)
	return f
}

func (f *updFixture) write(fn func(q store.Queries) error) {
	f.t.Helper()
	if err := f.db.Write(f.ctx, fn); err != nil {
		f.t.Fatal(err)
	}
}

func (f *updFixture) hello(manage bool, image string, epoch int64) {
	f.t.Helper()
	f.write(func(q store.Queries) error {
		_, err := f.link.Hello(f.ctx, q, "cl-1", manage, image, epoch, f.clock)
		return err
	})
}

func (f *updFixture) create() server.AgentUpdate {
	f.t.Helper()
	resp, err := f.s.CreateAgentUpdate(f.ctx, server.CreateAgentUpdateRequestObject{ClusterId: "cl-1"})
	if err != nil {
		f.t.Fatal(err)
	}
	r, ok := resp.(server.CreateAgentUpdate201JSONResponse)
	if !ok {
		f.t.Fatalf("the update was not made: %#v", resp)
	}
	return r.Body
}

func (f *updFixture) conflict() server.AgentUpdateConflict {
	f.t.Helper()
	resp, err := f.s.CreateAgentUpdate(f.ctx, server.CreateAgentUpdateRequestObject{ClusterId: "cl-1"})
	if err != nil {
		f.t.Fatal(err)
	}
	r, ok := resp.(server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse)
	if !ok {
		f.t.Fatalf("not refused: %#v", resp)
	}
	return r.Conflict
}

func (f *updFixture) offer(epoch int64) string {
	f.t.Helper()
	var got string
	f.write(func(q store.Queries) error {
		o, _, err := f.link.Offer(f.ctx, q, "cl-1", epoch, f.clock)
		if o != nil {
			if o.GetImage() != updTarget {
				f.t.Errorf("the offer names %s", o.GetImage())
			}
			got = o.GetRequest()
		}
		return err
	})
	return got
}

func (f *updFixture) read(id string) server.AgentUpdate {
	f.t.Helper()
	resp, err := f.s.GetAgentUpdate(f.ctx, server.GetAgentUpdateRequestObject{ClusterId: "cl-1", Id: id})
	if err != nil {
		f.t.Fatal(err)
	}
	r, ok := resp.(server.GetAgentUpdate200JSONResponse)
	if !ok {
		f.t.Fatalf("not read: %#v", resp)
	}
	return server.AgentUpdate(r)
}

// An update is offered only to an agent in the manage mode whose Hello in
// this session said that it takes one, once, and only the hub's image.
func TestAnUpdateIsOfferedOnlyToAManageAgentThatTakesIt(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	if u.FromImage != updOld || u.ToImage != updTarget || u.State != server.AgentUpdateRequested {
		t.Fatalf("made: %+v", u)
	}
	// Another session than the one whose Hello said it takes updates.
	if got := f.offer(2); got != "" {
		t.Errorf("offered to a session that did not say it takes updates: %s", got)
	}
	// An agent of this session that said nothing of updates.
	f.hello(true, updOld, 0)
	if got := f.offer(1); got != "" {
		t.Errorf("offered to an agent that does not take updates: %s", got)
	}
	f.hello(true, updOld, 3)
	if got := f.offer(3); got != u.Id {
		t.Fatalf("not offered to the agent that takes it: %q", got)
	}
	if got := f.read(u.Id); got.State != server.AgentUpdateSent || got.SentAt == nil {
		t.Errorf("after the offer: %+v", got)
	}
	// Offered once: a sent update is not offered again.
	if got := f.offer(3); got != "" {
		t.Errorf("offered twice: %s", got)
	}
}

// An agent that says the observe mode is offered nothing and fails the open
// update; it shows no image.
func TestAnObserveAgentIsNotOfferedAnUpdate(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	f.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentMode(f.ctx, "cl-1", store.AgentObserve, false, 0, 0, 0)
		return err
	})
	if got := f.offer(1); got != "" {
		t.Errorf("offered to an agent that observes: %s", got)
	}
	// Its Hello says observe, with an image it should not say.
	f.hello(false, updOld, 1)
	got := f.read(u.Id)
	if got.State != server.AgentUpdateFailed || got.Reason == nil || *got.Reason != server.AgentUpdateReasonAgentObserves {
		t.Errorf("the update of an agent that observes: %+v", got)
	}
	var said store.AgentImage
	f.write(func(q store.Queries) (err error) {
		said, err = q.GetAgentImage(f.ctx, "cl-1")
		return err
	})
	if said.Image.Valid || said.UpdatesEpoch != 0 {
		t.Errorf("an agent that observes is kept saying %+v", said)
	}
	if c := f.conflict(); c != server.AgentUpdateConflictAgentObserves {
		t.Errorf("a new update for an agent that observes: %s", c)
	}
}

// One open update per cluster, and none while an apply request is open.
func TestOneOpenUpdateAndNoneDuringAnApply(t *testing.T) {
	f := newUpdFixture(t)
	f.create()
	if c := f.conflict(); c != server.AgentUpdateConflictUpdateOpen {
		t.Errorf("a second open update: %s", c)
	}
	g := newUpdFixture(t)
	g.write(func(q store.Queries) error {
		return q.InsertApplyRequest(g.ctx, store.ApplyRequest{ID: "ar-000000000000000000000001", ClusterID: "cl-1", IntentVersion: 1, IntentDigest: "d",
			State: string(server.ApplyRunning), RequestedByKind: "anonymous", CreatedAt: store.Micros(g.clock), UpdatedAt: store.Micros(g.clock), Machines: "[]"})
	})
	if c := g.conflict(); c != server.AgentUpdateConflictApplyOpen {
		t.Errorf("an update while an apply runs: %s", c)
	}
}

// The rules on the images: the agent must have said one, the hub must have
// one, the two must differ in digest and agree in repository.
func TestTheImageRules(t *testing.T) {
	for _, tc := range []struct {
		name, said, hub string
		want            server.AgentUpdateConflict
	}{
		{"no image said", "", updTarget, server.AgentUpdateConflictImageUnknown},
		{"no manage image", updOld, "", server.AgentUpdateConflictNoManageImage},
		{"the same digest", strings.Replace(updTarget, ":v2@", ":latest@", 1), updTarget, server.AgentUpdateConflictSameImage},
		{"another repository", "registry.example/else/agent:v1@sha256:" + strings.Repeat("1", 64), updTarget, server.AgentUpdateConflictOtherRepository},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newUpdFixture(t)
			f.hello(true, tc.said, 1)
			f.s.attach.AgentManageImage = tc.hub
			if c := f.conflict(); c != tc.want {
				t.Errorf("refused %s, want %s", c, tc.want)
			}
		})
	}
}

// Done when a later Hello says the new image; the agent's report of the
// patch marks it, and a refusal ends it with the agent's word.
func TestDoneByTheAgentsHelloAndRefusedByItsWord(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	if f.offer(1) != u.Id {
		t.Fatal("not offered")
	}
	f.write(func(q store.Queries) error {
		known, _, err := f.link.Report(f.ctx, q, "cl-1", 1, u.Id, "", f.clock)
		if !known {
			t.Error("the report of the offered update is not known")
		}
		return err
	})
	if got := f.read(u.Id); got.State != server.AgentUpdateSent || got.PatchedAt == nil {
		t.Errorf("after the patch: %+v", got)
	}
	// A Hello that says the old image does not end it.
	f.hello(true, updOld, 2)
	if got := f.read(u.Id); got.State != server.AgentUpdateSent {
		t.Errorf("ended by the old image: %+v", got)
	}
	f.hello(true, updTarget, 3)
	if got := f.read(u.Id); got.State != server.AgentUpdateDone || got.EndedAt == nil {
		t.Errorf("after the new image: %+v", got)
	}

	g := newUpdFixture(t)
	v := g.create()
	g.offer(1)
	g.write(func(q store.Queries) error {
		// A report of another session is not this update's.
		if known, _, err := g.link.Report(g.ctx, q, "cl-1", 2, v.Id, "noRight", g.clock); known || err != nil {
			t.Errorf("a report of another session: %v, %v", known, err)
		}
		// A word outside the list is refused.
		if _, _, err := g.link.Report(g.ctx, q, "cl-1", 1, v.Id, "anything", g.clock); !errors.Is(err, content.ErrRefused) {
			t.Errorf("a word outside the list: %v", err)
		}
		_, _, err := g.link.Report(g.ctx, q, "cl-1", 1, v.Id, "deploymentChanged", g.clock)
		return err
	})
	if got := g.read(v.Id); got.State != server.AgentUpdateRefused || got.Reason == nil || *got.Reason != server.AgentUpdateReasonDeploymentChanged {
		t.Errorf("a refused update: %+v", got)
	}
}

// Failed when the agent does not take it, or does not come back with the
// new image, within ten minutes: at a read at once, and recorded by the
// sweep with the same end.
func TestFailedByTimeout(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	f.clock = f.clock.Add(AgentUpdateLost)
	got := f.read(u.Id)
	if got.State != server.AgentUpdateFailed || got.Reason == nil || *got.Reason != server.AgentUpdateReasonNotTaken {
		t.Errorf("not taken: %+v", got)
	}

	g := newUpdFixture(t)
	v := g.create()
	g.clock = g.clock.Add(time.Minute)
	g.offer(1)
	g.clock = g.clock.Add(AgentUpdateLost - time.Second)
	if got := g.read(v.Id); got.State != server.AgentUpdateSent {
		t.Errorf("failed before its bound: %+v", got)
	}
	g.clock = g.clock.Add(time.Second)
	if err := SweepAgentUpdates(g.ctx, g.db, nil, nil, 0, g.clock); err != nil {
		t.Fatal(err)
	}
	var row store.AgentUpdate
	g.write(func(q store.Queries) (err error) {
		row, err = q.GetAgentUpdate(g.ctx, v.Id)
		return err
	})
	if row.State != string(server.AgentUpdateFailed) || row.Reason.String != string(server.AgentUpdateReasonNotBack) || !store.Time(row.EndedAt.Int64).Equal(g.clock) {
		t.Errorf("the sweep recorded %+v", row)
	}
	// A late Hello with the new image does not bring it back.
	g.hello(true, updTarget, 2)
	if got := g.read(v.Id); got.State != server.AgentUpdateFailed {
		t.Errorf("a failed update came back: %+v", got)
	}
}

// An update the hub's image no longer names is not given: it fails.
func TestAnUpdateToAnotherImageThanTheHubsIsNotGiven(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	f.link.Image = strings.Replace(updTarget, "2222", "3333", 1)
	if got := f.offer(1); got != "" {
		t.Errorf("an update to an image the hub no longer names was given: %s", got)
	}
	if got := f.read(u.Id); got.State != server.AgentUpdateFailed || got.Reason == nil || *got.Reason != server.AgentUpdateReasonHubImageChanged {
		t.Errorf("after the hub's image changed: %+v", got)
	}
}

// The cluster shows the image an agent in the manage mode said, and none
// for one that observes.
func TestTheClusterShowsTheAgentsImage(t *testing.T) {
	f := newUpdFixture(t)
	resp, err := f.s.GetCluster(f.ctx, server.GetClusterRequestObject{Id: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	c := resp.(server.GetCluster200JSONResponse).Body
	if c.Attachment.AgentImage == nil || *c.Attachment.AgentImage != updOld {
		t.Errorf("the cluster shows %v", c.Attachment.AgentImage)
	}
}

// The store takes the states and reasons of an agent update the contract
// names, and no other.
func TestTheStoresUpdateWordsAreTheContracts(t *testing.T) {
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
		sql, err := os.ReadFile("../../store/" + d + "/migrations/00025_agent_updates.sql")
		if err != nil {
			t.Fatal(err)
		}
		for typ, re := range map[string]string{
			"AgentUpdateState":  `state +TEXT NOT NULL CHECK \(state IN \(([^)]*)\)\)`,
			"AgentUpdateReason": `reason +TEXT CHECK \(reason IN \(([^)]*)\)\)`,
		} {
			m := regexp.MustCompile(re).FindSubmatch(sql)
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
	// The agent's refusals are words of the contract.
	for w := range agentRefusalWords {
		if !words("AgentUpdateReason")[w] {
			t.Errorf("the agent's word %s is not a reason of the contract", w)
		}
	}
}
