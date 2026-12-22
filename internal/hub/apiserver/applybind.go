package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	linkv1alpha1 "github.com/minosfleet/minosd/internal/link/linkv1alpha1"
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
		return nil, conflict, "the intent is not of the whole form: a config import binds only a request of the whole form; leave configImportId out", nil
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

// previewedForm is the form previewed must have: only beside
// configImportId, each machine once. Empty when it has it.
func previewedForm(body server.CreateApplyRequestJSONRequestBody) string {
	if body.Previewed == nil {
		return ""
	}
	if body.ConfigImportId == nil {
		return "previewed names previews of a config import: give configImportId with it, or leave previewed out"
	}
	seen := map[string]bool{}
	for _, p := range *body.Previewed {
		if seen[p.MachineId] {
			return "previewed names machine " + p.MachineId + " twice: name each machine once"
		}
		seen[p.MachineId] = true
	}
	return ""
}

// previewedHeld holds each machine the caller previewed to that preview:
// what a preview gives as its previewDigest must be what the machine's
// comparison and the intent give now (shown is the request's differences
// by address, as wholeChanging made them for the machines of ids). why is
// the refusal's detail, empty when every preview holds.
func previewedHeld(cur intentSet, importID string, machines []server.Machine, ids []string, shown map[string]string, previewed []server.ApplyPreviewed) string {
	byID := make(map[string]server.Machine, len(machines))
	for _, m := range machines {
		byID[m.Id] = m
	}
	for _, p := range previewed {
		m, ok := byID[p.MachineId]
		if !ok || ids != nil && !slices.Contains(ids, p.MachineId) {
			return "machine " + p.MachineId + " of previewed is not a machine of the request: leave it out of previewed"
		}
		addr, ok := addressOf(cur.ClusterID, m)
		if !ok || shown[addr] == "" || previewDigest(importID, cur.Version, cur.digest, shown[addr]) != p.PreviewDigest {
			return "machine " + p.MachineId + " is now compared otherwise than its preview was given on (its configuration, the layers that reach it, or the intent's version changed): look at its preview again"
		}
	}
	return ""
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

// comparedValues is what a request binds its machines to besides their
// differences: per address, the agent's digest of the values the machine's
// comparison with this version saw. A machine without a comparison of the
// version, or one of an agent that sent no digest, has no entry: the agent
// then holds it to what it read when it planned the request. ids are the
// machines of the request, nil for every one.
func comparedValues(ctx context.Context, q store.Queries, cur intentSet, machines []server.Machine, ids []string) (sql.NullString, error) {
	rows, err := q.ListIntentReports(ctx, cur.ClusterID)
	if err != nil {
		return sql.NullString{}, err
	}
	of := map[string]string{}
	for _, r := range rows {
		if r.IntentVersion == cur.Version && r.IntentDigest == cur.digest && r.ValuesDigest != "" {
			of[r.MachineID] = r.ValuesDigest
		}
	}
	values := map[string]string{}
	for _, m := range machines {
		if ids != nil && !slices.Contains(ids, m.Id) || of[m.Id] == "" {
			continue
		}
		if addr, ok := addressOf(cur.ClusterID, m); ok {
			values[addr] = of[m.Id]
		}
	}
	if len(values) == 0 {
		return sql.NullString{}, nil
	}
	b, err := json.Marshal(values)
	return sql.NullString{String: string(b), Valid: true}, err
}

// valuesOf is what a request's machines are bound to by their values, in
// the order of the addresses; nil for none.
func valuesOf(r store.ApplyRequest) ([]*linkv1alpha1.MachineValues, error) {
	if !r.ShownValues.Valid {
		return nil, nil
	}
	var m map[string]string
	if err := json.Unmarshal([]byte(r.ShownValues.String), &m); err != nil {
		return nil, fmt.Errorf("apply request %s: the values it was judged on are not a map of digests", r.ID)
	}
	out := make([]*linkv1alpha1.MachineValues, 0, len(m))
	for _, addr := range slices.Sorted(maps.Keys(m)) {
		out = append(out, &linkv1alpha1.MachineValues{Machine: addr, Digest: m[addr]})
	}
	return out, nil
}
