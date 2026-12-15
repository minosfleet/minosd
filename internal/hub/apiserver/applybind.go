package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// boundReads binds a request of the whole form to the config import the
// caller looked at: each machine the request was judged on (shown, by
// address) to the agent's keyed digest of that import's read of it. why is
// the refusal's detail when the import cannot bind the request: of another
// cluster or none, not ready or its values dropped, or without a read with
// its digest of a machine of the request. The hub only carries the
// digests: it cannot make or check one, the key stays in the cluster.
func (s *Server) boundReads(ctx context.Context, q store.Queries, c store.Cluster, importID string, whole bool, shown map[string]string) (bound map[string]string, conflict server.ApplyConflict, why string, err error) {
	conflict = server.ApplyConflictImportNotUsable
	if !whole {
		return nil, conflict, "the intent is of the patches form: a config import binds only a request of the whole form; leave configImportId out", nil
	}
	checks, err := checksReads(ctx, q, c)
	if err != nil {
		return nil, conflict, "", err
	}
	if !checks {
		return nil, server.ApplyConflictAgentCannotCheckReads, "the cluster's agent has not said in its session that it checks a machine against its read before it changes it (it says so at each start of a session): update the agent, or leave configImportId out", nil
	}
	clusterID := c.ID
	row, found, notReady, err := s.readyImport(ctx, q, clusterID, importID)
	switch {
	case err != nil:
		return nil, conflict, "", err
	case !found:
		return nil, conflict, "the cluster has no such config import", nil
	case notReady != nil:
		return nil, conflict, "the config import is not ready, or its values were dropped: import again", nil
	}
	var reading intent.ImportReading
	if err := json.Unmarshal([]byte(row.Reading.String), &reading); err != nil {
		return nil, conflict, "", fmt.Errorf("config import %s: reading: %w", row.ID, err)
	}
	reads := make(map[string]string, len(reading.Machines))
	for _, m := range reading.Machines {
		if m.Addr != "" && core.ReadDigestForm.MatchString(m.Read) {
			reads[m.Addr] = m.Read
		}
	}
	bound = make(map[string]string, len(shown))
	for addr := range shown {
		r, ok := reads[addr]
		if !ok {
			return nil, conflict, "the config import did not read every machine of the request with its digest (a machine not reached, or an agent before the digest): import again, or choose the machines it read", nil
		}
		bound[addr] = r
	}
	return bound, conflict, "", nil
}

// checksReads says whether the cluster's session is one whose Hello said
// the agent checks a machine against its read.
func checksReads(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentApplyReadsEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentApplyReadsEpoch, nil
}

// boundOf is what a request's machines are bound to by its config import:
// each machine's address to the digest of its read; nil for none.
func boundOf(r store.ApplyRequest) (map[string]string, error) {
	if !r.BoundReads.Valid {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(r.BoundReads.String), &m); err != nil {
		return nil, fmt.Errorf("apply request %s: bound reads: %w", r.ID, err)
	}
	return m, nil
}

// withBound writes a request's binding to its config import into its row.
func withBound(row *store.ApplyRequest, importID string, bound map[string]string) error {
	b, err := json.Marshal(bound)
	if err != nil {
		return err
	}
	row.ConfigImportID = sql.NullString{String: importID, Valid: true}
	row.BoundReads = sql.NullString{String: string(b), Valid: true}
	return nil
}
