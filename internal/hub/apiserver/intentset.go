package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/intentanswer"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// intentSet is a cluster's intent as an agent is given it and a report and
// an apply request name it: the text, the targeted layers in the order they
// take effect, and the digest of the whole (intent.SetDigest).
type intentSet struct {
	store.ClusterIntent
	layers []store.IntentLayer
	kept   []intent.SetLayer
	digest string
	// removals are the text's removals, read from the row.
	removals []core.Removal
	// matched is what the agent last said of each layer that names its
	// machine by keys, for the keys as they are now; a layer it has not
	// said it of is not in it. Read by readIntentSet only.
	matched map[string]store.IntentMatch
	// members are the machines an intent of the settings form saved from
	// a description is of, by keys, in the order kept; memberMatched is
	// what the agent last said of each, for its keys as they are now, as
	// matched is of layers. Read by readIntentSet only.
	members       []intent.SetMember
	memberMatched map[string]store.IntentMemberMatch
}

// layerForOne says whether a layer of the set is for one machine, named by
// its id or by keys: the agent does not count such a layer among those that
// reached a machine (compare.Render).
func (s intentSet) layerForOne(id string) bool {
	return slices.ContainsFunc(s.kept, func(l intent.SetLayer) bool { return l.ID == id && l.Rank == intent.RankMachine })
}

// readIntentSet reads a cluster's intent with its layers; found is false
// when the cluster has none. A kept target that cannot be read is an
// error: nothing is given or held against a set the hub cannot order.
func readIntentSet(ctx context.Context, q store.Queries, clusterID string) (intentSet, bool, error) {
	row, found, err := getIntent(ctx, q, clusterID)
	if err != nil || !found {
		return intentSet{}, found, err
	}
	rows, err := q.ListIntentLayers(ctx, clusterID)
	if err != nil {
		return intentSet{}, false, err
	}
	set, err := setOf(row, rows)
	if err != nil {
		return set, false, err
	}
	if set.hasMatch() {
		if set.matched, err = matchesOf(ctx, q, set); err != nil {
			return set, false, err
		}
	}
	if len(set.members) > 0 {
		if set.memberMatched, err = memberMatchesOf(ctx, q, clusterID, set.members); err != nil {
			return set, false, err
		}
	}
	return set, true, nil
}

// membersOf reads an intent's members as stored: none for "" or "[]". A
// member the hub cannot read (not a match target, an id twice) is an
// error: nothing is given or held against a set the hub cannot read.
func membersOf(stored string) ([]intent.SetMember, error) {
	if stored == "" {
		return nil, nil
	}
	var ms []intent.SetMember
	if err := json.Unmarshal([]byte(stored), &ms); err != nil {
		return nil, fmt.Errorf("the intent's members: %w", err)
	}
	seen := map[string]bool{}
	for _, m := range ms {
		if _, ok := intent.MatchOf(m.Target); !ok || m.ID == "" || seen[m.ID] {
			return nil, fmt.Errorf("the intent's members: member %q is not one this hub reads", m.ID)
		}
		seen[m.ID] = true
	}
	return ms, nil
}

// memberMatchesOf reads what the agent said of members, each for the keys
// the member holds now: what it said of other keys is no answer.
func memberMatchesOf(ctx context.Context, q store.Queries, clusterID string, members []intent.SetMember) (map[string]store.IntentMemberMatch, error) {
	rows, err := q.ListIntentMemberMatches(ctx, clusterID)
	if err != nil {
		return nil, err
	}
	digests := map[string]string{}
	for _, m := range members {
		digests[m.ID] = intent.KeysDigest(m.Target)
	}
	out := map[string]store.IntentMemberMatch{}
	for _, m := range rows {
		if d, ok := digests[m.MemberID]; ok && d == m.KeysDigest {
			out[m.MemberID] = m
		}
	}
	return out, nil
}

// memberAddress is the address of the one machine a member is matched to,
// or "" when it is not matched to one.
func memberAddress(m store.IntentMemberMatch, said bool) string {
	if !said {
		return ""
	}
	return matchedAddress(store.IntentMatch{State: m.State, Machines: m.Machines})
}

