package link

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/hub/apiserver"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The intent calls are asked of the server directly, as an identity the
// certificate check verified, as the tests of Hello and Leave do; the
// report is kept by the hub's own writer.

const intentText = "machine:\n  sysctls:\n    vm.max_map_count: \"262144\"\n  install:\n    disk: /dev/sda\n"

// withIntents gives the stand's server the hub's writer of reports.
func (s *stand) withIntents() {
	s.server.intentReport = (&apiserver.IntentReports{Store: s.store}).Prepare
	s.server.intentSet = apiserver.LinkIntent
}

// saveIntent keeps an intent of a cluster as the API would, at version, and
// has the agent of the cluster's session, if there is one, take settings.
func (s *stand) saveIntent(clusterID, text string, version int64) {
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.PutClusterIntent(ctx, store.ClusterIntent{ClusterID: clusterID, ID: "in-" + clusterID, Patches: text,
			Version: version, Digest: intent.Digest(text), SavedByKind: "anonymous", Etag: "e", Form: "settings", Contract: "1.14"})
	})
	s.write(func(ctx context.Context, q store.Queries) error {
		sess, err := q.GetLinkSession(ctx, clusterID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err == nil {
			_, err = q.SetClusterAgentIntentSettings(ctx, clusterID, sess.Epoch)
		}
		return err
	})
}

// machine puts a machine of the address into the cluster's view.
func (s *stand) machine(clusterID, addr string) string {
	id := apiserver.MachineID(clusterID, addr)
	s.write(func(ctx context.Context, q store.Queries) error {
		return q.UpsertMachine(ctx, store.Machine{ID: id, ClusterID: clusterID, Doc: `{"id":"` + id + `"}`})
	})
	return id
}

func (s *stand) readIntent(id pki.AgentIdentity, epoch uint64, stream string) (*linkv1alpha1.IntentResponse, Refusal, error) {
	s.t.Helper()
	resp, err := s.server.intent(context.Background(), id, &linkv1alpha1.IntentRequest{Epoch: epoch, Stream: stream}, "test")
	return resp, refusalOf(err), err
}

func (s *stand) report(id pki.AgentIdentity, req *linkv1alpha1.IntentReportRequest) (*linkv1alpha1.IntentReportResponse, Refusal, error) {
	s.t.Helper()
	resp, err := s.server.intentReportAnswer(context.Background(), id, req, "test")
	return resp, refusalOf(err), err
}

func refusalOf(err error) Refusal {
	var cerr *connect.Error
	if errors.As(err, &cerr) {
		return Refusal(cerr.Meta().Get(RefusedHeader))
	}
	return ""
}

// reportOf is a report of the machine against the intent's text: states are
// those of its sysctl and its install disk, and only what does not match is
// named.
func reportOf(epoch uint64, stream, machine string, version uint64, digest string, states ...linkv1alpha1.IntentPathState) *linkv1alpha1.IntentReportRequest {
	r := &linkv1alpha1.IntentReportRequest{Epoch: epoch, Stream: stream, Machine: machine, IntentVersion: version, IntentDigest: digest, TalosVersion: "v1.14.5", Whole: true}
	for i, p := range []string{`machine.sysctls."vm.max_map_count"`, "machine.install.disk"} {
		if i < len(states) && states[i] != linkv1alpha1.IntentPathState_INTENT_PATH_STATE_MATCHES {
			r.Paths = append(r.Paths, &linkv1alpha1.IntentPathResult{Document: "v1alpha1", Path: p, State: states[i]})
		}
	}
	return r
}

func (s *stand) keptReport(machineID string) (store.IntentReport, bool) {
	var (
		r     store.IntentReport
		found bool
	)
	s.write(func(ctx context.Context, q store.Queries) error {
		var err error
		r, err = q.GetIntentReport(ctx, machineID)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		found = err == nil
		return err
	})
	return r, found
}

// The agent reads its own cluster's intent in its session, and nothing of
// another cluster: the binding names the cluster.
func TestTheAgentReadsItsOwnClustersIntent(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	a, e := s.joined("cl-1", "s1")
	b, eb := s.joined("cl-2", "s1")
	s.saveIntent("cl-2", intentText, 3)

	resp, reason, err := s.readIntent(a.id, e, "s1")
	if err != nil || resp.GetNone() == nil {
		t.Fatalf("a cluster without an intent: %v, refused %q, %v; want none", resp, reason, err)
	}
	resp, _, err = s.readIntent(b.id, eb, "s1")
	if err != nil || resp.GetIntent().GetVersion() != 3 || resp.GetIntent().GetPatches() != intentText || resp.GetIntent().GetDigest() != intent.Digest(intentText) {
		t.Fatalf("the cluster's own intent: %v, %v", resp, err)
	}
	s.saveIntent("cl-1", "machine:\n  install:\n    disk: /dev/sdb\n", 1)
	resp, _, _ = s.readIntent(a.id, e, "s1")
	if strings.Contains(resp.GetIntent().GetPatches(), "sysctls") {
		t.Error("an agent read another cluster's intent")
	}
}

