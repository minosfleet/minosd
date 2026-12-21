package apiserver

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/machinekeys"
	"github.com/minosfleet/minosd/internal/store"
)

// IntentMatch is the agent link's hook for what an agent says of the
// layers that name their machine by keys: one outcome for each such layer
// of the version it names, each kept for the keys the layer holds now. A
// layer's event goes to the streams of publisher() when its outcome is new
// or changed; an outcome said again only moves when it was heard.
func IntentMatch(publisher func() events.Publisher) func(ctx context.Context, q store.Queries, clusterID string, req *linkv1alpha1.IntentMatchRequest, now time.Time) (bool, func(), error) {
	return func(ctx context.Context, q store.Queries, clusterID string, req *linkv1alpha1.IntentMatchRequest, now time.Time) (bool, func(), error) {
		set, found, err := readIntentSet(ctx, q, clusterID)
		if err != nil {
			return false, nil, err
		}
		if !found || uint64(set.Version) != req.GetIntentVersion() || set.digest != req.GetIntentDigest() {
			return true, nil, nil
		}
		layers := map[string]store.IntentLayer{}
		roled := map[string]bool{}
		for _, l := range set.layers {
			if keys, ok := intent.MatchOf(l.Target); ok {
				layers[l.ID] = l
				roled[l.ID] = keys.Role != ""
			}
		}
		// An agent that does not say roles matched the keys alone: what it
		// says of a layer that gives a role is no answer. The hub keeps
		// agentOutdated for that layer, which reaches no machine, and what
		// it says of the other layers as said.
		outdated := !req.GetRoles()
		// Each match layer once, and no other: the link checked the form.
		if len(req.GetOutcomes()) != len(layers) {
			return false, nil, fmt.Errorf("%w: it says %d layers of %d that name their machine by keys", content.ErrRefused, len(req.GetOutcomes()), len(layers))
		}
		var updated []string
		for _, o := range req.GetOutcomes() {
			l, ok := layers[o.GetLayer()]
			if !ok {
				return false, nil, fmt.Errorf("%w: it names a layer that does not name its machine by keys", content.ErrRefused)
			}
			m := store.IntentMatch{LayerID: l.ID, ClusterID: clusterID, KeysDigest: intent.KeysDigest(l.Target),
				State: matchWords[o.GetState()], HeardAt: store.Micros(now)}
			if m.State == "" {
				return false, nil, fmt.Errorf("%w: a state off the list", content.ErrRefused)
			}
			said := o.GetMachines()
			if outdated && roled[l.ID] {
				m.State, said = store.IntentMatchAgentOutdated, nil
			}
			// The link checked how many and that each is named once.
			as := make([]string, 0, len(said))
			for _, raw := range said {
				a, ok := machinekeys.NormalAddress(raw)
				if !ok || a != raw {
					return false, nil, fmt.Errorf("%w: a machine is not named by an address", content.ErrRefused)
				}
				as = append(as, a)
			}
			doc, err := json.Marshal(as)
			if err != nil {
				return false, nil, err
			}
			m.Machines = string(doc)
			if prev, had := set.matched[l.ID]; !had || prev.State != m.State || prev.Machines != m.Machines {
				updated = append(updated, l.ID)
			}
			if err := q.UpsertIntentMatch(ctx, m); err != nil {
				return false, nil, err
			}
		}
		membersChanged, err := keepMembers(ctx, q, set, req, outdated, now)
		if err != nil {
			return false, nil, err
		}
		return false, func() {
			if (len(updated) == 0 && !membersChanged) || publisher == nil {
				return
			}
			if p := publisher(); p != nil {
				for _, id := range updated {
					p.Publish(server.ResourceKindIntentLayer, id, server.Updated, clusterID)
				}
				if membersChanged {
					// The machines the intent covers are read from them.
					p.Publish(server.ResourceKindClusterIntent, set.ID, server.Updated, clusterID)
				}
			}
		}, nil
	}
}

