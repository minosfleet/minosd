package apiserver

import (
	"context"
	"errors"
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/hub/agentimages"
	"github.com/minosfleet/minosd/internal/hub/agentsig"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/intent"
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
// with one cluster whose agent is in the manage mode and said updOld in
// session 1, whose setting apply is onRequest, with an intent of version 1.
type updFixture struct {
	t     *testing.T
	ctx   context.Context
	db    store.Store
	s     *Server
	link  *UpdateLink
	sig   *fakeBundle
	imgs  *agentimages.Fixed
	clock time.Time
}

// fakeBundle is the hub's source of the manage image's signature.
type fakeBundle struct {
	b     []byte
	err   error
	known bool
	asked int
}

func (f *fakeBundle) Bundle(context.Context) ([]byte, error) {
	f.asked++
	if f.err != nil {
		return nil, f.err
	}
	return f.b, nil
}

func (f *fakeBundle) Peek() ([]byte, error, bool) {
	if !f.known {
		return nil, nil, false
	}
	if f.err != nil {
		return nil, f.err, true
	}
	return f.b, nil, true
}

const updText = "machine:\n  nodeLabels:\n    example.com/apply: \"1\"\n"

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
		if _, err := q.SetClusterApply(ctx, "cl-1", store.ApplyOnRequest); err != nil {
			return err
		}
		if _, err := q.SetClusterAgentMode(ctx, "cl-1", store.AgentManage, true, 0, 0, 0); err != nil {
			return err
		}
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: updText, Version: 1, Digest: intent.Digest(updText), SavedByKind: "anonymous", Etag: "e"})
	})
	f.sig = &fakeBundle{b: []byte(`{"mediaType":"application/vnd.dev.sigstore.bundle.v0.3+json"}`), known: true}
	f.imgs = &agentimages.Fixed{Manage: updTarget, ManageBundle: f.sig}
	f.s, err = New(Options{PatchesStart: true, Store: db, Events: events.NewLog(100), Auth: noRevalidate{}, Log: slog.New(slog.DiscardHandler), AgentStale: time.Minute, AgentSilence: 2 * time.Minute, GroupsMaxAge: time.Hour,
		AttachLinks: AttachLinks{Images: f.imgs}})
	if err != nil {
		t.Fatal(err)
	}
	f.s.now = func() time.Time { return f.clock }
	f.link = &UpdateLink{Images: f.imgs}
	f.hello(true, updOld, 1)
	return f
}

func (f *updFixture) write(fn func(q store.Queries) error) {
	f.t.Helper()
	if err := f.db.Write(f.ctx, fn); err != nil {
		f.t.Fatal(err)
	}
}

// hello is the agent's Hello in session epoch, saying it takes updates.
func (f *updFixture) hello(manage bool, image string, epoch int64) {
	f.t.Helper()
	f.helloIn(epoch, manage, image, true)
}

