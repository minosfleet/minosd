package link

import (
	"context"
	"errors"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/jointoken"
	"github.com/minosfleet/minosd/internal/link/clusterca"
	"github.com/minosfleet/minosd/internal/pki"
	"github.com/minosfleet/minosd/internal/store"
)

// Enrolment is how an agent gets its first certificate, and renewal how it
// gets the next.
//
// Enrolment is the one call a caller without a certificate can make. What
// lets it in is a join token: 256 random bits the owner got from the hub's
// API once and put into the cluster. The call decides nothing from what it
// is sent except whether the token counts and which public key to sign:
// the cluster is the token's, the binding is new and made here, and the
// certificate request must be, to the byte, the one the hub expects for
// that cluster (pki.CA.SignAgent). It also says which Kubernetes cluster
// it is in, and a record that had an agent of another refuses it: a guard
// against the wrong context, not against a caller who lies.
//
// One transaction does all of it or none: the token is spent, every other
// unused join token and every attach link of the cluster that was not
// fetched are revoked, the binding the cluster had
// is revoked (which ends its epoch and its session, in the
// database), the new binding is recorded pending, the certificate is
// signed, and the binding becomes active. The certificate leaves the hub
// only after that transaction is committed. A certificate that is lost on
// its way costs a new join token; it never leaves a token that can be used
// twice or a certificate of a binding the record does not hold.

// errOtherCluster: the agent that enrols is in another Kubernetes cluster
// than the one the record's agent was in.
var errOtherCluster = errors.New("link: the agent is in another Kubernetes cluster")

// errNotPending: the binding made a moment ago in the same transaction was
// not pending. Not reachable while the store keeps its rules.
var errNotPending = errors.New("link: the new binding was not pending")