// Only the active session of the active binding is answered; another
// session is Fenced, a revoked binding refused, and neither is heard by the
// session timer.
func TestTheIntentIsReadOnlyInTheActiveSession(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	a, e := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 1)
	s.unchanged("a read of another epoch", "cl-1", func() {
		if resp, reason, _ := s.readIntent(a.id, e+1, "s1"); resp.GetFenced() == nil {
			t.Errorf("another epoch: %v, refused %q; want Fenced", resp, reason)
		}
		if resp, reason, _ := s.readIntent(a.id, e, "s2"); resp.GetFenced() == nil {
			t.Errorf("another stream: %v, refused %q; want Fenced", resp, reason)
		}
	})
	if _, reason, _ := s.readIntent(a.id, 0, "s1"); reason != RefusedRequest {
		t.Errorf("an epoch of zero: refused %q, want %q", reason, RefusedRequest)
	}
	s.revokeBinding("cl-1")
	if _, reason, _ := s.readIntent(a.id, e, "s1"); reason != RefusedRevoked {
		t.Errorf("a revoked binding: refused %q, want %q", reason, RefusedRevoked)
	}
	if _, reason, _ := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 1, intent.Digest(intentText))); reason != RefusedRevoked {
		t.Errorf("a report of a revoked binding: refused %q, want %q", reason, RefusedRevoked)
	}
}

