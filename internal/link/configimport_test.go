package link

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"strings"
	"testing"
	"time"

	"connectrpc.com/connect"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

const importID = "ci-000000000000000000000001"

// fakeImports keeps what the link hands the API's hooks. judging, when
// set, runs while the hook judges a read, before what it returns writes.
type fakeImports struct {
	applyReads []bool
	settings   []bool
	results    [][]*linkv1alpha1.ConfigImportMachine
	judging    func()
	// notReading names the import ids the cluster has not reading in the
	// session; every other id is reading.
	notReading map[string]bool
	// unknown makes the write of a judged read say the import is not
	// reading (it ended between the hold and the read's end).
	unknown bool
	// offer is given at every poll.
	offer *linkv1alpha1.ConfigImportOffer
	// refuses makes every read refused for what it carries.
	refuses bool
	// refused are the imports ended because their reads were.
	refused []string
}

func (f *fakeImports) Refused(_ context.Context, _ store.Queries, _ string, _ int64, request string, _ time.Time) (func(), error) {
	f.refused = append(f.refused, request)
	return nil, nil
}

func (f *fakeImports) Reading(_ context.Context, _ store.Queries, _ string, _ int64, request string, _ time.Time) (bool, error) {
	return !f.notReading[request], nil
}

func (f *fakeImports) Hello(_ context.Context, _ store.Queries, _ string, _ int64, _ bool, _ string, _ bool, settings, applyReads bool) (func(), error) {
	f.applyReads = append(f.applyReads, applyReads)
	f.settings = append(f.settings, settings)
	return nil, nil
}

func (f *fakeImports) Offer(context.Context, store.Queries, string, int64, time.Time) (*linkv1alpha1.ConfigImportOffer, func(), error) {
	return f.offer, nil, nil
}

func (f *fakeImports) Result(_ context.Context, _ store.Queries, _ string, _ int64, _ string, machines []*linkv1alpha1.ConfigImportMachine, _ bool, _ time.Time) (func(context.Context, store.Queries) (bool, func(), error), error) {
	if f.judging != nil {
		f.judging()
	}
	if f.refuses {
		return nil, fmt.Errorf("a read of the test: %w", content.ErrRefused)
	}
	return func(context.Context, store.Queries) (bool, func(), error) {
		if f.unknown {
			return false, nil, nil
		}
		f.results = append(f.results, machines)
		return true, nil, nil
	}, nil
}

func (s *stand) importRead(id pki.AgentIdentity, epoch uint64, stream, machine string, total uint32) (*linkv1alpha1.ConfigImportReadResponse, error) {
	s.t.Helper()
	return s.server.configImportRead(context.Background(), id, &linkv1alpha1.ConfigImportReadRequest{
		Epoch: epoch, Stream: stream, Request: importID, Total: total,
		Machine: &linkv1alpha1.ConfigImportMachine{Machine: machine, Role: "worker", Text: "version: v1alpha1\n"},
	}, "test")
}

// A read is handed on whole, and only of one session: a late call of an
// older session is fenced and leaves what the live session has sent.
func TestAReadIsTakenWholeOnlyFromTheLiveSession(t *testing.T) {
	s := newStand(t)
	f := &fakeImports{}
	s.server.configImport = f
	a, old := s.joined("cl-1", "s1")
	if resp, err := s.importRead(a.id, old, "s1", "10.0.0.9", 2); err != nil || resp.GetTaken() == nil {
		t.Fatalf("the older session's first machine: %v, %v", resp, err)
	}
	live := s.granted("a new session", a.id, "s1")
	if live == old {
		t.Fatal("the second Hello gave the same session")
	}
	if resp, err := s.importRead(a.id, live, "s1", "10.0.0.1", 2); err != nil || resp.GetTaken() == nil {
		t.Fatalf("the live session's first machine: %v, %v", resp, err)
	}
	if resp, err := s.importRead(a.id, old, "s1", "10.0.0.9", 2); err != nil || resp.GetFenced() == nil {
		t.Fatalf("the older session's late call: %v, %v; want fenced", resp, err)
	}
	if len(f.results) != 0 {
		t.Fatalf("a read was handed on before it was whole: %d", len(f.results))
	}
	if resp, err := s.importRead(a.id, live, "s1", "10.0.0.2", 2); err != nil || resp.GetTaken() == nil {
		t.Fatalf("the live session's second machine: %v, %v", resp, err)
	}
	if len(f.results) != 1 || len(f.results[0]) != 2 || f.results[0][0].GetMachine() != "10.0.0.1" || f.results[0][1].GetMachine() != "10.0.0.2" {
		t.Fatalf("handed on: %v", f.results)
	}
}

