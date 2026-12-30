package link

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"sync"
	"time"

	"connectrpc.com/connect"
	"golang.org/x/time/rate"

	"github.com/minosfleet/minosd/internal/jointoken"
	"github.com/minosfleet/minosd/internal/link/clusterca"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// The agents of a cluster whose agents Talos runs get their first
// certificates in two steps, and no join token is ever in the cluster:
//
//  1. EnrolMachines, the owner's call. minosctl reads, with the owner's own
//     talosconfig, the certificate request each agent wrote in its
//     directory, and sends them all in one call with a join token it holds
//     in memory. One transaction spends the token, revokes the cluster's
//     other unused tokens and its unfetched attach links (as an enrolment
//     does), makes one binding for each request, signs its certificate and
//     records it as the binding's last certificate. It revokes no binding:
//     an agent bound before goes on. A request whose key is bound already
//     to a live binding of the cluster that has not renewed is answered
//     with that binding (a run of the attach cut after the hub's commit,
//     and run again). One whose key is the first, the current or the
//     previous key of any other binding of the cluster, live or revoked,
//     is refused, and so is the whole call: those three keys of each
//     binding are all the hub remembers of its keys, and none of them is
//     bound again.
//  2. Pickup, the agent's call. It sends its request and a proof that it
//     holds the request's key on this connection (pki.CheckPickupProof).
//     Only then is the record read, and it answers the certificate recorded
//     for that key while it waits: the binding is active, has never been
//     renewed, and the certificate is inside its dates. It signs nothing
//     and writes nothing, so a Pickup sent again gets the same certificate.
//     From the agent's first renewal on, the rule of the keys
//     (renewPinned) holds, and Pickup has nothing more to give.
//
// The hub writes every certificate's subject and name itself
// (pki.CA.SignAgent); a request gives its key and nothing else.

// MaxAgentsPerCluster bounds the live bindings of a cluster whose agents
// Talos runs, and so the requests of one EnrolMachines.
const MaxAgentsPerCluster = 16

// The limits of the two calls a stranger can reach besides Enrol: per
// source address (an IPv4 address, or the /64 of an IPv6 one), and for all
// of them together. They are held once the call's body, of at most
// MaxCallBytes, is read and decoded, and before any certificate request in
// it is parsed. A source that passes them gets the same work done for every
// request of the same size: a parse, a check of a signature, and for a
// valid proof alone one read of the record.
//
// Callers without a certificate share the limit of all: a flood from many
// addresses holds new attaches (EnrolMachines) and pickups at overload
// while it lasts. Agents already bound, which show a certificate, are not
// held by it, and neither is Enrol; Enrol and EnrolMachines share the
// bound of enrolments in progress at once, which a flood of either can
// fill, as a flood of Enrol always could.
//
// No interval of the agent's Pickup is set yet: it must fit the agents of
// all the clusters behind one address together in two calls a second.
const (
	sourceEvery   = 500 * time.Millisecond
	sourceBurst   = 32
	allEvery      = 10 * time.Millisecond
	allBurst      = 200
	limitsSources = 4096
	// pickups bounds the Pickups at work at once.
	pickups = 16
)

// errForm: an EnrolMachines for a cluster with an agent of today's form, or
// an Enrol for a cluster whose agents Talos runs.
var errForm = errors.New("link: the cluster's agents are of the other form")

// RefusedRequestHeader names, in a refusal "request" of EnrolMachines, the
// place of the request refused in the call: a decimal number, counted from
// 1, and nothing else.
const RefusedRequestHeader = "Minosd-Link-Refused-Request"

// errAgentRequest is a request of an EnrolMachines that is refused; i is
// its place in the call, counted from 1. It names no key.
type errAgentRequest struct {
	i   int
	why string
}

func (e errAgentRequest) Error() string {
	return fmt.Sprintf("link: request %d of the call: %s", e.i, e.why)
}

// errTooManyAgents: more requests than a call takes, or more live bindings
// than a cluster may have after it.
var errTooManyAgents = errors.New("link: more agents than a cluster has")