// A report against the version the hub holds, of a machine in the view,
// naming exactly the intent's paths, is kept; one against an older version
// is answered "changed" and not kept; everything out of form is refused.
func TestAReportIsHeldAgainstWhatTheHubHolds(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	a, e := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 2)
	id := s.machine("cl-1", "10.0.0.1")
	digest := intent.Digest(intentText)

	resp, reason, err := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 2, digest, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS))
	if err != nil || resp.GetTaken() == nil {
		t.Fatalf("a good report: %v, refused %q, %v", resp, reason, err)
	}
	if r, ok := s.keptReport(id); !ok || r.IntentVersion != 2 || !strings.Contains(r.Paths, `"state":"differs"`) || r.TalosVersion != "v1.14.5" {
		t.Errorf("the kept report: %+v %v", r, ok)
	}
	// The digest of the machine's values is kept with it, and a new one
	// under the same states at once.
	for _, d := range []string{"a", "b"} {
		held := reportOf(e, "s1", "10.0.0.1", 2, digest, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS)
		held.ValuesDigest = "0123456789abcdef:" + strings.Repeat(d, 64)
		if resp, reason, err := s.report(a.id, held); err != nil || resp.GetTaken() == nil {
			t.Fatalf("a report with its values' digest: %v, refused %q, %v", resp, reason, err)
		}
		if r, _ := s.keptReport(id); r.ValuesDigest != held.ValuesDigest {
			t.Errorf("the kept digest of the values: %q, want %q", r.ValuesDigest, held.ValuesDigest)
		}
	}
	// A path the agent says was changed on the machine is marked when the
	// version is another than the last report's.
	s.saveIntent("cl-1", intentText+"# saved again\n", 3)
	again := intent.Digest(intentText + "# saved again\n")
	moved := reportOf(e, "s1", "10.0.0.1", 3, again, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_ABSENT)
	moved.Paths[0].Changed = true
	if resp, reason, err := s.report(a.id, moved); err != nil || resp.GetTaken() == nil {
		t.Fatalf("a report of a change made on the machine: %v, refused %q, %v", resp, reason, err)
	}
	if r, _ := s.keptReport(id); strings.Count(r.Paths, `"changedOnMachine":true`) != 1 {
		t.Errorf("the change made on the machine is not marked once: %s", r.Paths)
	}
	s.saveIntent("cl-1", intentText, 4)
	if resp, reason, err := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 4, digest, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS)); err != nil || resp.GetTaken() == nil {
		t.Fatalf("a report after it: %v, refused %q, %v", resp, reason, err)
	}
	if resp, _, _ := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 1, digest)); resp.GetChanged() == nil {
		t.Errorf("a report of an older version: %v, want Changed", resp)
	}
	if r, _ := s.keptReport(id); !strings.Contains(r.Paths, `"state":"differs"`) {
		t.Error("a report of an older version replaced the kept one")
	}

	bad := map[string]*linkv1alpha1.IntentReportRequest{
		"a version never given":        reportOf(e, "s1", "10.0.0.1", 5, digest),
		"another digest":               reportOf(e, "s1", "10.0.0.1", 4, intent.Digest("x")),
		"a machine not in the view":    reportOf(e, "s1", "10.0.0.9", 4, digest),
		"a machine that is no address": reportOf(e, "s1", "node-1", 4, digest),
		"a state out of the enum":      reportOf(e, "s1", "10.0.0.1", 4, digest, 9),
		"an unspecified state":         reportOf(e, "s1", "10.0.0.1", 4, digest, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_UNSPECIFIED),
	}
	differs := linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS
	named := reportOf(e, "s1", "10.0.0.1", 4, digest, differs)
	named.Paths[0].State = linkv1alpha1.IntentPathState_INTENT_PATH_STATE_MATCHES
	bad["a path that matches, named"] = named
	layered := reportOf(e, "s1", "10.0.0.1", 4, digest, differs)
	layered.Paths[0].Layer = "ly-none"
	bad["a path of a layer the intent does not have"] = layered
	reached := reportOf(e, "s1", "10.0.0.1", 4, digest)
	reached.ReachedLayers = []string{"ly-none"}
	bad["a layer the intent does not have"] = reached
	twice := reportOf(e, "s1", "10.0.0.1", 4, digest, differs, differs)
	twice.Paths[1] = twice.Paths[0]
	bad["a path twice"] = twice
	extra := reportOf(e, "s1", "10.0.0.1", 4, digest, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_EXTRA)
	extra.Paths[0].Path = "machine.files"
	bad["an extra path where imports are not allowed"] = extra
	valued := reportOf(e, "s1", "10.0.0.1", 4, digest, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_INVALID)
	valued.Paths[0].Message = "the patched configuration fails Talos validation at 262144"
	bad["a message that carries a value"] = valued
	onDiffers := reportOf(e, "s1", "10.0.0.1", 4, digest, differs)
	onDiffers.Paths[0].Message = core.MsgSettingsUnmerged
	bad["a message on a path that differs"] = onDiffers
	everyPath := reportOf(e, "s1", "10.0.0.1", 4, digest, differs)
	everyPath.Whole = false
	bad["a report of an earlier release's agent"] = everyPath
	badValues := reportOf(e, "s1", "10.0.0.1", 4, digest)
	badValues.ValuesDigest = "secret-value"
	bad["a digest of values that is not one"] = badValues
	badTalos := reportOf(e, "s1", "10.0.0.1", 4, digest)
	badTalos.TalosVersion = "secret-value"
	bad["a Talos version that is not one"] = badTalos
	for what, req := range bad {
		resp, reason, _ := s.report(a.id, req)
		if reason != RefusedReport && reason != RefusedRequest {
			t.Errorf("%s: %v, refused %q; want a refusal", what, resp, reason)
		}
	}
	if strings.Contains(s.logs.String(), "262144") || strings.Contains(s.logs.String(), "secret-value") || strings.Contains(s.logs.String(), "node-1") {
		t.Error("the hub's log repeats what a refused report carried")
	}
	if r, _ := s.keptReport(id); !strings.Contains(r.Paths, `"state":"differs"`) {
		t.Error("a refused report changed the kept one")
	}
	good := reportOf(e, "s1", "10.0.0.1", 4, digest, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_INVALID)
	good.Paths[0].Message = core.MsgSettingsUnmerged
	if resp, reason, err := s.report(a.id, good); resp.GetTaken() == nil {
		t.Errorf("an invalid path with a fixed message: %v, refused %q, %v", resp, reason, err)
	}
	if resp, _, _ := s.report(a.id, reportOf(e+1, "s1", "10.0.0.1", 4, digest)); resp.GetFenced() == nil {
		t.Errorf("a report of another epoch: %v, want Fenced", resp)
	}
}

// A hub that is not given the writer of reports answers both calls
// "unimplemented", as a hub without them does.
func TestAHubWithoutTheIntentCallsAnswersUnimplemented(t *testing.T) {
	s := newStand(t)
	a, e := s.joined("cl-1", "s1")
	if _, _, err := s.readIntent(a.id, e, "s1"); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("Intent: %v, want unimplemented", err)
	}
	if _, _, err := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 1, intent.Digest(intentText))); connect.CodeOf(err) != connect.CodeUnimplemented {
		t.Errorf("IntentReport: %v, want unimplemented", err)
	}
}