// An import given again in its session is read from its beginning: what
// came of the read the agent gave up is dropped at the offer, so that no
// machine of it is there twice in the read handed on. A poll that is
// given nothing, and one of an older session, drop nothing.
func TestAnImportGivenAgainIsReadFromItsBeginning(t *testing.T) {
	s := newStand(t)
	f := &fakeImports{}
	s.server.configImport = f
	a, old := s.joined("cl-1", "s1")
	live := s.granted("a new session", a.id, "s1")
	poll := func(epoch uint64) *linkv1alpha1.ConfigImportPollResponse {
		t.Helper()
		resp, err := s.server.configImportPoll(context.Background(), a.id, &linkv1alpha1.ConfigImportPollRequest{Epoch: epoch, Stream: "s1"}, "test")
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	read := func(machine string) {
		t.Helper()
		if resp, err := s.importRead(a.id, live, "s1", machine, 3); err != nil || resp.GetTaken() == nil {
			t.Fatalf("the machine %s: %v, %v", machine, resp, err)
		}
	}
	read("10.0.0.1")
	held := s.server.importReads.bytes
	if resp := poll(live); resp.GetNone() == nil || s.server.importReads.bytes != held {
		t.Errorf("a poll given nothing: %v, %d bytes held of %d", resp, s.server.importReads.bytes, held)
	}
	f.offer = &linkv1alpha1.ConfigImportOffer{Request: importID}
	if resp := poll(old); resp.GetFenced() == nil || s.server.importReads.bytes != held {
		t.Errorf("a poll of an older session: %v, %d bytes held of %d", resp, s.server.importReads.bytes, held)
	}
	read("10.0.0.2")
	if resp := poll(live); resp.GetOffer().GetRequest() != importID {
		t.Fatalf("the import was not given again: %v", resp)
	}
	if s.server.importReads.bytes != 0 || len(s.server.importReads.by) != 0 {
		t.Errorf("after the import was given again the hub holds %d bytes of %d reads", s.server.importReads.bytes, len(s.server.importReads.by))
	}
	for _, m := range []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"} {
		if len(f.results) != 0 {
			t.Fatalf("a read was handed on before %s: %v", m, f.results)
		}
		read(m)
	}
	if len(f.results) != 1 || len(f.results[0]) != 3 || f.results[0][0].GetMachine() != "10.0.0.1" || f.results[0][2].GetMachine() != "10.0.0.3" {
		t.Fatalf("handed on: %v", f.results)
	}
}

// A read is judged before the write transaction: while the hook parses
// the machines' texts, another write of the store goes through (the
// store's one writer is not held for the parse).
func TestAReadIsJudgedOutsideTheWriteTransaction(t *testing.T) {
	s := newStand(t)
	wrote := make(chan error, 1)
	f := &fakeImports{judging: func() {
		done := make(chan error, 1)
		go func() {
			done <- s.store.Write(context.Background(), func(q store.Queries) error {
				return q.InsertCluster(context.Background(), store.Cluster{ID: "cl-other", Name: "other", Etag: "e", AttachmentState: "pending"})
			})
		}()
		select {
		case err := <-done:
			wrote <- err
		case <-time.After(3 * time.Second):
			wrote <- context.DeadlineExceeded
		}
	}}
	s.server.configImport = f
	a, e := s.joined("cl-1", "s1")
	if resp, err := s.importRead(a.id, e, "s1", "10.0.0.1", 1); err != nil || resp.GetTaken() == nil {
		t.Fatalf("the read: %v, %v", resp, err)
	}
	select {
	case err := <-wrote:
		if err != nil {
			t.Fatalf("a write while the read was judged: %v (the judging held the store's writer)", err)
		}
	default:
		t.Fatal("the read was not judged")
	}
	if len(f.results) != 1 {
		t.Fatalf("handed on: %d reads", len(f.results))
	}
}