// EnrolledAgent is what EnrolMachines did with one request.
type EnrolledAgent struct {
	Binding        string
	KeyFingerprint string
	BoundBefore    bool
}

// agentRequest is a request of EnrolMachines, checked.
type agentRequest struct {
	csr []byte
	fp  string
}

// formOf says which form the cluster's agents are of, by the bindings the
// record holds: talosContainer when any of them ever was (an agent that
// Talos runs, once bound, is never replaced by an enrolment that revokes
// all), deployment when a live one is of today's form, and "" when the
// record holds neither.
func formOf(bindings []store.LinkBinding) string {
	form := ""
	for _, b := range bindings {
		switch {
		case b.Form == store.LinkFormTalosContainer:
			return store.LinkFormTalosContainer
		case b.Form == store.LinkFormDeployment && b.State != store.LinkBindingRevoked:
			form = store.LinkFormDeployment
		}
	}
	return form
}

// checkAgentRequests checks the requests of one EnrolMachines for the
// cluster: each in the one form the hub signs, none twice.
func checkAgentRequests(csrs [][]byte, clusterID string) ([]agentRequest, error) {
	if len(csrs) == 0 || len(csrs) > MaxAgentsPerCluster {
		return nil, errTooManyAgents
	}
	out := make([]agentRequest, 0, len(csrs))
	seen := map[string]bool{}
	for i, csr := range csrs {
		pub, err := pki.RequestKey(csr, clusterID)
		if err != nil {
			return nil, errAgentRequest{i + 1, "it is not the one certificate request the hub signs for the cluster"}
		}
		fp, err := pki.KeyFingerprint(pub)
		if err != nil {
			return nil, errAgentRequest{i + 1, "its key cannot be encoded"}
		}
		if seen[fp] {
			return nil, errAgentRequest{i + 1, "its key is the key of another request of the call"}
		}
		seen[fp] = true
		out = append(out, agentRequest{csr: csr, fp: fp})
	}
	return out, nil
}