// covered are the ids of the machines the set covers, by its mark:
// CoversImport, those stored; CoversMatch, those its members are matched
// to now (sorted, each once); any other mark, none.
func (s intentSet) covered() []string {
	return coveredBy(s.ClusterIntent, s.members, s.memberMatched)
}

// coveredBy is covered for a row of an intent or of a version, with its
// members and what the agent said of them.
func coveredBy(row store.ClusterIntent, members []intent.SetMember, said map[string]store.IntentMemberMatch) []string {
	switch row.CoversBy {
	case store.CoversImport, "":
		return coveredMachines(row.MachineIds)
	case store.CoversMatch:
		ids := []string{}
		for _, m := range members {
			got, ok := said[m.ID]
			if a := memberAddress(got, ok); a != "" {
				ids = append(ids, MachineID(row.ClusterID, a))
			}
		}
		slices.Sort(ids)
		return slices.Compact(ids)
	}
	return []string{}
}

// coveredOf is covered for a row read outside a set: it reads the row's
// members and what the agent said of them.
func coveredOf(ctx context.Context, q store.Queries, row store.ClusterIntent) ([]string, error) {
	if row.CoversBy != store.CoversMatch {
		return coveredBy(row, nil, nil), nil
	}
	members, err := membersOf(row.Members)
	if err != nil {
		return nil, err
	}
	said, err := memberMatchesOf(ctx, q, row.ClusterID, members)
	if err != nil {
		return nil, err
	}
	return coveredBy(row, members, said), nil
}

// isMatch says whether a layer names its machine by keys.
func isMatch(l store.IntentLayer) bool {
	_, ok := intent.MatchOf(l.Target)
	return ok
}

// hasMatch says whether a layer of the set names its machine by keys.
func (s intentSet) hasMatch() bool {
	return slices.ContainsFunc(s.layers, isMatch)
}

// matchesOf reads what the agent said of the set's match layers, each for
// the keys the layer holds now: what it said of other keys is no answer.
func matchesOf(ctx context.Context, q store.Queries, s intentSet) (map[string]store.IntentMatch, error) {
	rows, err := q.ListIntentMatches(ctx, s.ClusterID)
	if err != nil {
		return nil, err
	}
	digests := map[string]string{}
	for _, l := range s.layers {
		if isMatch(l) {
			digests[l.ID] = intent.KeysDigest(l.Target)
		}
	}
	out := map[string]store.IntentMatch{}
	for _, m := range rows {
		if d, ok := digests[m.LayerID]; ok && d == m.KeysDigest {
			out[m.LayerID] = m
		}
	}
	return out, nil
}

// resolvedAddress is the address of the machine the hub holds a match
// layer to: the one the agent said the keys match, while the cluster's
// view (addrs, by machine id) still has it; "" for none.
func (s intentSet) resolvedAddress(layerID string, addrs map[string]string) string {
	a := matchedAddress(s.matched[layerID])
	if a == "" || addrs[MachineID(s.ClusterID, a)] != a {
		return ""
	}
	return a
}

// matchedAddress is the address of the one machine an outcome matched, or
// "" when it did not match one.
func matchedAddress(m store.IntentMatch) string {
	if m.State != store.IntentMatchMatched {
		return ""
	}
	if as := matchMachines(m); len(as) == 1 {
		return as[0]
	}
	return ""
}

// matchMachines are the addresses an outcome holds; none when the column
// is not a JSON array of strings, which the hub never writes.
func matchMachines(m store.IntentMatch) []string {
	var as []string
	if json.Unmarshal([]byte(m.Machines), &as) != nil {
		return nil
	}
	return as
}