// The hub holds nothing of a read for an import the cluster does not have
// reading in the session: an id that is not one of its imports, another
// cluster's, or one not offered in this session is answered "unknown"
// before any of the pool is taken, so an agent cannot hold the pool with
// made-up ids.
func TestTheHubHoldsNothingOfAReadOfAnImportNotReading(t *testing.T) {
	s := newStand(t)
	f := &fakeImports{notReading: map[string]bool{importID: true}}
	s.server.configImport = f
	a, e := s.joined("cl-1", "s1")
	resp, err := s.importRead(a.id, e, "s1", "10.0.0.1", maxConfigImportMachines)
	if err != nil || resp.GetUnknown() == nil {
		t.Errorf("a read of an import not reading: %v, %v; want unknown", resp, err)
	}
	if s.server.importReads.bytes != 0 || len(s.server.importReads.by) != 0 {
		t.Errorf("the hub holds %d bytes of %d reads for an import not reading", s.server.importReads.bytes, len(s.server.importReads.by))
	}
	// The same id once it is reading is held as before.
	f.notReading = nil
	if resp, err := s.importRead(a.id, e, "s1", "10.0.0.1", 2); err != nil || resp.GetTaken() == nil {
		t.Fatalf("a read of an import reading: %v, %v", resp, err)
	}
	if s.server.importReads.bytes == 0 {
		t.Error("a read of an import reading was not held")
	}
	// It ends before the read is whole: the next machine is answered
	// "unknown", and what was held of it goes.
	f.notReading = map[string]bool{importID: true}
	if resp, err := s.importRead(a.id, e, "s1", "10.0.0.2", 2); err != nil || resp.GetUnknown() == nil {
		t.Errorf("a read of an import that ended: %v, %v; want unknown", resp, err)
	}
	if s.server.importReads.bytes != 0 || len(s.server.importReads.by) != 0 || len(f.results) != 0 {
		t.Errorf("after the import ended: %d bytes, %d reads, %d handed on", s.server.importReads.bytes, len(s.server.importReads.by), len(f.results))
	}
}

// A read that ends too large frees what the hub held of it, whether the
// import takes the end (the hook ends it failed) or no longer has it: no
// more of it will come, so nothing of it stays for the import's time.
func TestAReadThatEndsTooLargeHoldsNothing(t *testing.T) {
	for name, unknown := range map[string]bool{"taken": false, "unknown": true} {
		s := newStand(t)
		f := &fakeImports{unknown: unknown}
		s.server.configImport = f
		a, e := s.joined("cl-1", "s1")
		if resp, err := s.importRead(a.id, e, "s1", "10.0.0.1", maxConfigImportMachines); err != nil || resp.GetTaken() == nil {
			t.Fatalf("%s: the first machine: %v, %v", name, resp, err)
		}
		if s.server.importReads.bytes == 0 {
			t.Fatalf("%s: the first machine was not held", name)
		}
		resp, err := s.server.configImportRead(context.Background(), a.id, &linkv1alpha1.ConfigImportReadRequest{
			Epoch: e, Stream: "s1", Request: importID, TooLarge: true}, "test")
		if err != nil || (unknown && resp.GetUnknown() == nil) || (!unknown && resp.GetTaken() == nil) {
			t.Errorf("%s: the end too large: %v, %v", name, resp, err)
		}
		if s.server.importReads.bytes != 0 || len(s.server.importReads.by) != 0 {
			t.Errorf("%s: after the end too large the hub holds %d bytes of %d reads", name, s.server.importReads.bytes, len(s.server.importReads.by))
		}
	}
}