// enrol spends the join token and returns a certificate, in DER, for the
// token's cluster under a new binding.
func (s *Server) enrol(ctx context.Context, token string, csr []byte, kubeCA []string, remote string) ([]byte, error) {
	// The slot is taken here, after the request's body was read and
	// decoded: a caller that opens the call and sends nothing holds a
	// connection until its deadline, and no slot.
	select {
	case s.enrolSlots <- struct{}{}:
		defer func() { <-s.enrolSlots }()
	default:
		return nil, s.refusedError(ctx, RefusedOverload, "", remote)
	}
	now := s.now().UTC()
	// A token that does not count is refused on a read. Only a token that
	// could be spent takes the store's one writer.
	err := s.store.Read(ctx, func(q store.Queries) error {
		_, err := jointoken.Usable(ctx, q, token, now)
		return err
	})
	var (
		cert    []byte
		id      pki.AgentIdentity
		tokenID string
		revoked []string
		links   []string
	)
	if err == nil {
		err = s.store.Write(ctx, func(q store.Queries) error {
			cert, id, tokenID, revoked, links = nil, pki.AgentIdentity{}, "", nil, nil
			t, err := jointoken.Spend(ctx, q, token, now)
			if err != nil {
				return err
			}
			// A record is of one Kubernetes cluster: its settings, its
			// history and its machines are that cluster's. An agent of
			// another is refused, and the write, the token's spending
			// with it, is undone.
			c, err := q.GetCluster(ctx, t.ClusterID)
			if err != nil {
				return err
			}
			if clusterca.Other(clusterca.Split(c.AgentKubeCa), kubeCA) {
				id = pki.AgentIdentity{ClusterID: t.ClusterID}
				return errOtherCluster
			}
			if len(kubeCA) > 0 {
				if _, err := q.SetClusterAgentKubeCA(ctx, t.ClusterID, clusterca.Join(kubeCA)); err != nil {
					return err
				}
			}
			// A join token that was issued and not used must not replace
			// this agent later: the cluster's other unused tokens end here.
			others, err := jointoken.RevokeOthers(ctx, q, t)
			if err != nil {
				return err
			}
			// Nor must an attach link that was not fetched yet: its fetch
			// would issue such a token.
			if links, err = jointoken.RevokeAttachLinks(ctx, q, t.ClusterID); err != nil {
				return err
			}
			next := pki.AgentIdentity{ClusterID: t.ClusterID, Binding: pki.NewBinding()}
			// Attaching again replaces the binding. Whether or not
			// there was one, the cluster has none that is not revoked
			// after this.
			if _, err := q.RevokeLinkBindings(ctx, t.ClusterID, store.Micros(now)); err != nil {
				return err
			}
			if err := q.InsertLinkBinding(ctx, string(next.Binding), t.ClusterID, store.Micros(now)); err != nil {
				return err
			}
			der, err := s.ca.SignAgent(csr, next)
			if err != nil {
				return err
			}
			if ok, err := q.ActivateLinkBinding(ctx, string(next.Binding)); err != nil {
				return err
			} else if !ok {
				return errNotPending
			}
			cert, id, tokenID, revoked = der, next, t.ID, others
			return nil
		})
	}
	switch {
	case err == nil:
	case errors.Is(err, jointoken.ErrRefused):
		return nil, s.refusedError(ctx, RefusedJoin, "", remote)
	case errors.Is(err, errOtherCluster):
		s.log.WarnContext(ctx, "link: an enrolment was refused: the agent is in another Kubernetes cluster than the one this record's agent was in; the join token is not spent", "cluster", id.ClusterID, "remote", remote)
		return nil, s.refusedError(ctx, RefusedOtherCluster, id.ClusterID, remote)
	case errors.Is(err, pki.ErrBadRequest):
		// The caller held a token that counts, so it may know that the
		// request was what the hub refused. The token is not spent.
		s.refused(RefusedRequest)
		s.log.InfoContext(ctx, "link: an enrolment was refused: the certificate request is not the one expected for the token's cluster", "reason", string(RefusedRequest), "remote", remote)
		cerr := connect.NewError(connect.CodeInvalidArgument, errors.New("certificate request refused"))
		cerr.Meta().Set(RefusedHeader, string(RefusedRequest))
		return nil, cerr
	default:
		s.refused(RefusedUnavailable)
		s.log.ErrorContext(ctx, "link: an enrolment failed", "reason", string(RefusedUnavailable), "remote", remote, "error", err.Error())
		cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedUnavailable)))
		cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
		return nil, cerr
	}
	// The binding and the id of the join token are not secrets; the token's
	// value and the certificate request are not logged.
	s.log.InfoContext(ctx, "link: an agent enrolled; the binding its cluster had before, its other unused join tokens and its unfetched attach links are revoked",
		"cluster", id.ClusterID, "binding", string(id.Binding), "joinToken", tokenID, "revokedJoinTokens", len(revoked), "revokedAttachLinks", len(links), "remote", remote)
	s.enrolled(id.ClusterID, tokenID, revoked)
	return cert, nil
}

// renew returns a new certificate for the identity that the certificate
// check verified for this request: the same cluster and the same binding.
// The request chooses the key and nothing else.
func (s *Server) renew(ctx context.Context, id pki.AgentIdentity, csr []byte, remote string) ([]byte, error) {
	cert, err := s.ca.SignAgent(csr, id)
	switch {
	case err == nil:
	case errors.Is(err, pki.ErrBadRequest):
		s.refused(RefusedRequest)
		s.log.InfoContext(ctx, "link: a renewal was refused: the certificate request is not the one expected for the caller's cluster", "reason", string(RefusedRequest), "cluster", id.ClusterID, "remote", remote)
		cerr := connect.NewError(connect.CodeInvalidArgument, errors.New("certificate request refused"))
		cerr.Meta().Set(RefusedHeader, string(RefusedRequest))
		return nil, cerr
	default:
		s.refused(RefusedUnavailable)
		s.log.ErrorContext(ctx, "link: a renewal failed", "reason", string(RefusedUnavailable), "cluster", id.ClusterID, "remote", remote, "error", err.Error())
		cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedUnavailable)))
		cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
		return nil, cerr
	}
	s.log.InfoContext(ctx, "link: an agent's certificate was renewed", "cluster", id.ClusterID, "binding", string(id.Binding), "remote", remote)
	return cert, nil
}