// setOf is a set from the intent's row and its layers, ordered as they
// take effect, with its digest.
func setOf(row store.ClusterIntent, rows []store.IntentLayer) (intentSet, error) {
	byID := make(map[string]store.IntentLayer, len(rows))
	kept := make([]intent.SetLayer, 0, len(rows))
	for _, l := range rows {
		_, rank, err := intent.StoredTarget(l.Target)
		if err != nil {
			return intentSet{}, fmt.Errorf("layer %s: %w", l.ID, err)
		}
		byID[l.ID] = l
		rs, err := core.ParseRemovals(l.Removals)
		if err != nil {
			return intentSet{}, fmt.Errorf("layer %s: %w", l.ID, err)
		}
		kept = append(kept, intent.SetLayer{ID: l.ID, Target: l.Target, Rank: rank, Position: l.Position, Patches: l.Patches, Removals: rs})
	}
	intent.OrderLayers(kept)
	// Removals the hub cannot read stop the set: nothing is given or held
	// against a set of which a part is not known.
	removals, err := core.ParseRemovals(row.Removals)
	if err != nil {
		return intentSet{}, fmt.Errorf("the intent's removals: %w", err)
	}
	members, err := membersOf(row.Members)
	if err != nil {
		return intentSet{}, err
	}
	set := intentSet{ClusterIntent: row, kept: kept, removals: removals, members: members}
	for _, k := range kept {
		set.layers = append(set.layers, byID[k.ID])
	}
	set.digest = intent.SetDigest(row.Patches, removals, kept, members)
	return set, nil
}

// none says that the set holds nothing to compare or apply. A set with
// members holds Talos's base for them, even with no text and no layer.
func (s intentSet) none() bool {
	return s.Patches == "" && len(s.removals) == 0 && len(s.layers) == 0 && len(s.members) == 0
}

// hasRemovals says whether a part of the set removes a field.
func (s intentSet) hasRemovals() bool {
	if len(s.removals) > 0 {
		return true
	}
	for _, k := range s.kept {
		if len(k.Removals) > 0 {
			return true
		}
	}
	return false
}

// served says whether this hub keeps every text of the set. A text it
// refuses (an earlier hub kept it) makes the whole set one that no agent
// is given and no request applies.
func (s intentSet) served() bool {
	// An intent of the whole form is judged by the checks of that form.
	if s.Form == string(server.IntentFormWhole) {
		return s.wholeServed()
	}
	// So is an intent of the settings form, by the checks of its own.
	if s.Form == string(server.IntentFormSettings) {
		return s.settingsServed()
	}
	if s.Patches != "" && !intent.Serves(s.Patches) {
		return false
	}
	for _, l := range s.layers {
		if l.Patches != "" && !intent.Serves(l.Patches) {
			return false
		}
	}
	return true
}

// current is the set as the views of reports hold it, judged after the
// transaction (Current.Judge); nil for none.
func (s intentSet) current() *intent.Current {
	if s.none() {
		return nil
	}
	c := &intent.Current{Version: s.Version, Digest: s.digest, Patches: s.Patches, Whole: s.Form == string(server.IntentFormWhole),
		Settings: s.Form == string(server.IntentFormSettings)}
	for _, l := range s.layers {
		c.Layers = append(c.Layers, l.Patches)
	}
	if c.Whole || c.Settings {
		c.Covers = s.covered()
	}
	return c
}

// sameSet says whether two reads are of one set.
func sameSet(a, b intentSet) bool { return a.Version == b.Version && a.digest == b.digest }

// machineAddresses maps the ids of a cluster's machines to the addresses
// the cluster's view names them by, as chooseMachines resolves them.
func machineAddresses(ctx context.Context, q store.Queries, clusterID string) (map[string]string, error) {
	machines, err := clusterMachines(ctx, q, clusterID)
	if err != nil {
		return nil, err
	}
	byID := map[string]string{}
	for _, m := range machines {
		if a, ok := addressOf(clusterID, m); ok {
			byID[m.Id] = a
		}
	}
	return byID, nil
}

// takesLayers says whether the cluster's agent takes an intent's layers
// now: its Hello said so in the epoch of the cluster's active session. A
// Hello through a hub that does not write the epoch opens another one, and
// then the agent is taken not to.
func takesLayers(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentLayersEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentLayersEpoch, nil
}

// takesMatch says whether the cluster's agent matches a layer's keys now,
// as takesLayers says it of layers.
func takesMatch(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentIntentMatchEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentIntentMatchEpoch, nil
}