// bindAgents makes, inside the caller's Write, one binding of the form
// talosContainer for each request that is not bound yet, signs its
// certificate and records it as the binding's last. It revokes nothing. A
// request whose key is the current key of a live binding of the cluster
// that never renewed and whose certificate is inside its dates is that
// binding again; a key that is the first, the current or the previous key
// of any other binding of the cluster, live or revoked, refuses the call. The cluster's live bindings after it are at
// most MaxAgentsPerCluster.
func (s *Server) bindAgents(ctx context.Context, q store.Queries, clusterID, boundBy string, reqs []agentRequest, now time.Time) ([]EnrolledAgent, error) {
	bindings, err := q.ListLinkBindings(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	live := 0
	for _, b := range bindings {
		if b.State == store.LinkBindingRevoked {
			continue
		}
		if b.Form != store.LinkFormTalosContainer {
			return nil, errForm
		}
		live++
	}
	out := make([]EnrolledAgent, len(reqs))
	var fresh []int
	for i, r := range reqs {
		found := false
		for _, b := range bindings {
			isK, isP, isF := keysOf(b, r.fp)
			if !isK && !isP && !isF {
				continue
			}
			found = true
			if b.State == store.LinkBindingActive && isK && !b.PrevKeyFingerprint.Valid &&
				b.CertNotAfter.Valid && now.Unix() < b.CertNotAfter.Int64 {
				out[i] = EnrolledAgent{Binding: b.Binding, KeyFingerprint: r.fp, BoundBefore: true}
				break
			}
			return nil, errAgentRequest{i + 1, "its key is one an agent of the cluster was bound with or holds: the agent makes a new key and writes a new request"}
		}
		if !found {
			fresh = append(fresh, i)
		}
	}
	if live+len(fresh) > MaxAgentsPerCluster {
		return nil, errTooManyAgents
	}
	for _, i := range fresh {
		id := pki.AgentIdentity{ClusterID: clusterID, Binding: pki.NewBinding()}
		if err := q.InsertAgentBinding(ctx, store.NewAgentBinding{Binding: string(id.Binding), ClusterID: clusterID,
			CreatedAt: store.Micros(now), BoundBy: boundBy}); err != nil {
			return nil, err
		}
		_, issued, err := s.signFor(reqs[i].csr, id)
		if err != nil {
			return nil, err
		}
		if ok, err := q.ActivateLinkBindingWithKey(ctx, string(id.Binding), issued); err != nil {
			return nil, err
		} else if !ok {
			return nil, errNotPending
		}
		out[i] = EnrolledAgent{Binding: string(id.Binding), KeyFingerprint: reqs[i].fp}
	}
	return out, nil
}

// keysOf says whether fp is the current, the previous or the first key of
// the binding: the keys the hub remembers of it.
func keysOf(b store.LinkBinding, fp string) (current, previous, first bool) {
	return b.KeyFingerprint.Valid && b.KeyFingerprint.String == fp,
		b.PrevKeyFingerprint.Valid && b.PrevKeyFingerprint.String == fp,
		b.FirstKeyFingerprint.Valid && b.FirstKeyFingerprint.String == fp
}

// enrolMachines spends the join token and binds the agents of its cluster,
// one for each request.
func (s *Server) enrolMachines(ctx context.Context, token string, csrs [][]byte, kubeCA []string, remote string) ([]EnrolledAgent, error) {
	if !s.strangers.allow(remote) {
		return nil, s.refusedError(ctx, RefusedOverload, "", remote)
	}
	select {
	case s.enrolSlots <- struct{}{}:
		defer func() { <-s.enrolSlots }()
	default:
		return nil, s.refusedError(ctx, RefusedOverload, "", remote)
	}
	now := s.now().UTC()
	err := s.store.Read(ctx, func(q store.Queries) error {
		_, err := jointoken.Usable(ctx, q, token, now)
		return err
	})
	var (
		bound     []EnrolledAgent
		clusterID string
		tokenID   string
		revoked   []string
		links     []string
	)
	if err == nil {
		err = s.store.Write(ctx, func(q store.Queries) error {
			bound, clusterID, tokenID, revoked, links = nil, "", "", nil, nil
			t, err := jointoken.Spend(ctx, q, token, now)
			if err != nil {
				return err
			}
			clusterID = t.ClusterID
			reqs, err := checkAgentRequests(csrs, t.ClusterID)
			if err != nil {
				return err
			}
			c, err := q.GetCluster(ctx, t.ClusterID)
			if err != nil {
				return err
			}
			if clusterca.Other(clusterca.Split(c.AgentKubeCa), kubeCA) {
				return errOtherCluster
			}
			if len(kubeCA) > 0 {
				if _, err := q.SetClusterAgentKubeCA(ctx, t.ClusterID, clusterca.Join(kubeCA)); err != nil {
					return err
				}
			}
			if bound, err = s.bindAgents(ctx, q, t.ClusterID, store.LinkBoundByAttach, reqs, now); err != nil {
				return err
			}
			// A token that was issued and not used could bind an agent of
			// anyone's choosing later; an unfetched attach link would issue
			// one. They end here, as at an enrolment.
			if revoked, err = jointoken.RevokeOthers(ctx, q, t); err != nil {
				return err
			}
			if links, err = jointoken.RevokeAttachLinks(ctx, q, t.ClusterID); err != nil {
				return err
			}
			tokenID = t.ID
			return nil
		})
	}
	var bad errAgentRequest
	switch {
	case err == nil:
	case errors.Is(err, jointoken.ErrRefused):
		return nil, s.refusedError(ctx, RefusedJoin, "", remote)
	case errors.Is(err, errOtherCluster):
		s.log.WarnContext(ctx, "link: an enrolment of machines was refused: the agents are in another Kubernetes cluster than the one this record's agent was in; the join token is not spent", "cluster", clusterID, "remote", remote)
		return nil, s.refusedError(ctx, RefusedOtherCluster, clusterID, remote)
	case errors.Is(err, errForm):
		s.log.WarnContext(ctx, "link: an enrolment of machines was refused: the cluster has an agent of today's form, in a Deployment; detach it first; the join token is not spent", "cluster", clusterID, "remote", remote)
		return nil, s.refusedError(ctx, RefusedForm, clusterID, remote)
	case errors.As(err, &bad):
		// The caller holds a token that counts: it may know which request
		// was refused, by its place. The token is not spent.
		s.refused(RefusedRequest)
		s.log.InfoContext(ctx, "link: an enrolment of machines was refused; the join token is not spent", "reason", string(RefusedRequest), "cluster", clusterID, "request", bad.i, "why", bad.why, "remote", remote)
		cerr := connect.NewError(connect.CodeInvalidArgument, errors.New(bad.Error()))
		cerr.Meta().Set(RefusedHeader, string(RefusedRequest))
		cerr.Meta().Set(RefusedRequestHeader, strconv.Itoa(bad.i))
		return nil, cerr
	case errors.Is(err, errTooManyAgents):
		s.refused(RefusedSize)
		s.log.InfoContext(ctx, "link: an enrolment of machines was refused: no request, or more agents than a cluster has", "reason", string(RefusedSize), "cluster", clusterID, "max", MaxAgentsPerCluster, "remote", remote)
		cerr := connect.NewError(connect.CodeInvalidArgument, fmt.Errorf("one to %d requests, and at most %d agents in a cluster", MaxAgentsPerCluster, MaxAgentsPerCluster))
		cerr.Meta().Set(RefusedHeader, string(RefusedSize))
		return nil, cerr
	default:
		s.refused(RefusedUnavailable)
		s.log.ErrorContext(ctx, "link: an enrolment of machines failed", "reason", string(RefusedUnavailable), "remote", remote, "error", err.Error())
		cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedUnavailable)))
		cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
		return nil, cerr
	}
	made := 0
	for _, b := range bound {
		if !b.BoundBefore {
			made++
		}
	}
	// Bindings and fingerprints are public; the token's value and the
	// requests are not logged.
	s.log.InfoContext(ctx, "link: the agents of a cluster were bound; no binding was revoked; the cluster's other unused join tokens and its unfetched attach links are revoked",
		"cluster", clusterID, "requests", len(bound), "boundNow", made, "joinToken", tokenID, "revokedJoinTokens", len(revoked), "revokedAttachLinks", len(links), "remote", remote)
	s.enrolled(clusterID, tokenID, revoked)
	return bound, nil
}

