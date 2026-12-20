package link

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// Intent and IntentReport (docs/design/README-link-protocol.md, "The
// owner's intent"): the agent reads its own cluster's intent, compares each
// machine with it inside the cluster, and sends per machine a state for
// each field path of the intent, never a value.
//
// Both are held against the record as a chunk is (H2.0 to H2.2): only the
// active session of the active binding is answered, any other is Fenced and
// changes nothing (S1, S16). A taken call is heard by the session timer, as
// every request of the session is. Neither writes anything the protocol's
// model knows: the intent is the owner's, read from the API's store, and a
// report is a cache row of the API, written in its own transaction.
//
// A hub that is not given Options.IntentReport answers both "unimplemented",
// as a hub of a version without them does.

// Bounds of the two calls. A report holds at most maxIntentPaths entries
// (the API's bound on the paths of an intent), each with a document, a path
// a message and a layer within the API's lengths.
const (
	maxIntentPaths = 1000
	// maxWholeUnnamed bounds the extra paths a report of the whole form
	// counts and does not name: a machine's configuration has fewer leaves.
	maxWholeUnnamed       = 1 << 20
	maxIntentDocument     = 256
	maxIntentPath         = 1024
	maxIntentMessage      = 512
	maxIntentMachine      = 64
	maxIntentTalosVersion = 64
	maxIntentLayer        = 128
	// maxIntentReportBytes is the largest body of a report: every entry at
	// its bounds, and the rest of the request.
	maxIntentReportBytes = maxIntentPaths*(maxIntentDocument+maxIntentPath+maxIntentMessage+maxIntentLayer+16) + 4096
)

// IntentPath and IntentReportPath are the paths of the two calls.
const (
	IntentPath       = linkv1alpha1connect.AgentLinkIntentProcedure
	IntentReportPath = linkv1alpha1connect.AgentLinkIntentReportProcedure
)

var digestRE = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// activeSession holds the call's epoch and stream against the record,
// inside the caller's transaction: a refusal of the binding (H0), fenced
// when the session of the store is another (H2.1, H2.2), or neither.
func activeSession(ctx context.Context, q store.Queries, id pki.AgentIdentity, epoch uint64, stream string) (Refusal, bool, error) {
	refusal, err := bindingRefusal(ctx, q, id)
	if err != nil || refusal != "" {
		return refusal, false, err
	}
	sess, err := q.GetLinkSession(ctx, id.ClusterID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return "", false, err
	}
	if err != nil || uint64(sess.Epoch) != epoch || !sess.Stream.Valid || sess.Stream.String != stream ||
		!sess.Binding.Valid || sess.Binding.String != string(id.Binding) {
		return "", true, nil
	}
	return "", false, nil
}

func (s *Server) unimplemented() error {
	return connect.NewError(connect.CodeUnimplemented, errors.New("not implemented"))
}

func (s *Server) fencedIntent(ctx context.Context, what, clusterID, remote string, over bool) {
	s.refused(RefusedFenced)
	s.log.InfoContext(ctx, "link: "+what+" was answered Fenced: "+fencedWhy(over), "reason", string(RefusedFenced), "cluster", clusterID, "remote", remote)
}

// fencedWhy is why a call of a session was answered Fenced, for the log:
// its session is not the active one, or it is the active session in the
// store and this process took its hand-over (S17).
func fencedWhy(over bool) string {
	if over {
		return "its session was handed over"
	}
	return "it is not of the active session"
}