// takesMembers says whether the cluster's agent matches the members of an
// intent now, as takesMatch says it of layers.
func takesMembers(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentIntentMembersEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentIntentMembersEpoch, nil
}

// takesRemovals says whether the cluster's agent takes an intent's
// removals now, as takesLayers says it of layers.
func takesRemovals(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentRemovalsEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentRemovalsEpoch, nil
}

// wholeParts are the parts a report of the whole form is held to, in the
// order they take effect; an error when this hub cannot read a target.
func (s intentSet) wholeParts() ([]intent.WholePart, error) {
	out := []intent.WholePart{{Text: s.Patches}}
	for _, l := range s.layers {
		m, one, err := s.machineOf(l)
		if err != nil {
			return nil, err
		}
		out = append(out, intent.WholePart{ID: l.ID, Text: l.Patches, Machine: m, ForMachine: one})
	}
	return out, nil
}

// takesWhole says whether the cluster's agent compares an intent of the
// whole form now, as takesRemovals says it of removals.
func takesWhole(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentIntentWholeEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentIntentWholeEpoch, nil
}

// takesSettings says whether the cluster's agent builds an intent of the
// settings form now: it said so in the Hello of the live session.
func takesSettings(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentIntentSettingsEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentIntentSettingsEpoch, nil
}

// wholeServed says whether this hub takes every text of a set of the
// whole form, by the checks of that form; a set with removals is not one.
func (s intentSet) wholeServed() bool {
	if len(s.removals) > 0 {
		return false
	}
	if s.Patches != "" {
		if _, refused := intent.CheckWhole(s.Patches); len(refused) > 0 {
			return false
		}
	}
	for i, l := range s.layers {
		// A layer that names its machine by keys is not of the whole form
		// (layerProblem); one kept beside a whole form is not served.
		if len(s.kept[i].Removals) > 0 || s.kept[i].Rank == intent.RankMachine && isMatch(l) {
			return false
		}
		if _, refused := intent.CheckWholeLayer(l.Patches); len(refused) > 0 {
			return false
		}
	}
	return true
}

// settingsServed says whether this hub takes every text of a set of the
// settings form, by the checks the agent judges it with
// (intent.CheckSettings), with its contract; removals are not of that form.
// A layer that names its machine by keys is: the agent matches it as in
// the patches form, and the hub holds it to the machine matched
// (machineOf), or to none.
func (s intentSet) settingsServed() bool {
	if len(s.removals) > 0 || !validContract(s.Contract) {
		return false
	}
	if len(checkSettings(s.Patches)) > 0 {
		return false
	}
	for i, l := range s.layers {
		if len(s.kept[i].Removals) > 0 {
			return false
		}
		if len(checkSettings(l.Patches)) > 0 {
			return false
		}
	}
	return true
}

// takesBatches says whether the cluster's agent takes an apply request's
// workers in batches now, as takesLayers says it of layers.
func takesBatches(ctx context.Context, q store.Queries, c store.Cluster) (bool, error) {
	if c.AgentBatchesEpoch == 0 {
		return false, nil
	}
	sess, err := q.GetLinkSession(ctx, c.ID)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return sess.Epoch == c.AgentBatchesEpoch, nil
}

// linkRemovals are removals as the agent is given them.
func linkRemovals(rs []core.Removal) []*linkv1alpha1.IntentRemoval {
	var out []*linkv1alpha1.IntentRemoval
	for _, r := range rs {
		out = append(out, &linkv1alpha1.IntentRemoval{ApiVersion: r.APIVersion, Kind: r.Kind, Name: r.Name, Names: slices.Clone(r.Names)})
	}
	return out
}

// unresolved says whether a layer of the set is for a machine the hub
// cannot resolve now to the address the agent names it by: a machine that
// left the cluster's view, or keys the agent did not say match one machine.
// A rollout would leave that layer out, so no request applies the set.
func (s intentSet) unresolved(ctx context.Context, q store.Queries) (bool, error) {
	var addrs map[string]string
	for _, l := range s.layers {
		m, one, err := s.machineOf(l)
		if err != nil {
			return false, err
		}
		if !one {
			continue
		}
		if m == "" {
			return true, nil
		}
		if addrs == nil {
			if addrs, err = machineAddresses(ctx, q, s.ClusterID); err != nil {
				return false, err
			}
		}
		if addrs[m] == "" {
			return true, nil
		}
	}
	return false, nil
}