// A machine the agent could not compare is told as such: the kept report
// goes and the API shows the machine not compared. A report equal to the
// kept one writes nothing within a minute of the kept time, and after it
// moves only that time (the record's age is its last receipt).
func TestAMachineNotComparedLosesItsReport(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	a, e := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 1)
	id := s.machine("cl-1", "10.0.0.1")
	digest := intent.Digest(intentText)
	if resp, reason, err := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 1, digest)); resp.GetTaken() == nil {
		t.Fatalf("a report: %v %q %v", resp, reason, err)
	}
	first, _ := s.keptReport(id)
	s.advance(59 * time.Second)
	if resp, _, _ := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 1, digest)); resp.GetTaken() == nil {
		t.Fatalf("the same report again: %v", resp)
	}
	if again, _ := s.keptReport(id); again.ReportedAt != first.ReportedAt {
		t.Error("a report equal to the kept one was written again within a minute")
	}
	s.advance(2 * time.Second)
	if resp, _, _ := s.report(a.id, reportOf(e, "s1", "10.0.0.1", 1, digest)); resp.GetTaken() == nil {
		t.Fatalf("the same report a minute later: %v", resp)
	}
	again, _ := s.keptReport(id)
	if again.ReportedAt <= first.ReportedAt {
		t.Error("the same report received after a minute did not move the kept time")
	}
	if again.Paths != first.Paths || again.IntentVersion != first.IntentVersion || again.IntentDigest != first.IntentDigest {
		t.Error("the same report received again changed more than the kept time")
	}
	nc := &linkv1alpha1.IntentReportRequest{Epoch: e, Stream: "s1", Machine: "10.0.0.1", IntentVersion: 1, IntentDigest: digest, NotCompared: true}
	if resp, reason, err := s.report(a.id, nc); resp.GetTaken() == nil {
		t.Fatalf("a machine not compared: %v %q %v", resp, reason, err)
	}
	if _, ok := s.keptReport(id); ok {
		t.Error("the report of a machine not compared is still kept")
	}
	withPaths := reportOf(e, "s1", "10.0.0.1", 1, digest, linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS)
	withPaths.NotCompared = true
	if _, reason, _ := s.report(a.id, withPaths); reason != RefusedRequest {
		t.Errorf("not compared with entries: refused %q, want %q", reason, RefusedRequest)
	}
}

// A report is read whole only up to its bound, and one report of a
// cluster at a time is on its way through the hub.
func TestAReportOnTheWire(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	a, e := s.joined("cl-1", "s1")
	c := s.client(a.cert)
	body, err := proto.Marshal(reportOf(e, "s1", "10.0.0.1", 1, intent.Digest(intentText)))
	if err != nil {
		t.Fatal(err)
	}
	s.server.chunksMu.Lock()
	s.server.chunks[busyKey("cl-1", IntentReportPath)] = true
	s.server.chunksMu.Unlock()
	if status, refused, _ := s.post(c, http.MethodPost, IntentReportPath, body, nil); status != http.StatusServiceUnavailable || refused != string(RefusedOverload) {
		t.Errorf("a second report at the same moment: %d %q", status, refused)
	}
	if status, refused, _ := s.post(c, http.MethodPost, SnapshotChunkPath, []byte{}, nil); refused == string(RefusedOverload) {
		t.Errorf("a chunk was held up by a report: %d", status)
	}
	s.server.chunksMu.Lock()
	delete(s.server.chunks, busyKey("cl-1", IntentReportPath))
	s.server.chunksMu.Unlock()
	big := make([]byte, maxIntentReportBytes+1)
	if status, refused, _ := s.post(c, http.MethodPost, IntentReportPath, big, nil); refused != string(RefusedRequest) {
		t.Errorf("a report over its bound: %d %q", status, refused)
	}
	if status, refused, text := s.post(c, http.MethodPost, IntentReportPath, body, nil); status != http.StatusOK || refused != "" {
		t.Errorf("a report in bounds: %d %q %s", status, refused, text)
	}
}

