package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// changesBatch is how many changes of a cluster are read from the store at a
// time. A cluster keeps MaxChangesKept of them, so a list of the fleet's
// never holds them all: it walks each cluster's in its order, a batch at a
// time, and keeps the page. Changes of one time are read together, all of
// them: at most what one snapshot reported.
const changesBatch = 100

// eachChange calls fn with the changes of a cluster in the order of from,
// until past says that the time of the next one is past what is wanted; nil
// wants all.
func eachChange(ctx context.Context, q store.Queries, clusterID string, from store.ChangeQuery, past func(at int64) bool, fn func(server.Change)) error {
	for {
		rows, err := q.ListClusterChanges(ctx, clusterID, from)
		if err != nil {
			return err
		}
		for _, row := range rows {
			if past != nil && past(row.ObservedAt) {
				return nil
			}
			var c server.Change
			if err := json.Unmarshal([]byte(row.Doc), &c); err != nil {
				return fmt.Errorf("change %s: %w", row.ID, err)
			}
			fn(c)
			from.AfterTime, from.AfterID = row.ObservedAt, row.ID
		}
		if len(rows) < from.Limit {
			return nil
		}
	}
}

// changeTop keeps, of the changes it is given, the page of a list request
// and the one after it, by which paginate knows that there is a next page.
type changeTop struct {
	spec  sortSpec[server.Change]
	after *cursor
	keep  int
	items []server.Change
	// from is where the walk of each cluster starts. The store keeps the
	// time to the microsecond and the cursor holds it whole, so the walk
	// starts at the cursor's microsecond and add drops what is before it.
	from store.ChangeQuery
}

func newChangeTop(spec sortSpec[server.Change], sig string, after *string, size *int32) (*changeTop, error) {
	t := &changeTop{spec: spec, keep: defaultPageSize + 1, from: store.ChangesFromStart(spec.desc, changesBatch)}
	if size != nil {
		t.keep = int(*size) + 1
	}
	if spec.key == nil {
		return t, nil // paginate refuses the sort
	}
	if after != nil {
		c, err := readCursor(*after, sig)
		if err != nil {
			return nil, err
		}
		at, err := time.Parse(timeKeyLayout, c.Key)
		if err != nil {
			return nil, errBadCursor
		}
		t.after, t.from.AfterTime = &c, store.Micros(at)
	}
	return t, nil
}

func (t *changeTop) add(c server.Change) {
	key := t.spec.key(c)
	if t.after != nil && !t.spec.less(t.after.Key, t.after.ID, key, c.Id) {
		return
	}
	at, _ := slices.BinarySearchFunc(t.items, c, func(e, _ server.Change) int {
		if t.spec.less(t.spec.key(e), e.Id, key, c.Id) {
			return -1
		}
		return 1
	})
	if at < t.keep {
		t.items = slices.Insert(t.items, at, c)
		t.items = t.items[:min(len(t.items), t.keep)]
	}
}

// past says whether a change observed at a time, and so every later one of
// the walk, comes after all that is kept.
func (t *changeTop) past(at int64) bool {
	if len(t.items) < t.keep {
		return false
	}
	last := store.Micros(t.items[t.keep-1].ObservedAt)
	if t.spec.desc {
		return at < last
	}
	return at > last
}