// refusedWhy is the detail of the refusal of a request on a set this hub
// gives no agent (served is false); on a described cluster the fix is in
// the description file, and a push names the file.
func (s intentSet) refusedWhy(ctx context.Context, q store.Queries) (string, error) {
	isDescribed, err := described(ctx, q, s.ClusterID)
	if err != nil || !isDescribed {
		return "this hub refuses the stored intent; replace it first", err
	}
	return "this hub refuses the stored intent and gives the agent none of it, so waiting changes nothing; the cluster's intent is written by its description: push it again to read which file is refused and why, correct that file and push it", nil
}

// unresolvedWhy is the detail of the refusal of a request on a set with a
// layer the hub cannot resolve, naming the cause the agent said where it
// is a machine's role or the agent's age; on a described cluster the fix
// is in the description file.
func (s intentSet) unresolvedWhy(ctx context.Context, q store.Queries) (string, error) {
	why := "a layer of the intent is for a machine this hub cannot name now by the address the agent knows it by (it left the cluster's view, or its address changed), or names its machine by keys that the agent has not said match one machine (see the layer's matched)"
	for _, l := range s.layers {
		keys, ok := intent.MatchOf(l.Target)
		if !ok {
			continue
		}
		switch s.matched[l.ID].State {
		case store.IntentMatchOtherRole:
			why = fmt.Sprintf("a layer that names its machine by keys gives it the role %s, and the one machine the keys match is not of that role (see the layer's matched): the layer reaches no machine", keys.Role)
		case store.IntentMatchAgentOutdated:
			// Neither the layer nor the description is wrong: the agent is.
			return "a layer that names its machine by keys gives it a role, and the cluster's agent is older than this hub: it cannot hold the layer to the role, so the layer reaches no machine. Update the agent", nil
		default:
			continue
		}
		break
	}
	isDescribed, err := described(ctx, q, s.ClusterID)
	if err != nil {
		return "", err
	}
	if isDescribed {
		return why + "; the cluster's intent is written by its description: correct the description file and push it", nil
	}
	return why + ": replace or delete the layer first", nil
}

// machineOf is the machine id of a layer for one machine, and whether the
// layer is one: of a machine target its machine, of a match target the
// machine the agent said its keys match ("" while none); "", false for any
// other.
func (s intentSet) machineOf(l store.IntentLayer) (string, bool, error) {
	t, _, err := intent.StoredTarget(l.Target)
	if err != nil {
		return "", false, err
	}
	kind, err := t.Discriminator()
	if err != nil {
		return "", false, err
	}
	switch kind {
	case string(server.IntentLayerTargetMachine):
		m, err := t.AsIntentLayerMachineTarget()
		return m.MachineId, true, err
	case string(server.IntentLayerTargetMatch):
		a := matchedAddress(s.matched[l.ID])
		if a == "" {
			return "", true, nil
		}
		return MachineID(s.ClusterID, a), true, nil
	}
	return "", false, nil
}

// heldKept are the set's kept layers with each layer that names its
// machine by keys held to the machine the agent matched it to (machineOf),
// or to none: as the settings form's renderings read them. A copy: the
// set's own are as stored.
func (s intentSet) heldKept() []intent.SetLayer {
	out := slices.Clone(s.kept)
	for i, l := range s.layers {
		if !isMatch(l) {
			continue
		}
		m, _, err := s.machineOf(l)
		if err != nil {
			m = ""
		}
		out[i].Keyed, out[i].Machine = true, m
	}
	return out
}

