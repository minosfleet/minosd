package apiserver

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// clusterNamesFor reads the names of the clusters by id when a list has a
// search q to match them against; nil otherwise, so that a list without one
// reads nothing more.
func clusterNamesFor(ctx context.Context, q store.Queries, search *string) (map[string]string, error) {
	if search == nil || strings.TrimSpace(*search) == "" {
		return nil, nil
	}
	rows, err := q.ListClusters(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string]string, len(rows))
	for _, c := range rows {
		names[c.ID] = c.Name
	}
	return names, nil
}

// personNamesFor reads, by user id, the names a person is shown by (display
// name and e-mail address) when a list has a search q to match them
// against; nil otherwise.
func personNamesFor(ctx context.Context, q store.Queries, search *string) (map[string][]string, error) {
	if search == nil || strings.TrimSpace(*search) == "" {
		return nil, nil
	}
	rows, err := q.ListUsers(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[string][]string, len(rows))
	for _, u := range rows {
		for _, v := range []sql.NullString{u.DisplayName, u.Email} {
			if v.Valid {
				names[u.ID] = append(names[u.ID], v.String)
			}
		}
	}
	return names, nil
}

// userNames is how a person reads who did something (the contract's
// Actor.name): a user's e-mail address from their last sign-in, else their
// display name, read from the hub's record of the user. It is given on the
// objects whose readers need it (an intent's savedBy, an apply request's
// requestedBy and canceledBy, an audit event's actor) and is never stored
// with them: a user whose
// record changed is read anew, one the hub no longer has gets none. Keyed
// by user id; nil when the user has no name or no record.
type userNames map[string]*string

// read looks up the user behind a, once per id.
func (n userNames) read(ctx context.Context, q store.Queries, a *server.Actor) error {
	if a == nil || a.Kind != server.ActorKindUser || a.Id == nil {
		return nil
	}
	if _, ok := n[*a.Id]; ok {
		return nil
	}
	u, err := q.GetUser(ctx, *a.Id)
	var name *string
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return err
	case u.Email.Valid && u.Email.String != "":
		name = ptr(u.Email.String)
	case u.DisplayName.Valid && u.DisplayName.String != "":
		name = ptr(u.DisplayName.String)
	}
	n[*a.Id] = name
	return nil
}

// fill sets the name of a user actor that read has looked up.
func (n userNames) fill(a *server.Actor) {
	if a == nil || a.Kind != server.ActorKindUser || a.Id == nil {
		return
	}
	a.Name = n[*a.Id]
}

// nameActors looks up and sets the names of the actors in one go.
func nameActors(ctx context.Context, q store.Queries, as ...*server.Actor) error {
	n := userNames{}
	for _, a := range as {
		if err := n.read(ctx, q, a); err != nil {
			return err
		}
		n.fill(a)
	}
	return nil
}

// nameRequest sets the names of a request's actors.
func nameRequest(ctx context.Context, q store.Queries, v *server.ApplyRequest) error {
	return nameActors(ctx, q, &v.RequestedBy, v.CanceledBy)
}