// keepMembers keeps what the agent said of the set's members: each member
// once and no other, as of layers; an agent that does not say roles
// matched the keys alone, and a member's outcome is agentOutdated then.
// What it said before of a member the set no longer has is dropped.
// changed says that an outcome is new or changed.
func keepMembers(ctx context.Context, q store.Queries, set intentSet, req *linkv1alpha1.IntentMatchRequest, outdated bool, now time.Time) (bool, error) {
	clusterID := set.ClusterID
	members := map[string]intent.SetMember{}
	for _, m := range set.members {
		members[m.ID] = m
	}
	if len(req.GetMembers()) != len(members) {
		return false, fmt.Errorf("%w: it says %d members of %d", content.ErrRefused, len(req.GetMembers()), len(members))
	}
	changed := false
	for _, o := range req.GetMembers() {
		mem, ok := members[o.GetLayer()]
		if !ok {
			return false, fmt.Errorf("%w: it names a member the intent does not have", content.ErrRefused)
		}
		m := store.IntentMemberMatch{ClusterID: clusterID, MemberID: mem.ID, KeysDigest: intent.KeysDigest(mem.Target),
			State: matchWords[o.GetState()], HeardAt: store.Micros(now)}
		if m.State == "" {
			return false, fmt.Errorf("%w: a state off the list", content.ErrRefused)
		}
		said := o.GetMachines()
		if outdated {
			m.State, said = store.IntentMatchAgentOutdated, nil
		}
		as := make([]string, 0, len(said))
		for _, raw := range said {
			a, ok := machinekeys.NormalAddress(raw)
			if !ok || a != raw {
				return false, fmt.Errorf("%w: a machine is not named by an address", content.ErrRefused)
			}
			as = append(as, a)
		}
		doc, err := json.Marshal(as)
		if err != nil {
			return false, err
		}
		m.Machines = string(doc)
		if prev, had := set.memberMatched[mem.ID]; !had || prev.State != m.State || prev.Machines != m.Machines {
			changed = true
		}
		if err := q.UpsertIntentMemberMatch(ctx, m); err != nil {
			return false, err
		}
	}
	kept, err := q.ListIntentMemberMatches(ctx, clusterID)
	if err != nil {
		return false, err
	}
	for _, k := range kept {
		if _, ok := members[k.MemberID]; !ok {
			if _, err := q.DeleteIntentMemberMatch(ctx, clusterID, k.MemberID); err != nil {
				return false, err
			}
		}
	}
	return changed, nil
}

// matchWords are the states the hub keeps, as the link's IntentMatchWords
// says them (the link checked the call's form).
var matchWords = map[linkv1alpha1.IntentMatchState]string{
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED:    store.IntentMatchMatched,
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE:       store.IntentMatchNone,
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL:    store.IntentMatchSeveral,
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_UNREAD:     store.IntentMatchUnread,
	linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE: store.IntentMatchOtherRole,
}

// layerMatched is a match layer's matched as a read gives it: what the
// agent last said of its keys as they are now, or unknown.
func layerMatched(clusterID string, m store.IntentMatch, said bool) *server.IntentLayerMatched {
	if !said {
		return &server.IntentLayerMatched{State: server.IntentMatchUnknown, MachineIds: []string{}}
	}
	at := store.Time(m.HeardAt)
	out := &server.IntentLayerMatched{State: server.IntentMatchState(m.State), At: &at, MachineIds: []string{}}
	for _, a := range matchMachines(m) {
		out.MachineIds = append(out.MachineIds, MachineID(clusterID, a))
	}
	return out
}

// addMatched gives each view of a layer that names its machine by keys its
// matched, from what the agent last said; views[i] is of rows[i].
func addMatched(ctx context.Context, q store.Queries, clusterID string, rows []store.IntentLayer, views []*server.IntentLayer) error {
	var said map[string]store.IntentMatch
	for i, r := range rows {
		if !isMatch(r) {
			continue
		}
		if said == nil {
			all, err := q.ListIntentMatches(ctx, clusterID)
			if err != nil {
				return err
			}
			said = map[string]store.IntentMatch{}
			for _, m := range all {
				said[m.LayerID] = m
			}
		}
		m, ok := said[r.ID]
		views[i].Matched = layerMatched(clusterID, m, ok && m.KeysDigest == intent.KeysDigest(r.Target))
	}
	return nil
}