// intent answers an Intent of the verified identity: its own cluster's
// intent, and no other's.
func (s *Server) intent(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.IntentRequest, remote string) (*linkv1alpha1.IntentResponse, error) {
	if s.intentReport == nil {
		return nil, s.unimplemented()
	}
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a read of the intent gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	var (
		refusal Refusal
		fenced  bool
		over    bool
		set     *linkv1alpha1.ClusterIntent
		texts   []string
		layers  bool
	)
	read := s.intentSet
	if read == nil {
		read = textOnly
	}
	err = s.store.Read(ctx, func(q store.Queries) error {
		var err error
		set, texts, layers = nil, nil, false
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		set, texts, layers, err = read(ctx, q, id.ClusterID)
		return err
	})
	switch {
	case err != nil:
		return nil, s.unavailable(ctx, "the intent could not be read", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "a read of the intent", id.ClusterID, remote, over)
		return &linkv1alpha1.IntentResponse{Reply: &linkv1alpha1.IntentResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: s.now()})
	none := &linkv1alpha1.IntentResponse{Reply: &linkv1alpha1.IntentResponse_None{None: &linkv1alpha1.NoIntent{}}}
	if set == nil || set.GetVersion() < 1 || (set.GetPatches() == "" && len(set.GetLayers()) == 0) {
		return none, nil
	}
	// An agent that did not say in its Hello that it takes layers is given
	// no intent that has them: it would compare and apply the text alone,
	// which the layers may change on its machines.
	if len(set.GetLayers()) > 0 && !layers {
		if last, seen := s.unlayered.Swap(id.ClusterID, set.GetDigest()); !seen || last != set.GetDigest() {
			s.log.WarnContext(ctx, "link: the cluster's intent has targeted layers and its agent does not take them; it is given no intent (update the agent)", "cluster", id.ClusterID, "version", set.GetVersion(), "remote", remote)
		}
		return none, nil
	}
	// Judged outside the transaction (the verdict of a text is kept): a
	// stored text this hub refuses, as a hub with a later machinery
	// refuses a field an earlier one kept, is given to no agent, nor the
	// set it is a part of. The paths read lists its refused parts; the
	// owner replaces it.
	for _, t := range texts {
		if s.intentServed == nil || !s.intentServed(t) {
			if last, seen := s.refusedIntents.Swap(id.ClusterID, set.GetDigest()); !seen || last != set.GetDigest() {
				s.log.WarnContext(ctx, "link: the cluster's intent is refused by this hub and is not given to its agent; replace it", "cluster", id.ClusterID, "version", set.GetVersion(), "remote", remote)
			}
			return none, nil
		}
	}
	// An answer larger than an agent reads is given to none: the agent
	// would take nothing of it and say nothing. The API keeps no such
	// intent; one an earlier hub kept is withheld, and said here.
	if size := intentanswer.Size(set); size > intentanswer.MaxBytes {
		if last, seen := s.largeIntents.Swap(id.ClusterID, set.GetDigest()); !seen || last != set.GetDigest() {
			s.log.WarnContext(ctx, "link: the cluster's intent is larger than its agent reads of one answer and is not given to it; make it smaller", "cluster", id.ClusterID, "version", set.GetVersion(), "bytes", size, "limit", intentanswer.MaxBytes, "remote", remote)
		}
		return none, nil
	}
	return &linkv1alpha1.IntentResponse{Reply: &linkv1alpha1.IntentResponse_Intent{Intent: set}}, nil
}

// IntentSetFunc is what Options.IntentSet is: in the read transaction of
// an Intent, the cluster's intent as its agent is given it (nil for none),
// the texts the link judges before it gives it, and whether the agent said
// in its Hello that it takes targeted layers.
type IntentSetFunc func(ctx context.Context, q store.Queries, clusterID string) (set *linkv1alpha1.ClusterIntent, texts []string, layers bool, err error)

// textOnly is the intent's text alone, as a hub without layers gives it.
func textOnly(ctx context.Context, q store.Queries, clusterID string) (*linkv1alpha1.ClusterIntent, []string, bool, error) {
	row, err := q.GetClusterIntent(ctx, clusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return nil, nil, false, nil
	case err != nil:
		return nil, nil, false, err
	}
	if row.Patches == "" {
		return nil, nil, false, nil
	}
	return &linkv1alpha1.ClusterIntent{Patches: row.Patches, Version: uint64(row.Version), Digest: row.Digest}, []string{row.Patches}, false, nil
}

