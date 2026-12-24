package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	linkv1alpha1 "github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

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
