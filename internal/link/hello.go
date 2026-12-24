package link

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/agentimage"
	"github.com/minosfleet/minosd/internal/link/clusterca"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// Hello is H1 of the protocol (docs/design/README-link-protocol.md): it
// grants a session, which is an epoch, to the stream that asks.
//
// What is in the store, written in the one transaction of a Hello and
// synced before the answer: the epoch of the cluster, and the binding and
// the stream its session belongs to. What is in this process's memory: when
// the hub last heard of that session. A session is live while the hub heard
// of the session of the store's epoch within the session timeout; a hub
// that starts again has heard of none, and a revoked binding ends its
// epoch in the database, so what memory holds of it no longer counts.

// DefaultSessionTimeout is how long a session stays live after the hub last
// heard of it.
const DefaultSessionTimeout = 90 * time.Second

// heard is when the hub last heard of the session of an epoch.
type heard struct {
	epoch int64
	at    time.Time
}

// sessions is the session timer: per cluster, the last sign of life of its
// session. A Hello holds the lock of its cluster across its whole
// transaction, so that the answer and the timer cannot disagree; clusters
// do not wait for each other.
type sessions struct {
	mu    sync.Mutex // guards the maps, never held across a transaction
	last  map[string]heard
	locks map[string]chan struct{}
	// versions holds, per cluster, the agent's version as the Hello of
	// the session this process granted last said it.
	versions map[string]saidVersion
	// over holds, per cluster, the epoch this process took a HandOver
	// for: a later call of that epoch is Fenced (see handOver). One entry
	// per cluster, as the other maps; a granted Hello clears it.
	over map[string]int64
}

// saidVersion is what the Hello that was granted an epoch said of the
// agent's version: "" when it said none.
type saidVersion struct {
	epoch   int64
	version string
}

// lock takes the lock of a cluster's session, or gives up when ctx ends:
// a Hello does not wait past its request's deadline. The table of locks
// has one entry per cluster that ever said Hello.
func (ss *sessions) lock(ctx context.Context, clusterID string) (unlock func(), err error) {
	ss.mu.Lock()
	l, ok := ss.locks[clusterID]
	if !ok {
		l = make(chan struct{}, 1)
		ss.locks[clusterID] = l
	}
	ss.mu.Unlock()
	select {
	case l <- struct{}{}:
		return func() { <-l }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// said records what the Hello that was granted the epoch said of the
// agent's version.
func (ss *sessions) said(clusterID string, epoch int64, version string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.versions[clusterID] = saidVersion{epoch: epoch, version: version}
}

// versionOf returns what the Hello granted the epoch said of the agent's
// version, and false when this process did not grant that epoch: a hub
// that started again takes the chunks of the session in the store without
// a new Hello, and does not know what its Hello said.
func (ss *sessions) versionOf(clusterID string, epoch int64) (string, bool) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	v, ok := ss.versions[clusterID]
	if !ok || v.epoch != epoch {
		return "", false
	}
	return v.version, true
}

func (ss *sessions) hear(clusterID string, h heard) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	ss.last[clusterID] = h
}

// nameRE is the form of a stream and of a key generation: what the store
// takes as a stream (1 to 64 bytes, no NUL), narrowed to characters that
// mean nothing in a log line or a query.
var nameRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// bindingRefusal holds an identity against the record, inside the caller's
// transaction: "" when its binding is the active binding of its cluster,
// revoked when the hub remembers ending that binding, unknown otherwise.
func bindingRefusal(ctx context.Context, q store.Queries, id pki.AgentIdentity) (Refusal, error) {
	cur, err := q.GetCurrentLinkBinding(ctx, id.ClusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return "", err
	case cur.State == store.LinkBindingActive && cur.ClusterID == id.ClusterID && id.Binding.Valid() && cur.Binding == string(id.Binding):
		return "", nil
	}
	b, err := q.GetLinkBinding(ctx, string(id.Binding))
	switch {
	case errors.Is(err, store.ErrNotFound):
		return RefusedUnknown, nil
	case err != nil:
		return "", err
	case b.ClusterID == id.ClusterID && b.State == store.LinkBindingRevoked:
		return RefusedRevoked, nil
	}
	return RefusedUnknown, nil
}

