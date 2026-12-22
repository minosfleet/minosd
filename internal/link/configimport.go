package link

import (
	"context"
	"errors"
	"fmt"
	"math"
	"regexp"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1/linkv1alpha1connect"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// ConfigImportHooks is what the link needs of the API's config imports.
// Each call runs in the store transaction of the link's call; Result in a
// read transaction, and what it returns in the write transaction.
type ConfigImportHooks interface {
	// Hello records what the Hello of the session of epoch said of
	// imports: reads, and the owner's setting ("allowed", "forbidden");
	// and whether it compares an intent of the whole form (whole), which
	// only an import saves.
	Hello(ctx context.Context, q store.Queries, clusterID string, epoch int64, reads bool, setting string, whole, settings, applyReads bool) (announce func(), err error)
	// Offer returns the import to give the cluster's agent in the session
	// of epoch, marked reading, or nil for none.
	Offer(ctx context.Context, q store.Queries, clusterID string, epoch int64, now time.Time) (offer *linkv1alpha1.ConfigImportOffer, announce func(), err error)
	// Reading says whether the cluster has the import request reading in
	// the session of epoch, in the link's write transaction: the hub holds
	// nothing of a read before it says so.
	Reading(ctx context.Context, q store.Queries, clusterID string, epoch int64, request string, now time.Time) (bool, error)
	// Refused ends the import request as refused when it is reading in the
	// session of epoch: its read is not sent again.
	Refused(ctx context.Context, q store.Queries, clusterID string, epoch int64, request string, now time.Time) (announce func(), err error)
	// Result judges the agent's read of an import offered in the session
	// of epoch, in a read transaction, and returns what keeps it in the
	// write transaction: known is false when the cluster has no such
	// import reading in it. A read that does not fit the import is an
	// error that wraps content.ErrRefused, from either: the link refuses
	// it.
	Result(ctx context.Context, q store.Queries, clusterID string, epoch int64, request string, machines []*linkv1alpha1.ConfigImportMachine, tooLarge bool, now time.Time) (
		write func(ctx context.Context, q store.Queries) (known bool, announce func(), err error), err error)
}

// ConfigImportIDRE is the form of an import's id, as the API makes it.
var ConfigImportIDRE = regexp.MustCompile(`^ci-[0-9a-f]{24}$`)

// The bounds of a read: one machine's configuration, the machines of one
// read, and one call.
const (
	maxConfigImportText      = 1 << 20
	maxConfigImportMachines  = 256
	maxConfigImportReadBytes = maxConfigImportText + 64<<10
	// ConfigImportReadPath is the call's path, which the guard gives the
	// bound above rather than MaxCallBytes.
	ConfigImportReadPath = linkv1alpha1connect.AgentLinkConfigImportReadProcedure
	// maxConfigImportPending bounds what the hub holds of reads it has
	// not all of, over every cluster.
	maxConfigImportPending = 64 << 20
	// maxConfigImportPendingRead bounds one cluster's read, as the API
	// keeps it whole: no cluster takes the pool alone.
	maxConfigImportPendingRead = 16 << 20
	// configImportPendingFor is how long a read not yet whole is held: an
	// import nobody finishes ends agentLost in this time on the API's side.
	configImportPendingFor = 10 * time.Minute
)

// importReads holds the machines of reads that have not all come yet, by
// cluster, in memory: a read is taken whole or not at all. A new session
// drops what an older one sent, and an offer what came of the read before
// it: the agent reads the import from its beginning.
type importReads struct {
	mu    sync.Mutex
	bytes int
	by    map[string]*importRead
	// refused counts the refusals of each cluster's last refused import.
	refused map[string]importRefusals
}

type importRefusals struct {
	request string
	times   int
}

// importTries is how often an agent sends the read of one import the hub
// refuses (internal/agent/run).
const importTries = 2

// errImportPoolFull says that the reads of other clusters hold all the hub
// keeps: the same read is taken later.
var errImportPoolFull = errors.New("the hub holds too much of reads not yet whole")

// errImportForm is the rule a read out of form breaks.
var errImportForm = errors.New("a read of another form than this hub takes")

// refusedAgain counts a refusal of the cluster's import; it says that the
// agent sends its read no more.
func (r *importReads) refusedAgain(clusterID, request string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	n := r.refused[clusterID]
	if n.request != request {
		n = importRefusals{request: request}
	}
	n.times++
	if n.times >= importTries {
		delete(r.refused, clusterID)
		return true
	}
	if r.refused == nil {
		r.refused = map[string]importRefusals{}
	}
	r.refused[clusterID] = n
	return false
}

type importRead struct {
	started  time.Time
	epoch    int64
	request  string
	total    int
	machines []*linkv1alpha1.ConfigImportMachine
	bytes    int
}

func (r *importReads) drop(clusterID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.by[clusterID]; ok {
		r.bytes -= p.bytes
		delete(r.by, clusterID)
	}
}

// forget ends the count of the cluster's refusals: its read was taken.
func (r *importReads) forget(clusterID string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	delete(r.refused, clusterID)
}

// dropOf drops the cluster's read only when it is the session of epoch's:
// a refused or fenced call of another session leaves the live one's.
func (r *importReads) dropOf(clusterID string, epoch int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.by[clusterID]; ok && p.epoch == epoch {
		r.bytes -= p.bytes
		delete(r.by, clusterID)
	}
}

// dropRead drops the cluster's read only when it is the read of request
// in the session of epoch.
func (r *importReads) dropRead(clusterID string, epoch int64, request string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if p, ok := r.by[clusterID]; ok && p.epoch == epoch && p.request == request {
		r.bytes -= p.bytes
		delete(r.by, clusterID)
	}
}

// size is what one machine of a read holds in the pool.
func importMachineSize(m *linkv1alpha1.ConfigImportMachine) int {
	n := len(m.GetText()) + len(m.GetMachine()) + len(m.GetRole()) + len(m.GetReason()) + len(m.GetRead()) +
		len(m.GetSettings()) + len(m.GetSettingsReason()) + len(m.GetContract()) +
		len(m.GetRendered()) + len(m.GetRenderedReason()) + 8
	for _, p := range m.GetOwnedByUpgrades() {
		n += len(p.GetDocument()) + len(p.GetPath())
	}
	for _, c := range m.GetContracts() {
		n += len(c.GetContract()) + 8
	}
	return n
}

// add keeps one machine of a read; it returns the read whole when it is
// the last, and an error for a machine that does not fit what came before.
func (r *importReads) add(clusterID string, epoch int64, request string, total int, m *linkv1alpha1.ConfigImportMachine, now time.Time) ([]*linkv1alpha1.ConfigImportMachine, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.by == nil {
		r.by = map[string]*importRead{}
	}
	// A read nobody finished in time is gone: its import has ended.
	for c, old := range r.by {
		if now.Sub(old.started) > configImportPendingFor {
			r.bytes -= old.bytes
			delete(r.by, c)
		}
	}
	p, ok := r.by[clusterID]
	if !ok || p.epoch != epoch || p.request != request {
		if ok {
			r.bytes -= p.bytes
		}
		p = &importRead{started: now, epoch: epoch, request: request, total: total}
		r.by[clusterID] = p
	}
	if p.total != total {
		return nil, errors.New("a read whose total changed")
	}
	size := importMachineSize(m)
	if p.bytes+size > maxConfigImportPendingRead {
		return nil, errors.New("a read larger than the hub keeps")
	}
	if r.bytes+size > maxConfigImportPending {
		return nil, errImportPoolFull
	}
	p.machines = append(p.machines, m)
	p.bytes += size
	r.bytes += size
	if len(p.machines) < total {
		return nil, nil
	}
	r.bytes -= p.bytes
	delete(r.by, clusterID)
	return p.machines, nil
}

// configImportSetting is the setting a Hello said, in the hook's words;
// reads is false for an agent that does not read imports.
func configImportSetting(s linkv1alpha1.ConfigImportSetting) (reads bool, setting string) {
	switch s {
	case linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_ALLOWED:
		return true, store.ConfigImportAllowed
	case linkv1alpha1.ConfigImportSetting_CONFIG_IMPORT_SETTING_FORBIDDEN:
		return true, store.ConfigImportForbidden
	}
	return false, ""
}

// configImportPoll answers a ConfigImportPoll of the verified identity.
func (s *Server) configImportPoll(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.ConfigImportPollRequest, remote string) (*linkv1alpha1.ConfigImportPollResponse, error) {
	if s.configImport == nil {
		return nil, s.unimplemented()
	}
	if req.GetEpoch() == 0 || req.GetEpoch() > math.MaxInt64 || !nameRE.MatchString(req.GetStream()) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a poll for config imports gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	var (
		refusal  Refusal
		fenced   bool
		over     bool
		offer    *linkv1alpha1.ConfigImportOffer
		announce func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		offer, announce = nil, nil
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		offer, announce, err = s.configImport.Offer(ctx, q, id.ClusterID, int64(req.GetEpoch()), now)
		return err
	})
	switch {
	case err != nil:
		return nil, s.unavailable(ctx, "a poll for config imports failed", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "a poll for config imports", id.ClusterID, remote, over)
		return &linkv1alpha1.ConfigImportPollResponse{Reply: &linkv1alpha1.ConfigImportPollResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: int64(req.GetEpoch()), at: now})
	if announce != nil {
		announce()
	}
	if offer == nil {
		return &linkv1alpha1.ConfigImportPollResponse{Reply: &linkv1alpha1.ConfigImportPollResponse_None{None: &linkv1alpha1.NoConfigImport{}}}, nil
	}
	// The agent asks only when it sends no read: one that did not come whole
	// was given up, and a machine of it would be there twice in the next.
	s.importReads.dropOf(id.ClusterID, int64(req.GetEpoch()))
	s.log.InfoContext(ctx, "link: a config import was given to the cluster's agent", "cluster", id.ClusterID, "request", offer.GetRequest(), "remote", remote)
	return &linkv1alpha1.ConfigImportPollResponse{Reply: &linkv1alpha1.ConfigImportPollResponse_Offer{Offer: offer}}, nil
}