// linkLayer is a layer as the agent is given it: its target resolved to
// what the agent can match, a machine to the address the agent's snapshots
// name it by; a machine the hub cannot resolve gets no address, and the
// layer reaches no machine.
func (s intentSet) linkLayer(l store.IntentLayer, k intent.SetLayer, addrs map[string]string) (*linkv1alpha1.IntentLayer, error) {
	t, _, err := intent.StoredTarget(l.Target)
	if err != nil {
		return nil, err
	}
	out := &linkv1alpha1.IntentLayer{Id: l.ID, Rank: uint32(k.Rank), Position: int32(l.Position), Patches: l.Patches, Digest: intent.Digest(l.Patches), Removals: linkRemovals(k.Removals)}
	kind, err := t.Discriminator()
	if err != nil {
		return nil, err
	}
	switch kind {
	case string(server.IntentLayerTargetRole):
		r, err := t.AsIntentLayerRoleTarget()
		if err != nil {
			return nil, err
		}
		out.Target = &linkv1alpha1.IntentLayer_Role{Role: &linkv1alpha1.IntentLayerRole{Role: string(r.Role)}}
	case string(server.IntentLayerTargetLabels):
		lt, err := t.AsIntentLayerLabelsTarget()
		if err != nil {
			return nil, err
		}
		out.Target = &linkv1alpha1.IntentLayer_Labels{Labels: &linkv1alpha1.IntentLayerLabels{Labels: lt.Labels}}
	case string(server.IntentLayerTargetMachine):
		m, err := t.AsIntentLayerMachineTarget()
		if err != nil {
			return nil, err
		}
		out.Target = &linkv1alpha1.IntentLayer_Machine{Machine: &linkv1alpha1.IntentLayerMachine{Address: addrs[m.MachineId]}}
	case string(server.IntentLayerTargetMatch):
		keys, ok := intent.MatchOf(l.Target)
		if !ok {
			return nil, fmt.Errorf("layer %s: a match target this hub cannot read", l.ID)
		}
		out.Target = &linkv1alpha1.IntentLayer_Match{Match: &linkv1alpha1.IntentLayerMatch{Hostname: keys.Hostname, Address: keys.Address,
			Mac: keys.MAC, Serial: keys.Serial, Role: keys.Role, Resolved: s.resolvedAddress(l.ID, addrs)}}
	default:
		return nil, fmt.Errorf("layer %s: a target of the kind %q", l.ID, kind)
	}
	return out, nil
}

// LinkIntent is the link's IntentSet: in the link's read transaction, the
// cluster's intent as its agent is given it, the texts the link judges
// before it gives it, and whether the agent said in its Hello that it takes
// layers. nil for a cluster with no intent or with nothing in it.
func LinkIntent(ctx context.Context, q store.Queries, clusterID string) (*linkv1alpha1.ClusterIntent, []string, bool, error) {
	set, found, err := readIntentSet(ctx, q, clusterID)
	if err != nil || !found || set.Version < 1 || set.none() {
		return nil, nil, false, err
	}
	c, err := q.GetCluster(ctx, clusterID)
	if err != nil {
		return nil, nil, false, err
	}
	if set.hasRemovals() {
		// An agent that did not say in this session that it takes removals
		// is given no intent that has them: it would compare and apply the
		// rest without them. It is told there is none.
		takes, err := takesRemovals(ctx, q, c)
		if err != nil || !takes {
			return nil, nil, false, err
		}
	}
	if set.hasMatch() {
		// Nor one with a layer that names its machine by keys to an agent
		// that did not say it matches them: it could not hold the layer to
		// its machine.
		takes, err := takesMatch(ctx, q, c)
		if err != nil || !takes {
			return nil, nil, false, err
		}
	}
	whole := set.Form == string(server.IntentFormWhole)
	if whole {
		// An intent of the whole form goes only to an agent that said in
		// this session that it compares that form, and only when this hub
		// takes every one of its texts; it is judged here, with the checks
		// of that form, not by the link's checks of patches.
		takes, err := takesWhole(ctx, q, c)
		if err != nil || !takes || !set.wholeServed() {
			return nil, nil, false, err
		}
	}
	if len(set.members) > 0 {
		// Nor one with members to an agent that did not say it matches
		// them: it could not tell which machines the intent is of.
		takes, err := takesMembers(ctx, q, c)
		if err != nil || !takes {
			return nil, nil, false, err
		}
	}
	settings := set.Form == string(server.IntentFormSettings)
	if settings {
		// So does an intent of the settings form, to an agent that said it
		// builds that form, judged here by the checks the agent judges it
		// with. An agent that did not say it is given none: it would
		// compare the text as patches onto the live configuration.
		takes, err := takesSettings(ctx, q, c)
		if err != nil || !takes || !set.settingsServed() {
			return nil, nil, false, err
		}
	}
	var addrs map[string]string
	if len(set.layers) > 0 || len(set.members) > 0 {
		if addrs, err = machineAddresses(ctx, q, clusterID); err != nil {
			return nil, nil, false, err
		}
	}
	out, texts, err := set.linkSet(addrs)
	if err != nil {
		return nil, nil, false, err
	}
	takes, err := takesLayers(ctx, q, c)
	if err != nil {
		return nil, nil, false, err
	}
	return out, texts, takes, nil
}