// pickupKey is the context key of a connection's export, set for a Pickup
// before the call is decoded.
type pickupKey struct{}

// pickup answers the certificate that waits for the request's key, once
// the proof holds for this connection.
func (s *Server) pickup(ctx context.Context, msg *linkv1alpha1.PickupRequest, remote string) ([]byte, error) {
	if !s.strangers.allow(remote) {
		return nil, s.refusedError(ctx, RefusedOverload, "", remote)
	}
	select {
	case s.pickupSlots <- struct{}{}:
		defer func() { <-s.pickupSlots }()
	default:
		return nil, s.refusedError(ctx, RefusedOverload, "", remote)
	}
	exported, _ := ctx.Value(pickupKey{}).([]byte)
	clusterID, csr := msg.GetClusterId(), msg.GetCertificateRequest()
	pub, err := pki.RequestKey(csr, clusterID)
	if err != nil || len(exported) != pki.PickupExporterBytes {
		return nil, s.refusedError(ctx, RefusedRequest, "", remote)
	}
	// Before the record is read: a caller who does not hold the key learns
	// nothing of whether a certificate waits for it.
	if !pki.CheckPickupProof(pub, exported, csr, msg.GetProof()) {
		return nil, s.refusedError(ctx, RefusedUnknown, "", remote)
	}
	fp, err := pki.KeyFingerprint(pub)
	if err != nil {
		return nil, s.refusedError(ctx, RefusedRequest, "", remote)
	}
	now := s.now().UTC()
	var (
		cert    []byte
		refusal Refusal
		binding string
	)
	err = s.store.Read(ctx, func(q store.Queries) error {
		cert, refusal, binding = nil, RefusedUnknown, ""
		bindings, err := q.ListLinkBindings(ctx, clusterID)
		if err != nil {
			return err
		}
		for _, b := range bindings {
			isK, isP, isF := keysOf(b, fp)
			if !isK && !isP && !isF {
				continue
			}
			switch {
			case b.State == store.LinkBindingRevoked:
				refusal = RefusedRevoked
			case b.State == store.LinkBindingActive && b.Form == store.LinkFormTalosContainer && isK && !b.PrevKeyFingerprint.Valid &&
				b.CertNotAfter.Valid && now.Unix() < b.CertNotAfter.Int64:
				der, err := s.lastCertificate(b, pki.AgentIdentity{ClusterID: clusterID, Binding: pki.Binding(b.Binding)})
				if err != nil {
					// Not in its form, or past its dates by the CA's clock:
					// nothing waits.
					return nil
				}
				cert, refusal, binding = der, "", b.Binding
			}
			return nil
		}
		return nil
	})
	if err != nil {
		s.refused(RefusedUnavailable)
		s.log.ErrorContext(ctx, "link: a pickup failed", "reason", string(RefusedUnavailable), "remote", remote, "error", err.Error())
		cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedUnavailable)))
		cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
		return nil, cerr
	}
	if refusal != "" {
		return nil, s.refusedError(ctx, refusal, "", remote)
	}
	s.log.InfoContext(ctx, "link: an agent collected its certificate", "cluster", clusterID, "binding", binding, "remote", remote)
	return cert, nil
}