// hello answers a Hello of the verified identity.
func (s *Server) hello(ctx context.Context, id pki.AgentIdentity, req *linkv1alpha1.HelloRequest, remote string) (*linkv1alpha1.HelloResponse, error) {
	stream := req.GetStream()
	// A request that is not in the form of a Hello changes nothing.
	if !nameRE.MatchString(stream) || !nameRE.MatchString(req.GetKeyGeneration()) ||
		req.GetBufferedLow() == 0 || req.GetBufferedLow()-1 > req.GetBufferedHigh() {
		return nil, s.refusedError(ctx, RefusedRequest, id.ClusterID, remote)
	}

	// The agent's version is only shown: one that does not have the form
	// of a version is taken as none, so that it costs the observation
	// nothing, and nothing of it is kept or logged.
	version := req.GetAgentVersion()
	if !content.IsVersion(version) {
		version = ""
	}

	unlock, err := s.sessions.lock(ctx, id.ClusterID)
	if err != nil {
		// The request's deadline ended while another Hello of the cluster
		// held the lock. Nothing was read or written.
		s.refused(RefusedUnavailable)
		s.log.WarnContext(ctx, "link: a Hello gave up waiting for another Hello of its cluster", "reason", string(RefusedUnavailable), "cluster", id.ClusterID, "remote", remote)
		cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedUnavailable)))
		cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
		return nil, cerr
	}
	defer unlock()
	now := s.now()
	manage := req.GetMode() == linkv1alpha1.AgentMode_AGENT_MODE_MANAGE
	// Only an agent in the manage mode takes requests at all; what an
	// observing agent says of chosen machines means nothing.
	chooses := manage && req.GetChosenMachines()
	// The agent's image is said only in the manage mode, and only one of
	// the pinned form is kept: anything else is taken as none, so that no
	// update is offered against it.
	image := ""
	if manage && agentimage.Valid(req.GetAgentImage()) == nil {
		image = req.GetAgentImage()
	}
	var (
		refusal      Refusal
		busy         bool
		epoch        int64
		returned     bool
		modeSaid     func()
		imageSaid    func()
		upgradesSaid func()
		importSaid   func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		refusal, busy, epoch, returned, modeSaid, imageSaid, upgradesSaid, importSaid = "", false, 0, false, nil, nil, nil, nil
		// H1.1 (H0): the binding is held against the record again here, in
		// the transaction that grants. The check of the request's
		// certificate ran before it, on another view of the store.
		var err error
		if refusal, err = bindingRefusal(ctx, q, id); err != nil || refusal != "" {
			return err
		}
		cur, err := q.GetLinkSession(ctx, id.ClusterID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return err
		}
		// H1.2: a live session of another stream is not taken. H1.3: the
		// stream that holds the session takes it over at once.
		if s.live(id.ClusterID, cur.Epoch, now) && !(cur.Stream.Valid && cur.Stream.String == stream) {
			busy = true
			return nil
		}
		// H1.4: a new epoch, and the session is this stream's.
		if epoch, err = q.OpenLinkSession(ctx, id.ClusterID, string(id.Binding), stream); err != nil {
			return err
		}
		// A goodbye loses to a later Hello: an agent of the binding is
		// back, so the cluster is shown as joined again, and the silence
		// rule says from the time of its last report whether it reports.
		if returned, err = clearGoodbye(ctx, q, id.ClusterID); err != nil {
			return err
		}
		// Which Kubernetes cluster the agent is in, said again at every
		// Hello: a CA the owner rotated is known at the next enrolment.
		if ca := clusterca.Said(req.GetKubernetesCa()); len(ca) > 0 {
			if _, err = q.SetClusterAgentKubeCA(ctx, id.ClusterID, clusterca.Join(ca)); err != nil {
				return err
			}
		}
		// The agent's mode, as this Hello says it, is the cluster's from
		// now on: an agent that says none observes. Not part of the
		// protocol's model: data, like the agent's version.
		if s.apply != nil {
			// The layers are taken in this session only: a later Hello
			// that does not say so, or one through a hub that does not
			// write it, leaves another epoch active.
			var layersEpoch, removalsEpoch, batchesEpoch int64
			if req.GetIntentLayers() {
				layersEpoch = epoch
			}
			if req.GetIntentRemovals() {
				removalsEpoch = epoch
			}
			// Batches are a word of the manage mode only.
			if manage && req.GetApplyBatches() {
				batchesEpoch = epoch
			}
			modeSaid, err = s.apply.Mode(ctx, q, id.ClusterID, manage, chooses, layersEpoch, removalsEpoch, batchesEpoch, now)
			if err != nil {
				return err
			}
			// Matching layers by keys is taken in this session only, and
			// only by a hub that keeps what the agent says of them.
			if s.intentMatchFn != nil {
				var matchEpoch int64
				if req.GetIntentMatch() {
					matchEpoch = epoch
				}
				if _, err = q.SetClusterAgentIntentMatch(ctx, id.ClusterID, matchEpoch); err != nil {
					return err
				}
				// So is matching an intent's members, which says roles
				// too: an agent that matches members says each one's role.
				var membersEpoch int64
				if req.GetIntentMembers() {
					membersEpoch = epoch
				}
				if _, err = q.SetClusterAgentIntentMembers(ctx, id.ClusterID, membersEpoch); err != nil {
					return err
				}
			}
			if s.update != nil {
				// Updates are a word of the manage mode only, taken in this
				// session only.
				var updatesEpoch int64
				if manage && req.GetAgentUpdates() {
					updatesEpoch = epoch
				}
				if imageSaid, err = s.update.Hello(ctx, q, id.ClusterID, epoch, manage, image, updatesEpoch, now); err != nil {
					return err
				}
			}
			if s.configImport != nil {
				// Config imports are a word of either mode, said again at
				// every Hello.
				reads, setting := configImportSetting(req.GetConfigImport())
				// Checking a machine against its read is a word of the
				// manage mode only: only its engine changes machines.
				if importSaid, err = s.configImport.Hello(ctx, q, id.ClusterID, epoch, reads, setting, req.GetIntentWhole(), req.GetIntentSettings(), manage && req.GetApplyReads()); err != nil {
					return err
				}
			}
			if s.upgrade != nil {
				// Upgrade requests are a word of the manage mode only, said
				// again at every Hello.
				upgrades := manage && req.GetUpgradeRequests()
				upgradesSaid, err = s.upgrade.Hello(ctx, q, id.ClusterID, epoch, upgrades, upgrades && req.GetUpgradeSchematic(),
					upgrades && req.GetUpgradeKubernetes(), upgrades && req.GetUpgradeSteps(),
					upgrades && req.GetUpgradeSteps() && req.GetUpgradeDrainHolds(), upgrades && req.GetUpgradeChecks(), now)
			}
		}
		return err
	})
	switch {
	case err != nil:
		s.refused(RefusedUnavailable)
		s.log.ErrorContext(ctx, "link: a Hello failed", "reason", string(RefusedUnavailable), "cluster", id.ClusterID, "remote", remote, "error", err.Error())
		cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedUnavailable)))
		cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
		return nil, cerr
	case refusal != "":
		// S16: a refusal changes nothing, the session timer included.
		return nil, s.refusedError(ctx, refusal, id.ClusterID, remote)
	case busy:
		// S16: Busy is no sign of life of the session it protects.
		s.refused(RefusedBusy)
		s.log.InfoContext(ctx, "link: a Hello was answered Busy: a live session belongs to another stream", "reason", string(RefusedBusy), "cluster", id.ClusterID, "remote", remote)
		return &linkv1alpha1.HelloResponse{Reply: &linkv1alpha1.HelloResponse_Busy{Busy: &linkv1alpha1.Busy{}}}, nil
	}
	// The epoch is committed. Only now does the timer hear of its session.
	s.sessions.hear(id.ClusterID, heard{epoch: epoch, at: now})
	s.sessions.said(id.ClusterID, epoch, version)
	// The new epoch is not one that was handed over: the mark of an
	// earlier one goes.
	s.sessions.granted(id.ClusterID)
	// H1.5: an assembly of an older epoch is dropped.
	s.assemblies.drop(id.ClusterID)
	if returned && s.attachment != nil {
		s.attachment(id.ClusterID)
	}
	if modeSaid != nil {
		modeSaid()
	}
	if imageSaid != nil {
		imageSaid()
	}
	if upgradesSaid != nil {
		upgradesSaid()
	}
	if importSaid != nil {
		importSaid()
	}
	// A read of an earlier session is not taken whole: the import is given
	// again in this one.
	s.importReads.drop(id.ClusterID)
	s.log.InfoContext(ctx, "link: a session was granted", "cluster", id.ClusterID, "epoch", epoch, "stream", stream, "remote", remote)
	// H1.6: deltas are not built yet, so there is nothing to go on with:
	// every session starts with a snapshot, and no Hello is told a
	// position. The session names what this hub takes (numbered
	// snapshots, the system components and the other parts of a
	// snapshot, apply and upgrade requests, the waits for apply words,
	// agent updates), so that an agent sends or asks for each only where
	// the hub takes it.
	return &linkv1alpha1.HelloResponse{Reply: &linkv1alpha1.HelloResponse_Session{Session: &linkv1alpha1.Session{
		Epoch: uint64(epoch), Resume: linkv1alpha1.Resume_RESUME_SNAPSHOT, NumberedSnapshots: true, Components: true, Settings: true, HostNames: true, EtcdMemberStatus: true, KernelAndBoot: true, DrainHolds: true, PinnedPods: true, ConfigNames: true,
		ApplyRequests: s.apply != nil, ApplyTakeover: s.apply != nil, ApplyWait: s.apply != nil && s.applyWords,
		AgentUpdates: s.apply != nil && s.update != nil, UpgradeRequests: s.apply != nil && s.upgrade != nil,
		ConfigImports: s.configImport != nil, ReadFailures: s.readFailure != nil, IntentMatch: s.intentMatchFn != nil,
		ApiServerAddressesProblem: true, MembersPartialProblem: true,
	}}}, nil
}

// live reports whether the session of the given epoch of the cluster is
// live at now: the hub heard of that very epoch within the session timeout.
// The caller holds the lock of the cluster's session.
func (s *Server) live(clusterID string, epoch int64, now time.Time) bool {
	s.sessions.mu.Lock()
	h, ok := s.sessions.last[clusterID]
	s.sessions.mu.Unlock()
	return ok && h.epoch == epoch && now.Sub(h.at) < s.sessionTimeout
}