// The intent saved again between the read of a report and its write: the
// write answers changed and keeps nothing.
func TestAnIntentSavedDuringAReportKeepsNothing(t *testing.T) {
	s := newStand(t)
	_, e := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 1)
	id := s.machine("cl-1", "10.0.0.1")
	write, err := (&apiserver.IntentReports{Store: s.store}).Prepare(context.Background(), "cl-1",
		reportOf(e, "s1", "10.0.0.1", 1, intent.Digest(intentText)), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	s.saveIntent("cl-1", intentText, 2)
	var changed bool
	s.write(func(ctx context.Context, q store.Queries) (err error) {
		changed, _, err = write(ctx, q)
		return err
	})
	if !changed {
		t.Error("a report prepared against version 1 was written after version 2 was saved")
	}
	if _, ok := s.keptReport(id); ok {
		t.Error("a report of an older version is kept")
	}
}

// A stored text this hub refuses (an earlier hub kept it), and an intent of
// an old form, are given to no agent: the agent hears that there is no
// intent, and nothing of the text is in the answer or the log.
func TestAnIntentThisHubRefusesIsGivenToNoAgent(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	a, e := s.joined("cl-1", "s1")
	none := func(what string) {
		t.Helper()
		resp, reason, err := s.readIntent(a.id, e, "s1")
		if err != nil || resp.GetNone() == nil || resp.GetIntent() != nil {
			t.Fatalf("%s: %v, refused %q, %v; want none", what, resp, reason, err)
		}
		if b, _ := proto.Marshal(resp); strings.Contains(string(b), "zq81hidden") {
			t.Errorf("%s: the answer carries the text", what)
		}
		if strings.Contains(s.logs.String(), "zq81hidden") {
			t.Errorf("%s: the log carries the text:\n%s", what, s.logs)
		}
	}
	// Refused by today's checks; the API would not have kept it.
	s.saveIntent("cl-1", "machine:\n  token: zq81hidden\n", 2)
	none("a stored text this hub refuses")
	for v, form := range []string{"", "patches", "whole"} {
		s.saveIntent("cl-1", intentText+"# zq81hidden\n", int64(3+v))
		s.write(func(ctx context.Context, q store.Queries) error {
			row, err := q.GetClusterIntent(ctx, "cl-1")
			if err != nil {
				return err
			}
			row.Form, row.Contract = form, ""
			return q.PutClusterIntent(ctx, row)
		})
		none("an intent of the form " + strconv.Quote(form))
		if resp, _, err := s.report(a.id, reportOf(e, "s1", "10.0.0.1", uint64(3+v), intent.Digest(intentText+"# zq81hidden\n"))); err != nil || resp.GetChanged() == nil {
			t.Errorf("a report against an intent of the form %q: %v, %v; want it answered as of another version", form, resp, err)
		}
	}
	s.saveIntent("cl-1", intentText, 6)
	if resp, _, err := s.readIntent(a.id, e, "s1"); err != nil || resp.GetIntent().GetVersion() != 6 {
		t.Fatalf("a text the hub keeps: %v, %v", resp, err)
	}
}

// An agent that did not say in this session that it takes settings is given
// no intent.
func TestAnAgentOfAnEarlierReleaseIsGivenNoIntent(t *testing.T) {
	s := newStand(t)
	s.withIntents()
	s.withApply(0)
	a, _ := s.joined("cl-1", "s1")
	s.saveIntent("cl-1", intentText, 1)
	for _, takes := range []bool{false, true, false} {
		req := helloOf("s1")
		req.IntentSettings = takes
		hr, reason := helloTo(t, s.server, a.id, req)
		if reason != "" || hr.GetSession() == nil {
			t.Fatalf("no session: %v %q", hr, reason)
		}
		resp, _, err := s.readIntent(a.id, hr.GetSession().GetEpoch(), "s1")
		if err != nil || (resp.GetIntent() != nil) != takes || (resp.GetNone() != nil) == takes {
			t.Errorf("an agent that takes settings (%v): %v, %v", takes, resp, err)
		}
	}
}

// The intent calls are not served without the reader of the intent.
func TestTheIntentCallsNeedTheReaderOfTheIntent(t *testing.T) {
	s := newStand(t)
	o := Options{CA: s.ca, Store: s.store, IPs: []net.IP{net.ParseIP("127.0.0.1")}, Log: slog.New(slog.DiscardHandler), IntentReport: (&apiserver.IntentReports{Store: s.store}).Prepare}
	if _, err := New(o); err == nil || !strings.Contains(err.Error(), "IntentSet") {
		t.Errorf("New without IntentSet: %v", err)
	}
	o.IntentSet = apiserver.LinkIntent
	if _, err := New(o); err != nil {
		t.Errorf("New with both: %v", err)
	}
}