// strangerLimits holds the limits of the calls a stranger can make: for
// each source address, and for all of them. What it remembers is bounded:
// past limitsSources the source heard of longest ago is forgotten, and the
// limit of all still holds.
type strangerLimits struct {
	mu    sync.Mutex
	all   *rate.Limiter
	held  map[string]*list.Element
	order *list.List
	now   func() time.Time
}

type heldSource struct {
	key string
	lim *rate.Limiter
}

func newStrangerLimits(now func() time.Time) *strangerLimits {
	return &strangerLimits{all: rate.NewLimiter(rate.Every(allEvery), allBurst), held: map[string]*list.Element{}, order: list.New(), now: now}
}

// sourceOf is what a remote address is limited under: its IPv4 address, or
// the /64 of its IPv6 one; the text as it is when it is not an address.
func sourceOf(remote string) string {
	host, _, err := net.SplitHostPort(remote)
	if err != nil {
		host = remote
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return host
	}
	ip = ip.Unmap().WithZone("")
	if ip.Is4() {
		return ip.String()
	}
	p, err := ip.Prefix(64)
	if err != nil {
		return host
	}
	return p.String()
}

func (l *strangerLimits) allow(remote string) bool {
	key := sourceOf(remote)
	l.mu.Lock()
	defer l.mu.Unlock()
	at := l.now()
	var lim *rate.Limiter
	if e, ok := l.held[key]; ok {
		l.order.MoveToBack(e)
		lim = e.Value.(*heldSource).lim
	} else {
		if l.order.Len() >= limitsSources {
			oldest := l.order.Front()
			l.order.Remove(oldest)
			delete(l.held, oldest.Value.(*heldSource).key)
		}
		lim = rate.NewLimiter(rate.Every(sourceEvery), sourceBurst)
		l.held[key] = l.order.PushBack(&heldSource{key: key, lim: lim})
	}
	// The source's own first: a source over its limit spends nothing of
	// the limit of all.
	if !lim.AllowN(at, 1) {
		return false
	}
	return l.all.AllowN(at, 1)
}

// boundAgents is the answer of EnrolMachines.
func boundAgents(bound []EnrolledAgent) *linkv1alpha1.EnrolMachinesResponse {
	out := &linkv1alpha1.EnrolMachinesResponse{}
	for _, b := range bound {
		out.Agents = append(out.Agents, &linkv1alpha1.EnrolledAgent{Binding: b.Binding, KeyFingerprint: b.KeyFingerprint, BoundBefore: b.BoundBefore})
	}
	return out
}