// linkSet is the set as the link gives it, with each layer for one
// machine resolved through addrs (by machine id), and the texts the link
// judges before it gives it: those of the patches form.
func (s intentSet) linkSet(addrs map[string]string) (*linkv1alpha1.ClusterIntent, []string, error) {
	whole := s.Form == string(server.IntentFormWhole)
	out := &linkv1alpha1.ClusterIntent{Patches: s.Patches, Version: uint64(s.Version), Digest: s.digest, Removals: linkRemovals(s.removals)}
	if whole {
		out.Form = string(server.IntentFormWhole)
	}
	if s.Form == string(server.IntentFormSettings) {
		out.Form, out.Contract = string(server.IntentFormSettings), s.Contract
		whole = true // its texts are not the link's patches to judge
	}
	var texts []string
	if s.Patches != "" && !whole {
		texts = append(texts, s.Patches)
	}
	for i, l := range s.layers {
		ll, err := s.linkLayer(l, s.kept[i], addrs)
		if err != nil {
			return nil, nil, err
		}
		out.Layers = append(out.Layers, ll)
		if l.Patches != "" && !whole {
			texts = append(texts, l.Patches)
		}
	}
	for _, m := range s.members {
		keys, ok := intent.MatchOf(m.Target)
		if !ok {
			return nil, nil, fmt.Errorf("member %s: a match target this hub cannot read", m.ID)
		}
		out.Members = append(out.Members, &linkv1alpha1.IntentMember{Id: m.ID, Match: &linkv1alpha1.IntentLayerMatch{Hostname: keys.Hostname, Address: keys.Address,
			Mac: keys.MAC, Serial: keys.Serial, Role: keys.Role, Resolved: s.resolvedMember(m.ID, addrs)}})
	}
	return out, texts, nil
}

// membersHold says whether every chosen machine (by address) is the
// machine of a member matched now, and in the cluster's view: false for
// none chosen.
func (s intentSet) membersHold(ctx context.Context, q store.Queries, chosen []string) (bool, error) {
	if len(chosen) == 0 {
		return false, nil
	}
	addrs, err := machineAddresses(ctx, q, s.ClusterID)
	if err != nil {
		return false, err
	}
	held := map[string]bool{}
	for _, m := range s.members {
		if a := s.resolvedMember(m.ID, addrs); a != "" {
			held[a] = true
		}
	}
	for _, a := range chosen {
		if !held[a] {
			return false, nil
		}
	}
	return true, nil
}

// resolvedMember is the address of the machine the hub holds a member to,
// as resolvedAddress is of a layer.
func (s intentSet) resolvedMember(id string, addrs map[string]string) string {
	got, ok := s.memberMatched[id]
	a := memberAddress(got, ok)
	if a == "" || addrs[MachineID(s.ClusterID, a)] != a {
		return ""
	}
	return a
}

// errIntentTooLarge: a write would leave the cluster's intent larger than
// an agent reads of one answer (intentanswer.MaxBytes), counted by
// intentanswer.Bound. The write is undone; the API answers 409 with
// detail.
type errIntentTooLarge struct{ size int }

func (e errIntentTooLarge) Error() string { return e.detail() }

