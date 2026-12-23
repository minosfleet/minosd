// Package jointoken is the one place where a join token is spent: the rule
// for which token still counts, and what spending one does to the hub's
// record of its cluster. The public API's server and the agent link both
// call it, so that there is one rule and not two.
//
// A join token's value is a secret. Nothing here returns it, logs it or
// puts it into an error.
package jointoken

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// ErrRefused is returned for a join token that is unknown, used, expired or
// revoked, whose cluster is gone, or that an attach link issued and whose
// cluster has an agent (AgentBound). They are not told apart, so that the
// answer says nothing about a token the caller does not hold.
var ErrRefused = errors.New("join token refused")

// usable returns the record of a join token that could be spent now, with
// the record of its cluster.
func usable(ctx context.Context, q store.Queries, secret string, now time.Time) (store.JoinToken, store.Cluster, error) {
	// Anything that does not have the form of a join token is refused
	// before the store is asked.
	if !auth.WellFormed(secret, auth.JoinTokenPrefix) {
		return store.JoinToken{}, store.Cluster{}, ErrRefused
	}
	t, err := q.GetJoinTokenByHash(ctx, auth.HashSecret(secret))
	if errors.Is(err, store.ErrNotFound) {
		return store.JoinToken{}, store.Cluster{}, ErrRefused
	}
	if err != nil {
		return store.JoinToken{}, store.Cluster{}, err
	}
	if t.State != string(server.Active) || !now.Before(store.Time(t.ExpiresAt)) {
		return store.JoinToken{}, store.Cluster{}, ErrRefused
	}
	// Deleting a cluster deletes its join tokens in the same transaction; a
	// token whose cluster is not there is refused here as well. Neither
	// check relies on the other.
	c, err := q.GetCluster(ctx, t.ClusterID)
	if errors.Is(err, store.ErrNotFound) {
		return store.JoinToken{}, store.Cluster{}, ErrRefused
	}
	if err != nil {
		return store.JoinToken{}, store.Cluster{}, err
	}
	// A token an attach link issued never replaces an agent that is there:
	// the link was fetched while there was none, and that agent may have come
	// back since with the identity it kept. A token an operator issued by
	// hand is their word, and is not held to it.
	if issued, err := byAttachLink(ctx, q, t); err != nil {
		return store.JoinToken{}, store.Cluster{}, err
	} else if issued {
		if bound, err := AgentBound(ctx, q, t.ClusterID); err != nil {
			return store.JoinToken{}, store.Cluster{}, err
		} else if bound {
			return store.JoinToken{}, store.Cluster{}, ErrRefused
		}
	}
	return t, c, nil
}

// byAttachLink says whether the fetch of an attach link issued the token.
func byAttachLink(ctx context.Context, q store.Queries, t store.JoinToken) (bool, error) {
	links, err := q.ListAttachLinks(ctx, t.ClusterID)
	if err != nil {
		return false, err
	}
	for _, l := range links {
		if l.JoinTokenID.Valid && l.JoinTokenID.String == t.ID {
			return true, nil
		}
	}
	return false, nil
}

// AgentBound says whether an attach link would replace an agent that is
// there: the cluster has a binding that is not revoked, and its agent did not
// say goodbye. A goodbye (Leave of internal/link) is said by the agent itself
// while its Deployment is deleted, and leaves its binding as it was. When
// that agent comes back, its Hello records the cluster connected: a link is
// neither made, claimed nor fetched then, and the token of a fetched one is
// refused.
func AgentBound(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	b, err := q.GetCurrentLinkBinding(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil || b.State == store.LinkBindingRevoked {
		return false, err
	}
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return false, err
	}
	return c.AttachmentState != string(server.AttachmentStateDetached), nil
}

// Usable reports whether the join token could be spent now, and for which
// cluster. It writes nothing, and is no promise: Spend decides again.
func Usable(ctx context.Context, q store.Queries, secret string, now time.Time) (clusterID string, err error) {
	t, _, err := usable(ctx, q, secret, now)
	return t.ClusterID, err
}

// RevokeOthers revokes (deletes) every join token of the spent token's
// cluster that is still unused, and returns their ids. An enrolment calls it in the
// transaction that spends: a token that was issued and left lying must not
// be able to replace the agent that just enrolled.
func RevokeOthers(ctx context.Context, q store.Queries, spent store.JoinToken) ([]string, error) {
	all, err := q.ListJoinTokens(ctx, spent.ClusterID)
	if err != nil {
		return nil, err
	}
	var revoked []string
	for _, t := range all {
		if t.ID == spent.ID || t.State != string(server.Active) {
			continue
		}
		if _, err := q.DeleteJoinToken(ctx, t.ID); err != nil {
			return nil, err
		}
		revoked = append(revoked, t.ID)
	}
	return revoked, nil
}

// RevokeAttachLinks revokes (deletes) every attach link of the cluster that
// was not fetched yet, expired or not, and returns their ids. An enrolment calls it
// in the transaction that binds an agent: a fetch of such a link would issue
// a join token whose enrolment replaces that agent. Creating a link calls
// it too, so that a cluster has at most one link that can be fetched.
func RevokeAttachLinks(ctx context.Context, q store.Queries, clusterID string) ([]string, error) {
	all, err := q.ListAttachLinks(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	var revoked []string
	for _, l := range all {
		if l.State != string(server.AttachLinkActive) {
			continue
		}
		if _, err := q.DeleteAttachLink(ctx, l.ID); err != nil {
			return nil, err
		}
		revoked = append(revoked, l.ID)
	}
	return revoked, nil
}

// Spend spends a join token once and marks its cluster attached. It returns
// the token's record, without anything of its value but the hash the store
// keeps. It must run in a store.Write: when the transaction is rolled back,
// the token is not spent.
func Spend(ctx context.Context, q store.Queries, secret string, now time.Time) (store.JoinToken, error) {
	t, c, err := usable(ctx, q, secret, now)
	if err != nil {
		return store.JoinToken{}, err
	}
	if used, err := q.UseJoinToken(ctx, t.ID, store.Micros(now)); err != nil {
		return store.JoinToken{}, err
	} else if !used {
		return store.JoinToken{}, ErrRefused
	}
	c.AttachmentState = string(server.AttachmentStateConnected)
	if !c.AttachedAt.Valid {
		c.AttachedAt = sql.NullInt64{Int64: store.Micros(now), Valid: true}
	}
	if _, err := q.UpdateClusterAttachment(ctx, c); err != nil {
		return store.JoinToken{}, err
	}
	obs, err := q.GetClusterObserved(ctx, c.ID)
	if err != nil && !errors.Is(err, store.ErrNotFound) {
		return store.JoinToken{}, err
	}
	obs.ClusterID, obs.LastSeenAt = c.ID, sql.NullInt64{Int64: store.Micros(now), Valid: true}
	if err := q.UpsertClusterObserved(ctx, obs); err != nil {
		return store.JoinToken{}, err
	}
	// A new agent's failures begin anew.
	if err := q.DeleteClusterReadFailure(ctx, c.ID); err != nil {
		return store.JoinToken{}, err
	}
	return t, nil
}