// intentReportForm says whether a report is in the form the link takes.
func intentReportForm(req *linkv1alpha1.IntentReportRequest) bool {
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) ||
		req.GetIntentVersion() == 0 || req.GetIntentVersion() > math.MaxInt64 || !digestRE.MatchString(req.GetIntentDigest()) ||
		req.GetMachine() == "" || len(req.GetMachine()) > maxIntentMachine ||
		len(req.GetTalosVersion()) > maxIntentTalosVersion || (req.GetTalosVersion() == "" && !req.GetNotCompared()) ||
		len(req.GetPaths()) > maxIntentPaths || (req.GetNotCompared() && len(req.GetPaths()) > 0) {
		return false
	}
	// A report of the whole form names only what does not match, so it
	// may name nothing; any other names every path of the intent.
	if !req.GetWhole() && (len(req.GetPaths()) == 0) != req.GetNotCompared() {
		return false
	}
	if !req.GetWhole() && (len(req.GetReachedLayers()) > 0 || req.GetUnnamed() > 0) {
		return false
	}
	if len(req.GetReachedLayers()) > maxIntentPaths || req.GetUnnamed() > maxWholeUnnamed {
		return false
	}
	for _, id := range req.GetReachedLayers() {
		if id == "" || len(id) > maxIntentLayer {
			return false
		}
	}
	for _, e := range req.GetPaths() {
		if e.GetDocument() == "" || len(e.GetDocument()) > maxIntentDocument || len(e.GetPath()) > maxIntentPath || len(e.GetMessage()) > maxIntentMessage ||
			len(e.GetLayer()) > maxIntentLayer {
			return false
		}
	}
	return true
}

// intentReportAnswer answers an IntentReport of the verified identity.
func (s *Server) intentReportAnswer(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.IntentReportRequest, remote string) (*linkv1alpha1.IntentReportResponse, error) {
	if s.intentReport == nil {
		return nil, s.unimplemented()
	}
	if !intentReportForm(req) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a comparison gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	// Held against the hub's records outside the store's one write
	// transaction; the write re-checks what may have changed.
	write, err := s.intentReport(ctx, id.ClusterID, req, now)
	if err != nil {
		return nil, s.intentReportRefused(ctx, "a comparison with the intent", id.ClusterID, remote, err)
	}
	var (
		refusal  Refusal
		fenced   bool
		over     bool
		changed  bool
		announce func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		changed, announce = false, nil
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		changed, announce, err = write(ctx, q)
		return err
	})
	switch {
	case errors.Is(err, content.ErrRefused):
		return nil, s.intentReportRefused(ctx, "a comparison with the intent", id.ClusterID, remote, err)
	case err != nil:
		return nil, s.unavailable(ctx, "a comparison could not be kept", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "a comparison", id.ClusterID, remote, over)
		return &linkv1alpha1.IntentReportResponse{Reply: &linkv1alpha1.IntentReportResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if changed {
		return &linkv1alpha1.IntentReportResponse{Reply: &linkv1alpha1.IntentReportResponse_Changed{Changed: &linkv1alpha1.IntentChanged{}}}, nil
	}
	if announce != nil {
		announce()
	}
	return &linkv1alpha1.IntentReportResponse{Reply: &linkv1alpha1.IntentReportResponse_Taken{Taken: &linkv1alpha1.IntentReportTaken{}}}, nil
}

// intentReportRefused answers a report refused for what it carries; any
// other error, that the hub could not decide.
func (s *Server) intentReportRefused(ctx context.Context, what, clusterID, remote string, err error) error {
	if !errors.Is(err, content.ErrRefused) {
		return s.unavailable(ctx, what+" could not be held against the records", clusterID, remote, err)
	}
	s.refused(RefusedReport)
	// The words name a rule, never what the agent sent.
	s.log.WarnContext(ctx, "link: "+what+" was refused", "reason", string(RefusedReport), "cluster", clusterID, "remote", remote, "rule", err.Error())
	cerr := connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s", RefusedReport))
	cerr.Meta().Set(RefusedHeader, string(RefusedReport))
	return cerr
}

// IntentReportFunc is what Options.IntentReport is: outside any
// transaction it holds a report against the API's records and returns
// write, which the link calls in its transaction after the session was
// held: changed when the intent is not of the version reported (nothing
// kept), announce after the commit. An error of either that wraps
// content.ErrRefused refuses the report for what it carries.
type IntentReportFunc func(ctx context.Context, clusterID string, r *linkv1alpha1.IntentReportRequest, now time.Time) (
	write func(ctx context.Context, q store.Queries) (changed bool, announce func(), err error), err error)