// detail is what the API says of it.
func (e errIntentTooLarge) detail() string {
	return fmt.Sprintf("the intent's text, layers and described machines would take %d bytes as the agent reads them, more than the %d an agent reads at once: make them smaller, or use fewer layers or machines; deleting a layer is always taken",
		e.size, intentanswer.MaxBytes)
}

// intentTooLargeType is the problem type of its 409.
const intentTooLargeType = "https://minosd.io/problems/intent-too-large"

// problem is the API's answer to it.
func (e errIntentTooLarge) problem() server.Problem {
	p := problem(409, e.detail())
	p.Type = ptr(intentTooLargeType)
	return p
}

// intentTooLarge is the errIntentTooLarge in err, if there is one.
func intentTooLarge(err error) (errIntentTooLarge, bool) {
	var e errIntentTooLarge
	return e, errors.As(err, &e)
}

// answerFits checks, in the write that changed it, that the cluster's
// intent as stored now is one whose answer an agent reads whatever the hub
// later resolves its layers to; errIntentTooLarge when it is not.
func answerFits(ctx context.Context, q store.Queries, clusterID string) error {
	set, found, err := readIntentSet(ctx, q, clusterID)
	if err != nil || !found {
		return err
	}
	out, _, err := set.linkSet(nil)
	if err != nil {
		return err
	}
	if size := intentanswer.Bound(out); size > intentanswer.MaxBytes {
		return errIntentTooLarge{size: size}
	}
	return nil
}

// reportSources are the sources a report of the set is held to, with the
// paths of each text; an error when this hub refuses one of them.
func (s intentSet) reportSources() ([]intent.Source, error) {
	var out []intent.Source
	if s.Patches != "" {
		p, err := intent.SetPaths(s.Patches)
		if err != nil {
			return nil, err
		}
		out = append(out, intent.Source{Paths: p})
	}
	if len(s.removals) > 0 {
		if len(out) == 0 {
			out = append(out, intent.Source{})
		}
		out[0].Paths = append(out[0].Paths, intent.RemovalPaths(s.removals)...)
	}
	for i, l := range s.layers {
		p, err := intent.SetPaths(l.Patches)
		if err != nil {
			return nil, err
		}
		p = append(p, intent.RemovalPaths(s.kept[i].Removals)...)
		m, one, err := s.machineOf(l)
		if err != nil {
			return nil, err
		}
		out = append(out, intent.Source{ID: l.ID, Paths: p, Machine: m, ForMachine: one})
	}
	return out, nil
}

// pathSummaries are the summaries of the set for listIntentPaths, judged
// outside the store's transaction, counted against the reports of the
// cluster's machines: a source counts as not compared only the machines it
// may reach (intent.SetReach). In the settings form a layer by keys reaches
// the machine the agent matched it to, or none (heldKept), as its reports
// and renderings hold it; the patches form's reports name every path.
func (s intentSet) pathSummaries(reports []server.IntentReport, machines []server.Machine) []server.IntentPathSummary {
	held := s.kept
	if s.Form == string(server.IntentFormSettings) {
		held = s.heldKept()
	}
	reach := intent.NewSetReach(held, machines)
	notCompared := func(i int) int {
		if i < 0 {
			return reach.Count("")
		}
		return reach.Count(s.kept[i].ID)
	}
	var sums []server.IntentPathSummary
	switch s.Form {
	case string(server.IntentFormWhole):
		sums = intent.WholeSetSummaries(s.Patches, s.kept, notCompared)
	case string(server.IntentFormSettings):
		sums = intent.SettingsSetSummaries(s.Patches, s.kept, notCompared)
	default:
		sums = intent.SetSummaries(s.Patches, s.removals, s.kept, notCompared)
	}
	count := intent.CountSet
	if s.Form == string(server.IntentFormSettings) {
		count = intent.CountSettingsSet
	}
	count(sums, reports, func(i int, machineID string) bool {
		id := ""
		if sums[i].LayerId != nil {
			id = *sums[i].LayerId
		}
		return reach.ReachesID(id, machineID)
	})
	return sums
}