// contractForm is a contract as the link names one: "1.14". Whether the
// hub knows it is the hook's to judge: an agent of a newer machinery may
// name one the hub does not, and only its settings go.
var contractForm = regexp.MustCompile(`^1\.[0-9]{1,3}$`)

// configImportReadNames says whether a read out of form still names its
// session and its import.
func configImportReadNames(req *linkv1alpha1.ConfigImportReadRequest) bool {
	return req.GetEpoch() != 0 && req.GetEpoch() <= math.MaxInt64 && nameRE.MatchString(req.GetStream()) && ConfigImportIDRE.MatchString(req.GetRequest())
}

// configImportReadForm says whether a read is in the form the link takes.
// What the text holds is the hook's to hold.
func configImportReadForm(req *linkv1alpha1.ConfigImportReadRequest) bool {
	if !configImportReadNames(req) {
		return false
	}
	if req.GetTooLarge() {
		return req.GetMachine() == nil
	}
	m := req.GetMachine()
	if m == nil || req.GetTotal() == 0 || req.GetTotal() > maxConfigImportMachines || len(m.GetMachine()) > 64 ||
		len(m.GetText()) > maxConfigImportText || len(m.GetOwnedByUpgrades()) > 64 ||
		len(m.GetText())+len(m.GetSettings())+len(m.GetRendered()) > maxConfigImportText || len(m.GetContracts()) > 8 {
		return false
	}
	if m.GetReason() != "" {
		return wordRE.MatchString(m.GetReason()) && m.GetText() == "" && m.GetRole() == "" && len(m.GetOwnedByUpgrades()) == 0 && m.GetRead() == "" &&
			m.GetSettings() == "" && m.GetSettingsReason() == "" && m.GetContract() == "" && len(m.GetContracts()) == 0 &&
			m.GetRendered() == "" && m.GetRenderedVersion() == 0 && m.GetRenderedReason() == ""
	}
	// A rendering with its version, or the reason there is none, or
	// neither (no intent of the settings form, or an agent before it).
	switch {
	case m.GetRenderedReason() != "":
		if !wordRE.MatchString(m.GetRenderedReason()) || m.GetRendered() != "" || m.GetRenderedVersion() != 0 {
			return false
		}
	case m.GetRendered() != "":
		if m.GetRenderedVersion() == 0 || m.GetRenderedVersion() > math.MaxInt64 {
			return false
		}
	case m.GetRenderedVersion() != 0:
		return false
	}
	// Settings, or the reason there are none, or neither from an agent
	// before them; a contract beside settings, also empty ones (a machine
	// at its base), and sizes only beside a contract.
	switch {
	case m.GetSettingsReason() != "":
		if !wordRE.MatchString(m.GetSettingsReason()) || m.GetSettings() != "" || m.GetContract() != "" || len(m.GetContracts()) != 0 {
			return false
		}
	case m.GetSettings() != "":
		if !contractForm.MatchString(m.GetContract()) {
			return false
		}
	case m.GetContract() != "":
		if !contractForm.MatchString(m.GetContract()) {
			return false
		}
	default:
		if len(m.GetContracts()) != 0 {
			return false
		}
	}
	for _, c := range m.GetContracts() {
		if !contractForm.MatchString(c.GetContract()) {
			return false
		}
	}
	if m.GetRead() != "" && !intent.ReadDigestForm.MatchString(m.GetRead()) {
		return false
	}
	for _, p := range m.GetOwnedByUpgrades() {
		if len(p.GetDocument()) > 256 || len(p.GetPath()) > 1024 {
			return false
		}
	}
	return m.GetText() != ""
}