// helloIn is a Hello in session epoch; takes says that the agent takes
// updates in it.
func (f *updFixture) helloIn(epoch int64, manage bool, image string, takes bool) {
	f.t.Helper()
	updates := int64(0)
	if takes {
		updates = epoch
	}
	f.write(func(q store.Queries) error {
		_, err := f.link.Hello(f.ctx, q, "cl-1", epoch, manage, image, updates, f.clock)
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
			if string(o.GetBundle()) != string(f.sig.b) {
				f.t.Errorf("the offer carries the bundle %q", o.GetBundle())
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
	f.helloIn(1, true, updOld, false)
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

// An apply request whose agent was silent past its bound reads as failed: an
// update takes it as ended at once, as an upgrade request and a delete of
// the cluster do, and its end is recorded.
func TestAnUpdateTakesAnApplyPastItsBoundAsEnded(t *testing.T) {
	const id = "ar-000000000000000000000001"
	f := newUpdFixture(t)
	heard := store.Micros(f.clock.Add(-ApplyLost - time.Second))
	f.write(func(q store.Queries) error {
		return q.InsertApplyRequest(f.ctx, store.ApplyRequest{ID: id, ClusterID: "cl-1", IntentVersion: 1, IntentDigest: "d",
			State: string(server.ApplyRunning), RequestedByKind: "anonymous", CreatedAt: heard, UpdatedAt: heard, Machines: "[]"})
	})
	read, err := f.s.GetApplyRequest(f.ctx, server.GetApplyRequestRequestObject{ClusterId: "cl-1", Id: id})
	if err != nil {
		t.Fatal(err)
	}
	if a, ok := read.(server.GetApplyRequest200JSONResponse); !ok || a.State != server.ApplyFailed {
		t.Fatalf("the apply request reads as %+v, want failed", read)
	}
	f.create()
	f.write(func(q store.Queries) error {
		r, err := q.GetApplyRequest(f.ctx, id)
		if r.State != string(server.ApplyFailed) || r.Reason.String != string(server.ApplyReasonAgentLost) {
			t.Errorf("the apply request is kept as %s %s", r.State, r.Reason.String)
		}
		return err
	})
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
			f.imgs.Manage = tc.hub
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
	// Nor one of the session the update was given in, though it names the
	// new image: the old pod reads its Deployment, which names it now.
	f.hello(true, updTarget, 1)
	if got := f.read(u.Id); got.State != server.AgentUpdateSent {
		t.Errorf("ended by the session it was given in: %+v", got)
	}
	// A later session whose agent names the new digest under another tag
	// ends it: the digest is what runs.
	f.hello(true, strings.Replace(updTarget, ":v2@", ":latest@", 1), 3)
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

// A process that is still reading its own manage image (it just started)
// neither gives a requested update nor fails it: it waits, and gives it
// once the image is read.
func TestAnUpdateWaitsWhileTheHubReadsItsOwnImage(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	f.imgs.Manage, f.imgs.ManageBundle, f.imgs.ManagePending = "", nil, true
	if got := f.offer(1); got != "" {
		t.Errorf("given while the hub reads its image: %s", got)
	}
	if got := f.read(u.Id); got.State != server.AgentUpdateRequested {
		t.Errorf("while the hub reads its image: %+v", got)
	}
	f.imgs.Manage, f.imgs.ManageBundle, f.imgs.ManagePending = updTarget, f.sig, false
	if got := f.offer(1); got != u.Id {
		t.Errorf("not given once the image was read: %q", got)
	}
	// A hub that has no image and is not reading one fails it.
	g := newUpdFixture(t)
	v := g.create()
	g.imgs.Manage, g.imgs.ManageBundle = "", nil
	if got := g.offer(1); got != "" {
		t.Errorf("given without an image: %s", got)
	}
	if got := g.read(v.Id); got.State != server.AgentUpdateFailed || *got.Reason != server.AgentUpdateReasonHubImageChanged {
		t.Errorf("without an image: %+v", got)
	}
}

// A hub that has no manage image says why when an update is asked for:
// the reason the images give, not only the setting.
func TestNoManageImageSaysWhy(t *testing.T) {
	f := newUpdFixture(t)
	f.imgs.Manage, f.imgs.ManageBundle, f.imgs.ManageWhy = "", nil, "the hub has not yet read and checked its agent image"
	resp, err := f.s.CreateAgentUpdate(f.ctx, server.CreateAgentUpdateRequestObject{ClusterId: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	p, ok := resp.(server.CreateAgentUpdate409ApplicationProblemPlusJSONResponse)
	if !ok || p.Conflict != server.AgentUpdateConflictNoManageImage || p.Detail == nil || !strings.Contains(*p.Detail, "not yet read and checked") {
		t.Errorf("the refusal: %#v", resp)
	}
}

// The images read back: what the hub hands out now, and the settings that
// name an older release.
func TestTheAgentImagesReadSaysOlderSettings(t *testing.T) {
	f := newUpdFixture(t)
	f.imgs.Observe = strings.Replace(updTarget, "-manage", "", 1)
	f.imgs.OlderSettings = []string{"agent-manage-image"}
	resp, err := f.s.GetAgentImages(f.ctx, server.GetAgentImagesRequestObject{})
	if err != nil {
		t.Fatal(err)
	}
	got := resp.(server.GetAgentImages200JSONResponse)
	if got.AgentManageImage == nil || *got.AgentManageImage != updTarget || got.AgentImage == nil || got.OlderSettings == nil || !slices.Equal(*got.OlderSettings, []string{"agent-manage-image"}) {
		t.Errorf("the read: %+v", got)
	}
	f.imgs.OlderSettings = nil
	resp, _ = f.s.GetAgentImages(f.ctx, server.GetAgentImagesRequestObject{})
	if got := resp.(server.GetAgentImages200JSONResponse); got.OlderSettings != nil {
		t.Errorf("older settings said when there are none: %v", *got.OlderSettings)
	}
}

// An update the hub's image no longer names is not given: it fails.
func TestAnUpdateToAnotherImageThanTheHubsIsNotGiven(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	f.imgs.Manage = strings.Replace(updTarget, "2222", "3333", 1)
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
		sql, err := os.ReadFile("../../store/" + d + "/migrations/00026_agent_updates.sql")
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

// A hub that cannot read the signature of its manage image makes no
// update, and gives none: the agent would refuse it.
func TestNoSignatureNoUpdate(t *testing.T) {
	f := newUpdFixture(t)
	f.sig.err = agentsig.ErrNoSignature
	if c := f.conflict(); c != server.AgentUpdateConflictNoSignature {
		t.Errorf("without a signature: %s", c)
	}
	// The signature went after the request was made.
	f.sig.err = nil
	u := f.create()
	f.sig.err = agentsig.ErrNotBundle
	if got := f.offer(1); got != "" {
		t.Errorf("an update was given without a signature: %s", got)
	}
	if got := f.read(u.Id); got.State != server.AgentUpdateFailed || got.Reason == nil || *got.Reason != server.AgentUpdateReasonNoSignature {
		t.Errorf("without a signature at the offer: %+v", got)
	}
	// Not read yet in the link's process: nothing is given and the update
	// waits for the next poll.
	g := newUpdFixture(t)
	v := g.create()
	g.sig.known = false
	if got := g.offer(1); got != "" {
		t.Errorf("an update was given before its signature was read: %s", got)
	}
	if got := g.read(v.Id); got.State != server.AgentUpdateRequested {
		t.Errorf("waiting for the signature: %+v", got)
	}
	g.sig.known = true
	if got := g.offer(1); got != v.Id {
		t.Errorf("not given once the signature was read: %q", got)
	}
	// Read, and empty: no signature either.
	e := newUpdFixture(t)
	x := e.create()
	e.sig.b = nil
	if got := e.offer(1); got != "" {
		t.Errorf("an update was given with an empty signature: %s", got)
	}
	if got := e.read(x.Id); got.State != server.AgentUpdateFailed || got.Reason == nil || *got.Reason != server.AgentUpdateReasonNoSignature {
		t.Errorf("an empty signature at the offer: %+v", got)
	}
	// A hub without a source of signatures gives nothing.
	h := newUpdFixture(t)
	w := h.create()
	h.imgs.ManageBundle = nil
	if got := h.offer(1); got != "" {
		t.Errorf("given without a source: %s", got)
	}
	if got := h.read(w.Id); got.State != server.AgentUpdateFailed || *got.Reason != server.AgentUpdateReasonNoSignature {
		t.Errorf("without a source: %+v", got)
	}
}

// The detail of a missing signature names what to do and nothing of the
// registry's answer.
func TestTheSignatureProblemIsWords(t *testing.T) {
	secretish := errors.New("GET https://registry.example/token?scope=x: 401 Unauthorized body")
	for _, err := range []error{agentsig.ErrNoSignature, agentsig.ErrNotBundle, agentsig.ErrTooLarge, secretish} {
		p := signatureProblem(err)
		if p == "" || strings.Contains(p, "registry.example") || strings.Contains(p, "401") {
			t.Errorf("%v: %q", err, p)
		}
	}
	if signatureProblem(nil) != "" {
		t.Error("no error is a problem")
	}
}

// Under the setting report the hub takes no update, and gives none.
func TestNoUpdateUnderReport(t *testing.T) {
	f := newUpdFixture(t)
	f.write(func(q store.Queries) error { _, err := q.SetClusterApply(f.ctx, "cl-1", store.ApplyReport); return err })
	if c := f.conflict(); c != server.AgentUpdateConflictApplyOff {
		t.Errorf("under report: %s", c)
	}
	g := newUpdFixture(t)
	u := g.create()
	g.write(func(q store.Queries) error { _, err := q.SetClusterApply(g.ctx, "cl-1", store.ApplyReport); return err })
	if got := g.offer(1); got != "" {
		t.Errorf("given under report: %s", got)
	}
	if got := g.read(u.Id); got.State != server.AgentUpdateFailed || *got.Reason != server.AgentUpdateReasonApplyOff {
		t.Errorf("under report at the offer: %+v", got)
	}
}

// The update is given only against the image it was asked against, as the
// agent says it in the session it is given in: one that says another fails
// the update (its way back would name the wrong image); one that says none
// is given nothing.
func TestTheOfferHoldsTheImageAskedAgainst(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	f.helloIn(2, true, "", true)
	if got := f.offer(2); got != "" {
		t.Errorf("given to an agent that said no image: %s", got)
	}
	if got := f.read(u.Id); got.State != server.AgentUpdateRequested {
		t.Errorf("after a session with no image: %+v", got)
	}
	other := strings.Replace(updOld, "1111", "4444", 1)
	f.hello(true, other, 3)
	if got := f.offer(3); got != "" {
		t.Errorf("given to an agent that runs another image: %s", got)
	}
	if got := f.read(u.Id); got.State != server.AgentUpdateFailed || *got.Reason != server.AgentUpdateReasonAgentChanged {
		t.Errorf("after the agent changed: %+v", got)
	}
	// The same digest under another tag is the same image.
	g := newUpdFixture(t)
	v := g.create()
	g.hello(true, strings.Replace(updOld, ":v1@", ":v1.0@", 1), 2)
	if got := g.offer(2); got != v.Id {
		t.Errorf("not given for the same digest under another tag: %q", got)
	}
}

// No apply request while an agent update is open: the API refuses one,
// and the link gives none that was made before, until the update ends.
func TestNoApplyWhileAnUpdateIsOpen(t *testing.T) {
	f := newUpdFixture(t)
	u := f.create()
	resp, err := f.s.CreateApplyRequest(f.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: &server.ApplyRequestCreate{IntentVersion: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if r, ok := resp.(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || r.Conflict != server.ApplyConflictAgentUpdateOpen {
		t.Errorf("an apply request while an update is open: %#v", resp)
	}
	// An apply request already open when the update is sent (two API
	// processes, or a row written around the rule) is not given.
	f.offer(1)
	f.write(func(q store.Queries) error {
		return q.InsertApplyRequest(f.ctx, store.ApplyRequest{ID: "ar-000000000000000000000001", ClusterID: "cl-1", IntentVersion: 1, IntentDigest: intent.Digest(updText),
			State: string(server.ApplyPending), RequestedByKind: "anonymous", CreatedAt: store.Micros(f.clock), UpdatedAt: store.Micros(f.clock), Machines: "[]"})
	})
	apply := &ApplyLink{}
	given := func() bool {
		var got bool
		f.write(func(q store.Queries) error {
			o, _, err := apply.Offer(f.ctx, q, "cl-1", 1, f.clock)
			got = o != nil
			return err
		})
		return got
	}
	if given() {
		t.Error("an apply request was given while an agent update is sent")
	}
	f.hello(true, updTarget, 2)
	if got := f.read(u.Id); got.State != server.AgentUpdateDone {
		t.Fatalf("the update: %+v", got)
	}
	if !given() {
		t.Error("the apply request was not given after the update ended")
	}
}

// A report is held to the cluster and the session it was given in; a
// report of an ended update changes nothing; the end is in the audit log.
func TestTheReportsGuards(t *testing.T) {
	f := newUpdFixture(t)
	f.link.Audit = audit.NewRecorder(f.db, nil, slog.New(slog.DiscardHandler))
	u := f.create()
	f.offer(1)
	f.write(func(q store.Queries) error {
		if known, _, err := f.link.Report(f.ctx, q, "cl-2", 1, u.Id, "noRight", f.clock); known || err != nil {
			t.Errorf("a report from another cluster: %v, %v", known, err)
		}
		if known, _, err := f.link.Report(f.ctx, q, "cl-1", 1, "au-000000000000000000000000", "", f.clock); known || err != nil {
			t.Errorf("a report of no update: %v, %v", known, err)
		}
		return nil
	})
	if got := f.read(u.Id); got.State != server.AgentUpdateSent || got.PatchedAt != nil {
		t.Fatalf("changed by another cluster's report: %+v", got)
	}
	f.write(func(q store.Queries) error {
		_, _, err := f.link.Report(f.ctx, q, "cl-1", 1, u.Id, "notNewer", f.clock)
		return err
	})
	f.clock = f.clock.Add(time.Second)
	f.write(func(q store.Queries) error {
		known, _, err := f.link.Report(f.ctx, q, "cl-1", 1, u.Id, "", f.clock)
		if !known {
			t.Error("a report of an ended update is not taken")
		}
		return err
	})
	got := f.read(u.Id)
	if got.State != server.AgentUpdateRefused || *got.Reason != server.AgentUpdateReasonNotNewer || got.PatchedAt != nil {
		t.Errorf("an ended update was changed by a later report: %+v", got)
	}
	var entries []store.AuditEvent
	f.write(func(q store.Queries) (err error) {
		entries, err = q.ListAuditEvents(f.ctx, store.AuditFromStart(false, 10))
		return err
	})
	if len(entries) != 1 || entries[0].Action != auditAgentUpdateEnd || entries[0].ResourceID.String != u.Id ||
		entries[0].Outcome != string(audit.OutcomeFailed) || entries[0].Reason.String != "refused notNewer" || entries[0].ActorKind != string(audit.ActorSystem) {
		t.Errorf("the audit log: %+v", entries)
	}
}

// An agent that observes is shown no image, whatever it said.
func TestAnObserveAgentShowsNoImage(t *testing.T) {
	f := newUpdFixture(t)
	f.write(func(q store.Queries) error {
		_, err := q.SetClusterAgentMode(f.ctx, "cl-1", store.AgentObserve, false, 0, 0, 0)
		return err
	})
	f.hello(false, updOld, 2)
	resp, err := f.s.GetCluster(f.ctx, server.GetClusterRequestObject{Id: "cl-1"})
	if err != nil {
		t.Fatal(err)
	}
	if c := resp.(server.GetCluster200JSONResponse).Body; c.Attachment.AgentImage != nil {
		t.Errorf("an agent that observes is shown the image %s", *c.Attachment.AgentImage)
	}
}
