package auth

import (
	"context"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/audit"
	"github.com/minosfleet/minosd/internal/hub/events"
	"github.com/minosfleet/minosd/internal/store"
)

// BootstrapAdmin names the one person who is admin of everything without a
// role binding, as the hub's configuration has it. The zero value names
// nobody.
type BootstrapAdmin struct {
	Issuer  string
	Subject string
}

// Is reports whether a user of the store, by issuer and subject, is the
// bootstrap admin. It is the one rule: what grants the bootstrap admin
// their role and what keeps their user from being disabled cannot differ.
func (b BootstrapAdmin) Is(issuer, subject string) bool {
	return b.Subject != "" && issuer == b.Issuer && subject == b.Subject
}

// BootstrapAdmin is the bootstrap admin of this configuration.
func (c Config) BootstrapAdmin() BootstrapAdmin {
	return BootstrapAdmin{Issuer: c.Issuer, Subject: c.BootstrapAdminSubject}
}

// EnableBootstrapAdmin is the way back into a hub where nobody can manage
// access any more: when a bootstrap admin is configured and their user is
// disabled in the store, it enables that user. The change and its audit
// entry are one transaction; the user's event and the entry's are published
// after it was committed. Nothing happens when no bootstrap admin is
// configured, or their user does not exist (it is created at their next
// sign-in) or is enabled, so calling it at every start is safe.
//
// It returns whether it enabled the user. An error means the store could
// not tell or could not be changed: the hub then does not start, because it
// was configured with a way back that it could not open.
func (s *Service) EnableBootstrapAdmin(ctx context.Context, rec *audit.Recorder, p events.Publisher) (bool, error) {
	admin := s.cfg.BootstrapAdmin()
	if admin.Subject == "" {
		return false, nil
	}
	if rec == nil || p == nil {
		return false, errors.New("auth: enabling the bootstrap admin needs the audit log and the events")
	}
	var userID string
	var announce func()
	err := s.store.Write(ctx, func(q store.Queries) error {
		userID, announce = "", nil
		u, err := q.GetUserByIdentity(ctx, admin.Issuer, admin.Subject)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		if !u.Disabled {
			return nil
		}
		u.Disabled, u.Etag = false, randomHex(12)
		found, err := q.UpdateUser(ctx, u)
		if err != nil {
			return err
		}
		if !found {
			return fmt.Errorf("the user %s was read and is gone in the same transaction", u.ID)
		}
		announce, err = rec.Within(ctx, q, audit.Entry{
			ActorKind: audit.ActorSystem, Action: "enableBootstrapAdmin", ResourceType: "users", ResourceID: u.ID,
			Outcome: audit.OutcomeSuccess, Status: 200,
			Reason: "the configured bootstrap admin was disabled; the hub enabled the user at start",
		})
		if err != nil {
			return err
		}
		userID = u.ID
		return nil
	})
	if err != nil {
		return false, fmt.Errorf("auth: enabling the bootstrap admin: %w", err)
	}
	if userID == "" {
		return false, nil
	}
	announce()
	p.Publish(server.ResourceKindUser, userID, server.Updated, "")
	// The subject is not a secret: it is in the hub's configuration and in
	// its flags. The user id names the row in the store.
	s.log.WarnContext(ctx, "the user of the configured bootstrap admin was disabled in the store, and the hub enabled it at start; its unexpired tokens work again; to end that person's access, remove the bootstrap admin from the hub's configuration",
		"user", userID, "issuer", admin.Issuer, "subject", admin.Subject)
	return true, nil
}