// The agent sends a read the hub refuses twice and no more, so at the
// second refusal the import ends. A pool full of other clusters' reads is
// no refusal: the answer says to try later, and nothing is counted.
func TestAnImportWhoseReadIsRefusedTwiceEnds(t *testing.T) {
	s := newStand(t)
	f := &fakeImports{refuses: true}
	s.server.configImport = f
	a, e := s.joined("cl-1", "s1")
	s.server.importReads.bytes = maxConfigImportPending
	for range importTries + 1 {
		if _, err := s.importRead(a.id, e, "s1", "10.0.0.1", 1); connect.CodeOf(err) != connect.CodeUnavailable {
			t.Fatalf("a read past the full pool: %v; want unavailable", err)
		}
	}
	if len(f.refused) != 0 {
		t.Fatal("a full pool ended the import")
	}
	s.server.importReads.bytes = 0
	for i, want := range []int{0, 1} {
		if _, err := s.importRead(a.id, e, "s1", "10.0.0.1", 1); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("read %d: %v; want refused", i+1, err)
		}
		if len(f.refused) != want {
			t.Fatalf("after refusal %d the imports ended are %v", i+1, f.refused)
		}
	}
	if f.refused[0] != importID || len(s.server.importReads.refused) != 0 {
		t.Errorf("ended %v; still counted %v", f.refused, s.server.importReads.refused)
	}
	// A read that does not fit the parts before it is refused too, and one
	// out of the form the hub takes, which an agent of another release may
	// send. A read taken in between ends the count.
	f.refuses, f.refused = false, nil
	parts := func(total uint32) {
		t.Helper()
		if _, err := s.importRead(a.id, e, "s1", "10.0.0.1", total); err != nil {
			t.Fatal(err)
		}
		if _, err := s.importRead(a.id, e, "s1", "10.0.0.2", total+1); connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("a read whose total changed: %v; want refused", err)
		}
	}
	form := func() {
		t.Helper()
		_, err := s.server.configImportRead(context.Background(), a.id, &linkv1alpha1.ConfigImportReadRequest{Epoch: e, Stream: "s1", Request: importID, Total: 1,
			Machine: &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Role: "worker", Text: "version: v1alpha1\n", Contract: "2.0"}}, "test")
		if connect.CodeOf(err) != connect.CodeInvalidArgument {
			t.Fatalf("a read out of form: %v; want refused", err)
		}
	}
	parts(2)
	if _, err := s.importRead(a.id, e, "s1", "10.0.0.1", 1); err != nil {
		t.Fatal(err)
	}
	form()
	if len(f.refused) != 0 {
		t.Fatalf("one refusal after a read taken ended %v", f.refused)
	}
	parts(2)
	if len(f.refused) != 1 {
		t.Fatalf("a read out of form and one that did not fit ended %v", f.refused)
	}
	// Another import begins at none.
	var r importReads
	if r.refusedAgain("cl-1", "ci-1") || r.refusedAgain("cl-1", "ci-2") || r.refusedAgain("cl-2", "ci-2") || !r.refusedAgain("cl-1", "ci-2") {
		t.Error("the refusals of one import were counted for another")
	}
}

// A hub without the import hooks answers "unimplemented".
func TestAHubWithoutImportsAnswersUnimplemented(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	if _, err := s.importRead(a.id, e, "s1", "10.0.0.1", 1); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("a read: %v; want unimplemented", err)
	}
}