// configImportRead answers a ConfigImportRead of the verified identity.
func (s *Server) configImportRead(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.ConfigImportReadRequest, remote string) (*linkv1alpha1.ConfigImportReadResponse, error) {
	if s.configImport == nil {
		return nil, s.unimplemented()
	}
	form := configImportReadForm(req)
	if !form && !configImportReadNames(req) {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}
	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		return nil, s.unavailable(ctx, "a config import read gave up waiting for another request of its cluster", id.ClusterID, remote, err)
	}
	defer unlock()
	now := s.now()
	if !form {
		// An agent of another release may send what this hub does not take:
		// it stops after its tries as with any refusal.
		return nil, s.importRefused(ctx, id, req, remote, now, RefusedRequest, errImportForm)
	}
	epoch := int64(req.GetEpoch())
	// The session first: a call of another session, or of none, never
	// touches what the live one has sent. Then the import: nothing of a
	// machine is held for an import the cluster does not have reading in
	// this session, so an id the agent made up holds none of the pool.
	var (
		refusal Refusal
		fenced  bool
		over    bool
		reading = true
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		var err error
		if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
			return err
		}
		if !req.GetTooLarge() {
			reading, err = s.configImport.Reading(ctx, q, id.ClusterID, epoch, req.GetRequest(), now)
		}
		return err
	})
	switch {
	case err != nil:
		return nil, s.unavailable(ctx, "a config import read could not be checked", id.ClusterID, remote, err)
	case refusal != "":
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.fencedIntent(ctx, "a config import read", id.ClusterID, remote, over)
		return &linkv1alpha1.ConfigImportReadResponse{Reply: &linkv1alpha1.ConfigImportReadResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	case !reading:
		// What was held of this read goes with its import.
		s.importReads.dropRead(id.ClusterID, epoch, req.GetRequest())
		s.sessions.hear(id.ClusterID, heard{epoch: epoch, at: now})
		s.log.InfoContext(ctx, "link: a config import read names no import given to this session", "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.ConfigImportReadResponse{Reply: &linkv1alpha1.ConfigImportReadResponse_Unknown{Unknown: &linkv1alpha1.ConfigImportUnknown{}}}, nil
	}
	var whole []*linkv1alpha1.ConfigImportMachine
	if !req.GetTooLarge() {
		if whole, err = s.importReads.add(id.ClusterID, epoch, req.GetRequest(), int(req.GetTotal()), req.GetMachine(), now); err != nil {
			s.importReads.dropOf(id.ClusterID, epoch)
			if errors.Is(err, errImportPoolFull) {
				return nil, s.unavailable(ctx, "a config import read could not be held", id.ClusterID, remote, err)
			}
			return nil, s.importRefused(ctx, id, req, remote, now, RefusedReport, err)
		}
	}
	// The read is judged before the write transaction: the parse of every
	// machine's text does not hold the store's one writer.
	var keep func(ctx context.Context, q store.Queries) (bool, func(), error)
	if whole != nil || req.GetTooLarge() {
		err = s.store.Read(ctx, func(q store.Queries) error {
			var err error
			keep, err = s.configImport.Result(ctx, q, id.ClusterID, epoch, req.GetRequest(), whole, req.GetTooLarge(), now)
			return err
		})
	}
	var (
		known    = true
		announce func()
	)
	if err == nil {
		err = s.store.Write(ctx, func(q store.Queries) error {
			var err error
			known, announce = true, nil
			if refusal, fenced, over, err = s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream()); err != nil || refusal != "" || fenced {
				return err
			}
			if whole == nil && !req.GetTooLarge() {
				// Not all of the read has come: nothing is kept yet.
				return nil
			}
			known, announce, err = keep(ctx, q)
			return err
		})
	}
	switch {
	case isReadRefusal(err):
		s.importReads.dropOf(id.ClusterID, epoch)
		return nil, s.importRefused(ctx, id, req, remote, now, RefusedReport, err)
	case err != nil:
		s.importReads.dropOf(id.ClusterID, epoch)
		return nil, s.unavailable(ctx, "a config import read could not be kept", id.ClusterID, remote, err)
	case refusal != "":
		s.importReads.dropOf(id.ClusterID, epoch)
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case fenced:
		s.importReads.dropOf(id.ClusterID, epoch)
		s.fencedIntent(ctx, "a config import read", id.ClusterID, remote, over)
		return &linkv1alpha1.ConfigImportReadResponse{Reply: &linkv1alpha1.ConfigImportReadResponse_Fenced{Fenced: &linkv1alpha1.Fenced{}}}, nil
	}
	s.sessions.hear(id.ClusterID, heard{epoch: epoch, at: now})
	if announce != nil {
		announce()
	}
	if !known {
		// A read the import no longer has: what was held of it goes.
		s.importReads.dropRead(id.ClusterID, epoch, req.GetRequest())
		s.log.InfoContext(ctx, "link: a config import read names no import given to this session", "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.ConfigImportReadResponse{Reply: &linkv1alpha1.ConfigImportReadResponse_Unknown{Unknown: &linkv1alpha1.ConfigImportUnknown{}}}, nil
	}
	if req.GetTooLarge() {
		// The read ends too large: nothing more of it comes, so what was
		// held of it goes.
		s.importReads.dropRead(id.ClusterID, epoch, req.GetRequest())
	}
	if whole != nil || req.GetTooLarge() {
		s.importReads.forget(id.ClusterID)
		s.log.InfoContext(ctx, "link: the cluster's agent sent a config import read", "cluster", id.ClusterID, "request", req.GetRequest(), "machines", len(whole), "tooLarge", req.GetTooLarge(), "remote", remote)
	}
	return &linkv1alpha1.ConfigImportReadResponse{Reply: &linkv1alpha1.ConfigImportReadResponse_Taken{Taken: &linkv1alpha1.ConfigImportReadTaken{}}}, nil
}

// importRefused answers a read the hub does not take. The agent sends the
// read of one import importTries times and no more, whatever its version:
// at the last of them the import ends, instead of waiting for a read that
// does not come.
func (s *Server) importRefused(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.ConfigImportReadRequest, remote string, now time.Time, reason Refusal, why error) error {
	s.refused(reason)
	s.log.WarnContext(ctx, "link: a config import read was refused", "reason", string(reason), "cluster", id.ClusterID, "request", req.GetRequest(), "remote", remote, "rule", why.Error())
	if s.importReads.refusedAgain(id.ClusterID, req.GetRequest()) {
		var announce func()
		err := s.store.Write(ctx, func(q store.Queries) (err error) {
			announce = nil
			refusal, fenced, _, err := s.callSession(ctx, q, id, req.GetEpoch(), req.GetStream())
			if err != nil || refusal != "" || fenced {
				return err
			}
			announce, err = s.configImport.Refused(ctx, q, id.ClusterID, int64(req.GetEpoch()), req.GetRequest(), now)
			return err
		})
		if err != nil {
			// The import then ends when its time does.
			s.log.ErrorContext(ctx, "link: a config import whose read was refused could not be ended", "cluster", id.ClusterID, "request", req.GetRequest(), "error", err.Error())
		} else if announce != nil {
			announce()
		}
	}
	cerr := connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("%s", reason))
	cerr.Meta().Set(RefusedHeader, string(reason))
	return cerr
}

// isReadRefusal says that a hook refused a read that does not fit its
// import (content.ErrRefused), rather than failing.
func isReadRefusal(err error) bool { return errors.Is(err, content.ErrRefused) }

func (l linkService) ConfigImportPoll(ctx context.Context, req *connect.Request[linkv1alpha1.ConfigImportPollRequest]) (*connect.Response[linkv1alpha1.ConfigImportPollResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.configImportPoll(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}

func (l linkService) ConfigImportRead(ctx context.Context, req *connect.Request[linkv1alpha1.ConfigImportReadRequest]) (*connect.Response[linkv1alpha1.ConfigImportReadResponse], error) {
	id, err := l.caller(ctx, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	resp, err := l.s.configImportRead(ctx, id, req.Msg, req.Peer().Addr)
	if err != nil {
		return nil, err
	}
	return connect.NewResponse(resp), nil
}
