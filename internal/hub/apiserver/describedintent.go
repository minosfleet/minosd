package apiserver

import (
	"context"
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// describedCluster is what every write of a described cluster's intent
// is answered: only its description writes it.
const describedCluster = "the cluster has a description: its intent is written by the description only. Push the description, or delete it to write the intent here"

// described says whether a cluster has a description, so that its intent
// is written by the description only.
func described(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	_, found, err := getDescription(ctx, q, clusterID)
	return found, err
}

// wholeIntentHeld is the answer to a description saved over an intent of
// the whole or the settings form, which a description does not replace.
const wholeIntentHeld = "the cluster's intent was saved from a config import (the whole or the settings form); a description renders the patches form and does not replace it: delete the intent first"

// saveDescribed replaces the cluster's intent with the rendering of its
// description, in the caller's transaction: every earlier layer goes,
// each rendered layer is written, and the intent gets its next version,
// in the patches form with no text of its own. prev is the intent it
// replaces, or nil; one of the whole form is refused before this.
func (s *Server) saveDescribed(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, d *describe.Description, prev *store.ClusterIntent) (store.ClusterIntent, error) {
	if heldForm(prev) {
		return store.ClusterIntent{}, errWholeHeld
	}
	rendered, ps := d.IntentLayers()
	if ps != nil {
		// The upload's check refused it before.
		return store.ClusterIntent{}, fmt.Errorf("apiserver: a kept description does not render: %v", ps)
	}
	cur, err := q.ListIntentLayers(ctx, clusterID)
	if err != nil {
		return store.ClusterIntent{}, err
	}
	for _, l := range cur {
		if _, err := q.DeleteIntentLayer(ctx, clusterID, l.ID); err != nil {
			return store.ClusterIntent{}, err
		}
		ev.Publish(server.ResourceKindIntentLayer, l.ID, server.Deleted, clusterID)
	}
	kind, id := savedBy(ctx)
	for _, r := range rendered {
		t, err := intent.DescribedTarget(r)
		if err != nil {
			return store.ClusterIntent{}, err
		}
		read, bad := intent.ReadTarget(t)
		if bad != "" {
			return store.ClusterIntent{}, fmt.Errorf("apiserver: a rendered layer's target: %s", bad)
		}
		l := store.IntentLayer{ID: newID(layerPrefix), ClusterID: clusterID, Target: read.JSON, Patches: r.Text, Position: int64(r.Position),
			SavedByKind: kind, SavedByID: id, SavedAt: store.Micros(s.now()), Etag: newETag()}
		if err := q.PutIntentLayer(ctx, l); err != nil {
			return store.ClusterIntent{}, err
		}
		ev.Publish(server.ResourceKindIntentLayer, l.ID, server.Created, clusterID)
	}
	next, err := s.saveIntentWith(ctx, q, clusterID, "", "", string(server.IntentFormPatches), prev)
	if err != nil {
		return store.ClusterIntent{}, err
	}
	action := server.Created
	if prev != nil {
		action = server.Updated
	}
	ev.Publish(server.ResourceKindClusterIntent, next.ID, action, clusterID)
	return next, nil
}

// renderingKept says whether the cluster's layers are the rendering of d
// as this hub renders it: each rendered layer's target, text and position
// once, and no other layer. A description kept by an earlier hub may have
// been rendered without what this one renders (a machine's role), and is
// rendered again on the next push of the same files.
func renderingKept(ctx context.Context, q store.Queries, clusterID string, d *describe.Description) (bool, error) {
	rendered, ps := d.IntentLayers()
	if ps != nil {
		return false, fmt.Errorf("apiserver: a kept description does not render: %v", ps)
	}
	cur, err := q.ListIntentLayers(ctx, clusterID)
	if err != nil {
		return false, err
	}
	if len(cur) != len(rendered) {
		return false, nil
	}
	key := func(target, text string, position int64) string {
		return fmt.Sprintf("%d\x00%s\x00%s", position, target, text)
	}
	want := map[string]int{}
	for _, r := range rendered {
		t, err := intent.DescribedTarget(r)
		if err != nil {
			return false, err
		}
		read, bad := intent.ReadTarget(t)
		if bad != "" {
			return false, fmt.Errorf("apiserver: a rendered layer's target: %s", bad)
		}
		want[key(read.JSON, r.Text, int64(r.Position))]++
	}
	for _, l := range cur {
		k := key(l.Target, l.Patches, l.Position)
		if want[k] == 0 {
			return false, nil
		}
		want[k]--
	}
	return true, nil
}

// checkDescription is the upload's check, then the rendering's: what it
// gives no problems for, the hub keeps and renders.
func checkDescription(ctx context.Context, u describe.Upload) (*describe.Description, describe.Problems, error) {
	d, ps, err := describe.CheckUpload(ctx, u)
	if err != nil || ps != nil {
		return nil, ps, err
	}
	if ps := intent.RenderProblems(d); ps != nil {
		for i := range ps {
			ps[i].Where = u.File + ": " + ps[i].Where
		}
		return nil, ps, nil
	}
	return d, nil, nil
}

// describedIntentPrev is the intent a description's rendering replaces
// (nil for none), and whether it may not: one of the whole form.
func describedIntentPrev(ctx context.Context, q store.Queries, clusterID string) (*store.ClusterIntent, bool, error) {
	cur, found, err := getIntent(ctx, q, clusterID)
	if err != nil || !found {
		return nil, false, err
	}
	return &cur, heldForm(&cur), nil
}

// describedProblemType names the problem of a write of a described
// cluster's intent, so that a client tells it from another 409 of the
// same operation without reading the detail.
const describedProblemType = "https://minosd.io/problems/described-cluster"

func describedProblem() server.Problem {
	p := problem(409, describedCluster)
	p.Type = ptr(describedProblemType)
	return p
}

func describedConfigImportProblem() server.ConfigImportProblem {
	p := configImportProblem(describedCluster, server.ConfigImportConflictDescribedCluster)
	p.Type = ptr(describedProblemType)
	return p
}

// wholeIntentType names the problem of a description saved over an intent
// of the whole form, so that a client tells it from another 409.
const wholeIntentType = "https://minosd.io/problems/whole-intent"

// wholeIntentProblem is the answer to a description saved over an intent
// of the whole form.
func wholeIntentProblem() server.Problem {
	p := problem(409, wholeIntentHeld)
	p.Type = ptr(wholeIntentType)
	return p
}