// The pool of reads not yet whole: one cluster's read is bounded, and a
// read nobody finishes is gone after the import's time.
func TestThePendingReadsAreBounded(t *testing.T) {
	var r importReads
	now := time.Unix(1_800_000_000, 0)
	big := &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Text: strings.Repeat("a", maxConfigImportText)}
	var err error
	for i := 0; err == nil && i < 32; i++ {
		_, err = r.add("cl-1", 1, importID, 64, big, now)
	}
	if err == nil || r.by["cl-1"] == nil || r.by["cl-1"].bytes > maxConfigImportPendingRead {
		t.Fatalf("one cluster's read past its bound: %v", err)
	}
	r.dropOf("cl-1", 2)
	if r.by["cl-1"] == nil {
		t.Error("a call of another session dropped the cluster's read")
	}
	r.dropOf("cl-1", 1)
	if r.bytes != 0 || len(r.by) != 0 {
		t.Errorf("after the drop: %d bytes, %d reads", r.bytes, len(r.by))
	}

	small := &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Text: "x", OwnedByUpgrades: []*linkv1alpha1.ConfigImportPath{{Document: "v1alpha1", Path: "machine.install.image"}}}
	if whole, err := r.add("cl-2", 1, importID, 2, small, now); err != nil || whole != nil {
		t.Fatalf("the first machine: %v, %v", whole, err)
	}
	if r.bytes != importMachineSize(small) || importMachineSize(small) <= len("x")+len("10.0.0.1") {
		t.Errorf("the owned paths are not counted: %d", r.bytes)
	}
	if whole, err := r.add("cl-2", 1, importID, 2, small, now.Add(configImportPendingFor+time.Second)); err != nil || whole != nil {
		t.Errorf("a read was made whole across its time: %v, %v", whole, err)
	}
	// A rendering and its reason are counted with the machine.
	rendered := &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Text: "x", Rendered: strings.Repeat("r", 1000), RenderedVersion: 1}
	if importMachineSize(rendered) < 1000+len("x") {
		t.Errorf("the rendering is not counted: %d", importMachineSize(rendered))
	}
	// The agent counts as the link does.
	full := linkclient.ConfigImportMachine{Machine: "10.0.0.1", Role: "worker", Text: "abc", Read: "r", Settings: "s:", SettingsReason: "", Contract: "1.14",
		Contracts: []linkclient.ContractSize{{Contract: "1.13"}}, Rendered: "rr", RenderedVersion: 1, OwnedByUpgrades: []linkclient.ImportPath{{Document: "v1alpha1", Path: "machine.install.image"}}}
	wire := &linkv1alpha1.ConfigImportMachine{Machine: full.Machine, Role: full.Role, Text: full.Text, Read: full.Read, Settings: full.Settings, Contract: full.Contract,
		Contracts: []*linkv1alpha1.ConfigImportContract{{Contract: "1.13"}}, Rendered: full.Rendered, RenderedVersion: 1,
		OwnedByUpgrades: []*linkv1alpha1.ConfigImportPath{{Document: "v1alpha1", Path: "machine.install.image"}}}
	if a, l := linkclient.ConfigImportMachineSize(full), importMachineSize(wire); a != l {
		t.Errorf("the agent counts %d, the link %d", a, l)
	}
	unread := linkclient.ConfigImportMachine{Machine: "10.0.0.2", Reason: "unreachable", SettingsReason: "noControlPlane", RenderedReason: "noCluster"}
	if a, l := linkclient.ConfigImportMachineSize(unread), importMachineSize(&linkv1alpha1.ConfigImportMachine{Machine: unread.Machine, Reason: unread.Reason, SettingsReason: unread.SettingsReason, RenderedReason: unread.RenderedReason}); a != l {
		t.Errorf("a machine with reasons: the agent counts %d, the link %d", a, l)
	}
	reason := &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Text: "x", RenderedReason: strings.Repeat("u", 64)}
	if importMachineSize(reason) < 64+len("x") {
		t.Errorf("the rendering's reason is not counted: %d", importMachineSize(reason))
	}
}

// A machine of a read carries its read's digest only in its form, and
// only beside a text: a machine not read carries none.
func TestAReadsDigestIsTakenOnlyInItsForm(t *testing.T) {
	digest := "0123456789abcdef:" + strings.Repeat("a", 64)
	read := func(m *linkv1alpha1.ConfigImportMachine) *linkv1alpha1.ConfigImportReadRequest {
		return &linkv1alpha1.ConfigImportReadRequest{Epoch: 1, Stream: "s1", Request: importID, Total: 1, Machine: m}
	}
	text := func(r string) *linkv1alpha1.ConfigImportMachine {
		return &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Role: "worker", Text: "version: v1alpha1\n", Read: r}
	}
	if !configImportReadForm(read(text(""))) {
		t.Fatal("a text without a digest (an agent before it) is refused")
	}
	if !configImportReadForm(read(text(digest))) {
		t.Fatal("a text with its digest is refused")
	}
	for name, m := range map[string]*linkv1alpha1.ConfigImportMachine{
		"a digest without its key":    text(strings.Repeat("a", 64)),
		"an upper-case digest":        text("0123456789abcdef:" + strings.Repeat("A", 64)),
		"a digest of a short key":     text("0123:" + strings.Repeat("a", 64)),
		"a digest beside a reason":    {Machine: "10.0.0.1", Reason: "unreachable", Read: digest},
		"a digest with more after it": text(digest + "0"),
	} {
		if configImportReadForm(read(m)) {
			t.Errorf("%s: taken", name)
		}
	}
}

// The hooks hear that an agent checks a machine against its read only
// from an agent in the manage mode that says so: an observe agent's word
// is not taken, it changes no machine.
func TestOnlyAManageAgentIsTakenToCheckReads(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	f := &fakeImports{}
	s.server.configImport = f
	a, _ := s.joined("cl-1", "s1")
	for _, c := range []struct {
		mode linkv1alpha1.AgentMode
		says bool
		want bool
	}{
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true, true},
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false, false},
		{linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, true, false},
	} {
		req := helloOf("s1")
		req.Mode, req.ApplyReads = c.mode, c.says
		if resp, reason := helloTo(t, s.server, a.id, req); reason != "" || resp.GetSession() == nil {
			t.Fatalf("no session: %v, refused %q", resp, reason)
		}
		if n := len(f.applyReads); n == 0 || f.applyReads[n-1] != c.want {
			t.Errorf("%v saying %v: the hooks heard %v, want %v", c.mode, c.says, f.applyReads, c.want)
		}
	}
}

