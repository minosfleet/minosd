package apiserver

import (
	"context"
	"encoding/json"
	"errors"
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

// describedMembers are a description's machines as an intent's members
// (stored JSON): each by its name, its keys and its role, in the file's
// order.
func describedMembers(d *describe.Description) (string, error) {
	ms := make([]intent.SetMember, 0, len(d.Machines))
	for _, m := range d.Machines {
		t, err := intent.DescribedTarget(describe.IntentLayer{Match: m.Match, MachineRole: m.Role})
		if err != nil {
			return "", err
		}
		read, bad := intent.ReadTarget(t)
		if bad != "" {
			return "", fmt.Errorf("apiserver: machine %s's target: %s", m.Name, bad)
		}
		ms = append(ms, intent.SetMember{ID: m.Name, Target: read.JSON})
	}
	b, err := json.Marshal(ms)
	return string(b), err
}

// saveDescribed replaces the cluster's intent with the rendering of its
// description, in the caller's transaction: every earlier layer goes,
// each rendered layer is written, and the intent gets its next version
// with no text of its own, over the description's contract and with its
// machines as members, covering those the agent matches them to. prev is
// the intent it replaces, of an old form too, or nil.
func (s *Server) saveDescribed(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string, d *describe.Description, prev *store.ClusterIntent) (store.ClusterIntent, error) {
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
	members, err := describedMembers(d)
	if err != nil {
		return store.ClusterIntent{}, err
	}
	next, err := s.saveIntentOver(ctx, q, clusterID, "", prev, covering{by: store.CoversMatch, members: members}, d.Line())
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

// renderingKept says whether the cluster's intent is the rendering of d
// as this hub renders it: its contract and members, and each
// rendered layer's target, text and position once, and no other layer. A
// description kept by an earlier hub may have been rendered without what
// this one renders (a machine's role), and is rendered again on the next push of the same files.
func renderingKept(ctx context.Context, q store.Queries, clusterID string, d *describe.Description) (bool, error) {
	rendered, ps := d.IntentLayers()
	if ps != nil {
		return false, fmt.Errorf("apiserver: a kept description does not render: %v", ps)
	}
	in, found, err := getIntent(ctx, q, clusterID)
	if err != nil || !found {
		return false, err
	}
	members, err := describedMembers(d)
	if err != nil {
		return false, err
	}
	if isOld(&in) || in.Contract != d.Line() || in.CoversBy != store.CoversMatch || in.Members != members {
		return false, nil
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

// describedIntentPrev is the intent a description's rendering replaces,
// nil for none.
func describedIntentPrev(ctx context.Context, q store.Queries, clusterID string) (*store.ClusterIntent, error) {
	cur, found, err := getIntent(ctx, q, clusterID)
	if err != nil || !found {
		return nil, err
	}
	return &cur, nil
}

// settingsNotBuilt says whether a description is refused for the cluster's
// agent: by the Hello of its last session, live or not, it does not build a
// configuration from settings or does not match members
// (which says roles). A cluster that never had a session takes it: the
// intent is given to no agent that does not build it.
func settingsNotBuilt(ctx context.Context, q store.Queries, clusterID string) (bool, error) {
	sess, err := q.GetLinkSession(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return false, err
	}
	return c.AgentIntentSettingsEpoch != sess.Epoch || c.AgentIntentMembersEpoch != sess.Epoch, nil
}

// settingsNotBuiltType names the problem of a description refused for its
// cluster's agent.
const settingsNotBuiltType = "https://minosd.io/problems/settings-not-built"

// settingsNotBuiltProblem is the answer to it.
func settingsNotBuiltProblem() server.Problem {
	p := problem(409, "the description's intent is settings over Talos's base, and the cluster's agent has not said in its last session that it builds from them and matches the described machines; update the agent, or restart its pod after this hub's upgrade, then push again")
	p.Type = ptr(settingsNotBuiltType)
	return p
}

// freezeCovered keeps, when a cluster's description is deleted, what its
// intent covers by match: a new version covering, by import, the machines
// its members are matched to now; none said gives none, never every
// machine. An intent that does not cover by match is left as it is.
func (s *Server) freezeCovered(ctx context.Context, q store.Queries, ev *events.Batch, clusterID string) error {
	cur, found, err := getIntent(ctx, q, clusterID)
	if err != nil || !found || cur.CoversBy != store.CoversMatch {
		return err
	}
	ids, err := coveredOf(ctx, q, cur)
	if err != nil {
		return err
	}
	b, err := json.Marshal(ids)
	if err != nil {
		return err
	}
	next, err := s.saveIntentOver(ctx, q, clusterID, cur.Patches, &cur, imported(store.NullString(ptr(string(b)))), cur.Contract)
	if err != nil {
		return err
	}
	ev.Publish(server.ResourceKindClusterIntent, next.ID, server.Updated, clusterID)
	return nil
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
