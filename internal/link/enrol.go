package link

import (
	"context"
	"crypto/x509"
	"encoding/pem"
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
// A cluster whose agents Talos runs, each with a binding of its own, is
// refused: an enrolment by token revokes the binding the cluster had, and
// would cut them all off. Its agents are bound by EnrolMachines
// (enrolmachines.go), and no join token is in that cluster.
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
			// A cluster whose agents Talos runs is never enrolled by a join
			// token: the revocation below would cut every one of them off.
			// The write is undone, the token's spending with it.
			bindings, err := q.ListLinkBindings(ctx, t.ClusterID)
			if err != nil {
				return err
			}
			if formOf(bindings) == store.LinkFormTalosContainer {
				id = pki.AgentIdentity{ClusterID: t.ClusterID}
				return errForm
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
	case errors.Is(err, errForm):
		// Answered with the word today's agents know: the token does not
		// count here. The owner reads why in the log.
		s.log.WarnContext(ctx, "link: an enrolment by join token was refused: the cluster's agents are run by Talos, each with a binding of its own, and an enrolment by token would revoke them all; the join token is not spent", "cluster", id.ClusterID, "remote", remote)
		return nil, s.refusedError(ctx, RefusedJoin, id.ClusterID, remote)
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
// The request chooses the key and nothing else. presented is the
// certificate that authenticated the request.
//
// A binding of today's form (deployment) is renewed as it always was: any
// key, at any renewal, and nothing is recorded. Its agents in the field
// make a new key at each try, so the rule below would revoke one whose
// answer was lost.
//
// A binding of an agent that Talos runs is renewed by the rule of its
// keys (renewPinned).
func (s *Server) renew(ctx context.Context, id pki.AgentIdentity, presented *x509.Certificate, csr []byte, remote string) ([]byte, error) {
	var form string
	err := s.store.Read(ctx, func(q store.Queries) error {
		b, err := q.GetLinkBinding(ctx, string(id.Binding))
		if err != nil {
			return err
		}
		form = b.Form
		return nil
	})
	switch {
	case err != nil:
		return nil, s.renewFailed(ctx, id, remote, err)
	case form == store.LinkFormDeployment:
		return s.renewAny(ctx, id, csr, remote)
	case form == store.LinkFormTalosContainer:
		return s.renewPinned(ctx, id, presented, csr, remote)
	default:
		// A form this hub does not know: nothing is signed.
		return nil, s.renewFailed(ctx, id, remote, errors.New("link: the binding is of a form this hub does not know"))
	}
}

// renewAny is the renewal of today's form, unchanged: the request's key is
// signed for the caller's identity.
func (s *Server) renewAny(ctx context.Context, id pki.AgentIdentity, csr []byte, remote string) ([]byte, error) {
	cert, err := s.ca.SignAgent(csr, id)
	switch {
	case err == nil:
	case errors.Is(err, pki.ErrBadRequest):
		return nil, s.renewBadRequest(ctx, id, remote)
	default:
		return nil, s.renewFailed(ctx, id, remote, err)
	}
	s.log.InfoContext(ctx, "link: an agent's certificate was renewed", "cluster", id.ClusterID, "binding", string(id.Binding), "remote", remote)
	return cert, nil
}

// What renewPinned came to, for its log line and its tests.
type renewal string

const (
	// renewalSigned: case 1, under the current key for a new one.
	renewalSigned renewal = "signed"
	// renewalAnsweredAgain: case 2, under the previous key for the key
	// signed last: its answer was lost, and the certificate kept is the
	// answer again. Nothing changes.
	renewalAnsweredAgain renewal = "answeredAgain"
	// renewalRestored: case 4, under a key the record does not hold, with
	// a certificate of the hub's own CA for the binding that is newer than
	// the record's: the hub was restored from an older copy of its store.
	// The presented key is taken as the current one, and the request
	// signed as in case 1.
	renewalRestored renewal = "restored"
	// renewalCopied: case 3, under the previous key for any other key, or
	// under a key that is neither (and not newer): two processes hold the
	// agent's identity. The binding is revoked.
	renewalCopied renewal = "copied"
)

// errNoKeyRecorded: an active binding of an agent that Talos runs without
// its key in the record. The database refuses that state; nothing is
// signed if it is ever read.
var errNoKeyRecorded = errors.New("link: the binding's key is not recorded")

// errRenewalRaced: the record's key changed between the read and the write
// of one Write. The store's one writer makes it unreachable.
var errRenewalRaced = errors.New("link: the binding's key changed within the renewal")

// errKeyAgain: a renewal under the current key that asks for a key the
// binding had, the current or the previous. A next key is always new.
var errKeyAgain = errors.New("link: the renewal asks for a key the binding already had")

// errClockBehind: the certificate just signed begins before the one the
// record keeps: the hub's clock was set back since. Nothing is signed into
// the record (it never goes back) and the renewal is answered "unavailable",
// for the agent to ask again once the clock is right.
var errClockBehind = errors.New("link: the hub's clock is behind the certificate it last issued for the binding")

// renewPinned renews a binding by the rule of its keys. The binding holds
// its current key K and, from its first renewal on, its previous key P,
// with the last certificate issued. The request asks for a key N; the
// certificate that authenticated it is under a key C:
//
//  1. C = K: N is signed, P := K, K := N, and the certificate is recorded.
//  2. C = P and N = K: the answer to case 1 was lost; the certificate
//     recorded is the answer again, and nothing changes.
//  3. C = P and N is any other key, or C is neither K nor P (and not case
//     4): two processes hold the agent's identity (a copied directory).
//     The binding is revoked, recorded with the reason, and the caller is
//     answered "revoked". An ordinary call under a key that is neither is
//     refused and revokes nothing (replacedKey); a renewal under it is let
//     through to this judgement. The agent alone never presents such a
//     key: it makes a next key only once the answer for the one before
//     is kept, and sends the same request until it is.
//  4. C is neither, and its certificate (of this CA, for this binding:
//     the check of the request said so) began after the recorded one: the
//     hub's store was restored from an older copy. C is taken as K and
//     the request goes on as in case 1: P := C, K := N.
//
// The decision and its write are one Write: two renewals of one binding at
// once are decided one after the other, so one of them may sign and the
// other is decided on what the first wrote. No two certificates for two
// different keys come out of one state of the record.
func (s *Server) renewPinned(ctx context.Context, id pki.AgentIdentity, presented *x509.Certificate, csr []byte, remote string) ([]byte, error) {
	if presented == nil {
		// Not reachable behind the certificate check; closed if it ever is.
		return nil, s.renewFailed(ctx, id, remote, errors.New("link: the renewal has no presented certificate"))
	}
	asked, err := pki.RequestKey(csr, id.ClusterID)
	if err != nil {
		return nil, s.renewBadRequest(ctx, id, remote)
	}
	n, err := pki.KeyFingerprint(asked)
	if err != nil {
		return nil, s.renewBadRequest(ctx, id, remote)
	}
	c, err := pki.KeyFingerprint(presented.PublicKey)
	if err != nil {
		return nil, s.renewFailed(ctx, id, remote, err)
	}
	now := s.now().UTC()
	var (
		cert    []byte
		outcome renewal
		state   string
		// announce tells, after the commit, what the record of a
		// revocation wrote.
		announce func()
	)
	err = s.store.Write(ctx, func(q store.Queries) error {
		cert, outcome, state, announce = nil, "", "", nil
		b, err := q.GetLinkBinding(ctx, string(id.Binding))
		if err != nil {
			return err
		}
		// Its cluster and its form are those the check of the request
		// read: the database refuses a change of either.
		if b.State != store.LinkBindingActive {
			// Revoked since the check of the request; a pending binding has
			// no certificate to present.
			state = b.State
			return nil
		}
		if !b.KeyFingerprint.Valid || !b.LastCert.Valid || !b.CertNotBefore.Valid {
			return errNoKeyRecorded
		}
		k := b.KeyFingerprint.String
		p, hasP := b.PrevKeyFingerprint.String, b.PrevKeyFingerprint.Valid
		switch {
		case c == k:
			if n == k || (hasP && n == p) {
				return errKeyAgain
			}
			der, issued, err := s.signFor(csr, id)
			if err != nil {
				return err
			}
			if issued.NotBefore < b.CertNotBefore.Int64 {
				return errClockBehind
			}
			if ok, err := q.RenewLinkBindingKey(ctx, string(id.Binding), k, issued); err != nil {
				return err
			} else if !ok {
				return errRenewalRaced
			}
			cert, outcome = der, renewalSigned
			return nil
		case hasP && c == p && n == k:
			der, err := s.lastCertificate(b, id)
			if err != nil {
				return err
			}
			cert, outcome = der, renewalAnsweredAgain
			return nil
		case c != k && (!hasP || c != p) && presented.NotBefore.Unix() > b.CertNotBefore.Int64:
			if n == c || n == k || (hasP && n == p) {
				return errKeyAgain
			}
			der, issued, err := s.signFor(csr, id)
			if err != nil {
				return err
			}
			if issued.NotBefore < b.CertNotBefore.Int64 {
				return errClockBehind
			}
			if ok, err := q.RestoreLinkBindingKey(ctx, string(id.Binding), k, c, issued); err != nil {
				return err
			} else if !ok {
				return errRenewalRaced
			}
			cert, outcome = der, renewalRestored
			return nil
		default:
			if ok, err := q.RevokeLinkBinding(ctx, id.ClusterID, string(id.Binding), store.Micros(now)); err != nil {
				return err
			} else if !ok {
				return errRenewalRaced
			}
			if s.agentRevoked != nil {
				a, err := s.agentRevoked(ctx, q, id.ClusterID, string(id.Binding), now)
				if err != nil {
					return err
				}
				announce = a
			}
			outcome = renewalCopied
			return nil
		}
	})
	switch {
	case err == nil:
	case errors.Is(err, pki.ErrBadRequest), errors.Is(err, errKeyAgain):
		return nil, s.renewBadRequest(ctx, id, remote)
	case errors.Is(err, errClockBehind):
		s.refused(RefusedUnavailable)
		s.log.ErrorContext(ctx, "link: a renewal was not signed: the hub's clock is behind the certificate it last issued for this agent, so it was set back; the agent asks again, and is renewed once the hub's clock is right", "reason", string(RefusedUnavailable), "cluster", id.ClusterID, "binding", string(id.Binding), "remote", remote)
		cerr := connect.NewError(connect.CodeUnavailable, errors.New("the hub's clock is behind"))
		cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
		return nil, cerr
	default:
		return nil, s.renewFailed(ctx, id, remote, err)
	}
	attrs := []any{"cluster", id.ClusterID, "binding", string(id.Binding), "remote", remote, "renewal", string(outcome)}
	switch {
	case state == store.LinkBindingRevoked:
		return nil, s.refusedError(ctx, RefusedRevoked, id.ClusterID, remote)
	case state != "":
		return nil, s.refusedError(ctx, RefusedUnknown, id.ClusterID, remote)
	case outcome == renewalCopied:
		if announce != nil {
			announce()
		}
		// No key and no fingerprint is in the line: the binding and the
		// reason are what the owner acts on.
		s.log.WarnContext(ctx, "link: a renewal came under a key the hub did not sign last for this agent, or asked again under the previous key for a key it did not sign: two processes hold the agent's identity, a copy of its directory; the agent's binding is revoked and the agent must be bound again", attrs...)
		return nil, s.refusedError(ctx, RefusedRevoked, id.ClusterID, remote)
	case outcome == renewalAnsweredAgain:
		s.log.InfoContext(ctx, "link: a renewal was asked again for the key signed last, whose answer was lost; the certificate issued then is the answer again", attrs...)
	case outcome == renewalRestored:
		s.log.WarnContext(ctx, "link: a renewal came with a certificate of this hub newer than its record: the store was restored from an older copy; the agent's key is taken as its current one and its renewal signed", attrs...)
	default:
		s.log.InfoContext(ctx, "link: an agent's certificate was renewed", attrs...)
	}
	return cert, nil
}

// signFor signs the request for the identity and returns the certificate in
// DER and as the store records it.
func (s *Server) signFor(csr []byte, id pki.AgentIdentity) ([]byte, store.IssuedCertificate, error) {
	der, err := s.ca.SignAgent(csr, id)
	if err != nil {
		return nil, store.IssuedCertificate{}, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, store.IssuedCertificate{}, errors.New("link: the certificate just signed does not parse")
	}
	fp, err := pki.KeyFingerprint(cert.PublicKey)
	if err != nil {
		return nil, store.IssuedCertificate{}, err
	}
	return der, store.IssuedCertificate{KeyFingerprint: fp, PEM: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		NotBefore: cert.NotBefore.Unix(), NotAfter: cert.NotAfter.Unix()}, nil
}

// lastCertificate is the certificate the record keeps for the binding, in
// DER, once it is read back as this CA's certificate for the identity,
// inside its dates, and for the current key. Anything else is an error, not an answer.
func (s *Server) lastCertificate(b store.LinkBinding, id pki.AgentIdentity) ([]byte, error) {
	block, rest := pem.Decode([]byte(b.LastCert.String))
	if block == nil || block.Type != "CERTIFICATE" || len(rest) != 0 {
		return nil, errors.New("link: the recorded certificate is not in its form")
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return nil, errors.New("link: the recorded certificate does not parse")
	}
	fp, err := pki.KeyFingerprint(cert.PublicKey)
	if err != nil || fp != b.KeyFingerprint.String || cert.NotBefore.Unix() != b.CertNotBefore.Int64 {
		return nil, errors.New("link: the recorded certificate is not of the recorded key")
	}
	if who, err := s.ca.Identify(cert); err != nil || who != id {
		return nil, errors.New("link: the recorded certificate is not a valid certificate of this CA for the binding")
	}
	return block.Bytes, nil
}

func (s *Server) renewBadRequest(ctx context.Context, id pki.AgentIdentity, remote string) error {
	s.refused(RefusedRequest)
	s.log.InfoContext(ctx, "link: a renewal was refused: the certificate request is not the one expected for the caller's cluster, or asks for a key the agent had", "reason", string(RefusedRequest), "cluster", id.ClusterID, "remote", remote)
	cerr := connect.NewError(connect.CodeInvalidArgument, errors.New("certificate request refused"))
	cerr.Meta().Set(RefusedHeader, string(RefusedRequest))
	return cerr
}

func (s *Server) renewFailed(ctx context.Context, id pki.AgentIdentity, remote string, err error) error {
	s.refused(RefusedUnavailable)
	s.log.ErrorContext(ctx, "link: a renewal failed", "reason", string(RefusedUnavailable), "cluster", id.ClusterID, "remote", remote, "error", err.Error())
	cerr := connect.NewError(connect.CodeUnavailable, errors.New(string(RefusedUnavailable)))
	cerr.Meta().Set(RefusedHeader, string(RefusedUnavailable))
	return cerr
}