// The hooks hear that an agent builds the settings form exactly as its
// Hello says it, in either mode: comparing changes no machine.
func TestTheSettingsWordReachesTheHooks(t *testing.T) {
	s := newStand(t)
	s.withApply(0)
	f := &fakeImports{}
	s.server.configImport = f
	a, _ := s.joined("cl-1", "s1")
	for _, c := range []struct {
		mode linkv1alpha1.AgentMode
		says bool
	}{
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, true},
		{linkv1alpha1.AgentMode_AGENT_MODE_MANAGE, false},
		{linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, true},
		{linkv1alpha1.AgentMode_AGENT_MODE_OBSERVE, false},
	} {
		req := helloOf("s1")
		req.Mode, req.IntentSettings = c.mode, c.says
		if resp, reason := helloTo(t, s.server, a.id, req); reason != "" || resp.GetSession() == nil {
			t.Fatalf("no session: %v, refused %q", resp, reason)
		}
		if n := len(f.settings); n == 0 || f.settings[n-1] != c.says {
			t.Errorf("%v saying %v: the hooks heard %v", c.mode, c.says, f.settings)
		}
	}
}

// A machine's settings come with their contract, or the reason there are
// none comes alone; a machine not read carries neither.
func TestSettingsAreTakenOnlyInTheirForm(t *testing.T) {
	read := func(m *linkv1alpha1.ConfigImportMachine) *linkv1alpha1.ConfigImportReadRequest {
		return &linkv1alpha1.ConfigImportReadRequest{Epoch: 1, Stream: "s1", Request: importID, Total: 1, Machine: m}
	}
	with := func(f func(m *linkv1alpha1.ConfigImportMachine)) *linkv1alpha1.ConfigImportMachine {
		m := &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Role: "worker", Text: "version: v1alpha1\n"}
		f(m)
		return m
	}
	sizes := []*linkv1alpha1.ConfigImportContract{{Contract: "1.13", Lines: 300}, {Contract: "1.14", Lines: 12}}
	for name, m := range map[string]*linkv1alpha1.ConfigImportMachine{
		"settings": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Settings, m.Contract, m.Contracts = "machine: {}\n", "1.14", sizes
		}),
		"a reason": with(func(m *linkv1alpha1.ConfigImportMachine) { m.SettingsReason = "noControlPlane" }),
		// Whether the hub knows it is the hook's: only the settings go.
		"a contract the hub may not know": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Settings, m.Contract = "machine: {}\n", "1.99"
		}),
		"an agent before it": with(func(*linkv1alpha1.ConfigImportMachine) {}),
		"a machine at its base": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Contract, m.Contracts = "1.14", sizes
		}),
		"a rendering": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Rendered, m.RenderedVersion = "version: v1alpha1\n", 3
		}),
		"a rendering's reason": with(func(m *linkv1alpha1.ConfigImportMachine) { m.RenderedReason = "noCluster" }),
	} {
		if !configImportReadForm(read(m)) {
			t.Errorf("%s: refused", name)
		}
	}
	for name, m := range map[string]*linkv1alpha1.ConfigImportMachine{
		"settings without a contract": with(func(m *linkv1alpha1.ConfigImportMachine) { m.Settings = "machine: {}\n" }),
		"a contract of another form": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Settings, m.Contract = "machine: {}\n", "v1.14"
		}),
		"settings beside their reason": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Settings, m.Contract, m.SettingsReason = "machine: {}\n", "1.14", "unreadable"
		}),
		"text and settings too large together": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Text, m.Settings, m.Contract = strings.Repeat("a", maxConfigImportText/2+1), strings.Repeat("a", maxConfigImportText/2), "1.14"
		}),
		"sizes without a contract": with(func(m *linkv1alpha1.ConfigImportMachine) { m.Contracts = sizes }),
		"a machine at its base of another form": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Contract, m.Contracts = "v1.14", sizes
		}),
		"sizes beside a reason": with(func(m *linkv1alpha1.ConfigImportMachine) { m.SettingsReason, m.Contracts = "unreadable", sizes }),
		"a size of another form": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Settings, m.Contract, m.Contracts = "machine: {}\n", "1.14", []*linkv1alpha1.ConfigImportContract{{Contract: "latest"}}
		}),
		"a reason not a word":            with(func(m *linkv1alpha1.ConfigImportMachine) { m.SettingsReason = "no control plane" }),
		"settings of a machine not read": {Machine: "10.0.0.1", Reason: "unreachable", SettingsReason: "noControlPlane"},
		"settings too large": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Settings, m.Contract = strings.Repeat("a", maxConfigImportText+1), "1.14"
		}),
		"a rendering without its version": with(func(m *linkv1alpha1.ConfigImportMachine) { m.Rendered = "version: v1alpha1\n" }),
		"a version without a rendering":   with(func(m *linkv1alpha1.ConfigImportMachine) { m.RenderedVersion = 3 }),
		"a rendering beside its reason": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Rendered, m.RenderedVersion, m.RenderedReason = "version: v1alpha1\n", 3, "unmerged"
		}),
		"a version beside a reason":       with(func(m *linkv1alpha1.ConfigImportMachine) { m.RenderedVersion, m.RenderedReason = 3, "unmerged" }),
		"a rendering's reason not a word": with(func(m *linkv1alpha1.ConfigImportMachine) { m.RenderedReason = "no cluster" }),
		"a version past the store's": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Rendered, m.RenderedVersion = "version: v1alpha1\n", math.MaxInt64+1
		}),
		"a rendering of a machine not read": {Machine: "10.0.0.1", Reason: "unreachable", RenderedReason: "noCluster"},
		"text, settings and rendering too large together": with(func(m *linkv1alpha1.ConfigImportMachine) {
			m.Text, m.Rendered, m.RenderedVersion = strings.Repeat("a", maxConfigImportText/2+1), strings.Repeat("a", maxConfigImportText/2), 1
		}),
	} {
		if configImportReadForm(read(m)) {
			t.Errorf("%s: taken", name)
		}
	}
}

// On the wire a machine of an import read may be as large as its bound,
// far beyond the 16 KiB the other calls take: a configuration with an
// inline manifest is read whole. Above its bound it is refused before it
// is read.
func TestAnImportReadOnTheWire(t *testing.T) {
	s := newStand(t)
	f := &fakeImports{}
	s.server.configImport = f
	a, epoch := s.joined("cl-1", "s1")
	c := s.client(a.cert)
	body := func(text string) []byte {
		b, err := proto.Marshal(&linkv1alpha1.ConfigImportReadRequest{Epoch: epoch, Stream: "s1", Request: importID, Total: 1,
			Machine: &linkv1alpha1.ConfigImportMachine{Machine: "10.0.0.1", Role: "worker", Text: text}})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	large := body("version: v1alpha1\n# " + strings.Repeat("x", 200<<10) + "\n")
	if status, refused, text := s.post(c, http.MethodPost, ConfigImportReadPath, large, nil); status != http.StatusOK || refused != "" {
		t.Fatalf("a read of %d bytes: %d, refused %q: %s", len(large), status, refused, text)
	}
	if len(f.results) != 1 {
		t.Fatalf("the read was not handed on: %d", len(f.results))
	}
	// One machine of a cluster's read at a time: a second at the same
	// moment is refused before its body is read.
	s.server.chunksMu.Lock()
	s.server.chunks[busyKey("cl-1", ConfigImportReadPath)] = true
	s.server.chunksMu.Unlock()
	if status, refused, _ := s.post(c, http.MethodPost, ConfigImportReadPath, large, nil); status != http.StatusServiceUnavailable || refused != string(RefusedOverload) {
		t.Errorf("a second read at the same moment: %d %q", status, refused)
	}
	s.server.chunksMu.Lock()
	delete(s.server.chunks, busyKey("cl-1", ConfigImportReadPath))
	s.server.chunksMu.Unlock()
	if status, refused, _ := s.post(c, http.MethodPost, ConfigImportReadPath, make([]byte, maxConfigImportReadBytes+1), nil); status != http.StatusBadRequest || refused != string(RefusedRequest) {
		t.Errorf("a read above its bound: %d, refused %q; want 400 %q", status, refused, RefusedRequest)
	}
}
