package postgres

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/store/postgres/db"
)

// queries adapts the generated queries to store.Queries. A row of the store
// has the shape of the generated one, so most methods only convert.
type queries struct{ q *db.Queries }

var _ store.Queries = queries{}

func one[R, T any](row R, err error, conv func(R) T) (T, error) {
	if err != nil {
		var zero T
		return zero, wrap(err)
	}
	return conv(row), nil
}

func many[R, T any](rows []R, err error, conv func(R) T) ([]T, error) {
	if err != nil {
		return nil, wrap(err)
	}
	out := make([]T, len(rows))
	for i, r := range rows {
		out[i] = conv(r)
	}
	return out, nil
}

func found(n int64, err error) (bool, error) { return n > 0, wrap(err) }

func count(n int64, err error) (int64, error) { return n, wrap(err) }

func toCluster(r db.Cluster) store.Cluster                    { return store.Cluster(r) }
func toJoinToken(r db.JoinToken) store.JoinToken              { return store.JoinToken(r) }
func toAttachLink(r db.AttachLink) store.AttachLink           { return store.AttachLink(r) }
func toObserved(r db.ClusterObserved) store.ClusterObserved   { return store.ClusterObserved(r) }
func toIntentMatch(r db.ClusterIntentMatch) store.IntentMatch { return store.IntentMatch(r) }
func toReadFailure(r db.ClusterReadFailure) store.ClusterReadFailure {
	return store.ClusterReadFailure(r)
}
func toMachine(r db.Machine) store.Machine                      { return store.Machine(r) }
func toChange(r db.Change) store.Change                         { return store.Change(r) }
func toUser(r db.User) store.User                               { return store.User(r) }
func toRoleBinding(r db.RoleBinding) store.RoleBinding          { return store.RoleBinding(r) }
func toToken(r db.Token) store.Token                            { return store.Token(r) }
func toSession(r db.Session) store.Session                      { return store.Session(r) }
func toAuditEvent(r db.AuditEvent) store.AuditEvent             { return store.AuditEvent(r) }
func toOperation(r db.Operation) store.Operation                { return store.Operation(r) }
func toIdempotencyKey(r db.IdempotencyKey) store.IdempotencyKey { return store.IdempotencyKey(r) }
func healthDoc(r db.ClusterHealth) store.ClusterDoc             { return store.ClusterDoc(r) }
func componentsDoc(r db.ClusterComponent) store.ClusterDoc      { return store.ClusterDoc(r) }
func settingsDoc(r db.ClusterSetting) store.ClusterDoc          { return store.ClusterDoc(r) }

// Clusters and join tokens.

func (a queries) InsertCluster(ctx context.Context, c store.Cluster) error {
	// The apply setting and the agent's mode take their defaults.
	return wrap(a.q.InsertCluster(ctx, db.InsertClusterParams{ID: c.ID, Name: c.Name, Description: c.Description, Labels: c.Labels,
		Etag: c.Etag, CreatedAt: c.CreatedAt, AttachmentState: c.AttachmentState, AttachedAt: c.AttachedAt}))
}

func (a queries) SetClusterApply(ctx context.Context, id, apply string) (bool, error) {
	return found(a.q.SetClusterApply(ctx, db.SetClusterApplyParams{ApplySetting: apply, ID: id}))
}

func (a queries) SetClusterAgentMode(ctx context.Context, id, mode string, chooses bool, layersEpoch, batchesEpoch int64) (bool, error) {
	return found(a.q.SetClusterAgentMode(ctx, db.SetClusterAgentModeParams{AgentMode: mode, AgentChooses: chooses, AgentLayersEpoch: layersEpoch, AgentBatchesEpoch: batchesEpoch, ID: id}))
}

// Apply requests.

func (a queries) InsertApplyRequest(ctx context.Context, r store.ApplyRequest) error {
	return wrap(a.q.InsertApplyRequest(ctx, db.InsertApplyRequestParams(r)))
}

func (a queries) GetApplyRequest(ctx context.Context, id string) (store.ApplyRequest, error) {
	r, err := a.q.GetApplyRequest(ctx, id)
	return store.ApplyRequest(r), wrap(err)
}

func (a queries) ListApplyRequests(ctx context.Context, clusterID string) ([]store.ApplyRequest, error) {
	r, err := a.q.ListApplyRequests(ctx, clusterID)
	return many(r, err, func(r db.ApplyRequest) store.ApplyRequest { return store.ApplyRequest(r) })
}

func (a queries) ListApplyRequestHeads(ctx context.Context, clusterID string) ([]store.ApplyRequestHead, error) {
	r, err := a.q.ListApplyRequestHeads(ctx, clusterID)
	return many(r, err, func(r db.ListApplyRequestHeadsRow) store.ApplyRequestHead { return store.ApplyRequestHead(r) })
}

func (a queries) ListOpenApplyRequests(ctx context.Context) ([]store.ApplyRequest, error) {
	r, err := a.q.ListOpenApplyRequests(ctx)
	return many(r, err, func(r db.ApplyRequest) store.ApplyRequest { return store.ApplyRequest(r) })
}

func (a queries) UpdateApplyRequest(ctx context.Context, r store.ApplyRequest) (bool, error) {
	return found(a.q.UpdateApplyRequest(ctx, db.UpdateApplyRequestParams{State: r.State, Reason: r.Reason, CancelRequested: r.CancelRequested,
		CanceledByKind: r.CanceledByKind, CanceledByID: r.CanceledByID, UpdatedAt: r.UpdatedAt, SentAt: r.SentAt, StartedAt: r.StartedAt,
		EndedAt: r.EndedAt, HeardAt: r.HeardAt, SentEpoch: r.SentEpoch, AgentEnded: r.AgentEnded, Machines: r.Machines, ID: r.ID}))
}

func (a queries) ListOpenApplyRequestsOfCluster(ctx context.Context, clusterID string) ([]store.ApplyRequest, error) {
	r, err := a.q.ListOpenApplyRequestsOfCluster(ctx, clusterID)
	return many(r, err, func(r db.ApplyRequest) store.ApplyRequest { return store.ApplyRequest(r) })
}

func (a queries) DeleteApplyRequestsBeyond(ctx context.Context, clusterID string, keep int) ([]string, error) {
	ids, err := a.q.DeleteApplyRequestsBeyond(ctx, db.DeleteApplyRequestsBeyondParams{ClusterID: clusterID, Keep: int32(keep)})
	if ids == nil {
		ids = []string{}
	}
	return ids, wrap(err)
}

func (a queries) GetCluster(ctx context.Context, id string) (store.Cluster, error) {
	r, err := a.q.GetCluster(ctx, id)
	return one(r, err, toCluster)
}

func (a queries) GetClusterByName(ctx context.Context, name string) (store.Cluster, error) {
	r, err := a.q.GetClusterByName(ctx, name)
	return one(r, err, toCluster)
}

func (a queries) ListClusters(ctx context.Context) ([]store.Cluster, error) {
	r, err := a.q.ListClusters(ctx)
	return many(r, err, toCluster)
}

func (a queries) UpdateCluster(ctx context.Context, c store.Cluster) (bool, error) {
	return found(a.q.UpdateCluster(ctx, db.UpdateClusterParams{Name: c.Name, Description: c.Description, Labels: c.Labels, Etag: c.Etag, ID: c.ID}))
}

func (a queries) UpdateClusterAttachment(ctx context.Context, c store.Cluster) (bool, error) {
	return found(a.q.UpdateClusterAttachment(ctx, db.UpdateClusterAttachmentParams{AttachmentState: c.AttachmentState, AttachedAt: c.AttachedAt, ID: c.ID}))
}

func (a queries) DeleteCluster(ctx context.Context, id string) (bool, error) {
	return found(a.q.DeleteCluster(ctx, id))
}

func (a queries) InsertJoinToken(ctx context.Context, t store.JoinToken) error {
	return wrap(a.q.InsertJoinToken(ctx, db.InsertJoinTokenParams(t)))
}

func (a queries) GetJoinToken(ctx context.Context, id string) (store.JoinToken, error) {
	r, err := a.q.GetJoinToken(ctx, id)
	return one(r, err, toJoinToken)
}

func (a queries) GetJoinTokenByHash(ctx context.Context, hash string) (store.JoinToken, error) {
	r, err := a.q.GetJoinTokenByHash(ctx, hash)
	return one(r, err, toJoinToken)
}

func (a queries) ListJoinTokens(ctx context.Context, clusterID string) ([]store.JoinToken, error) {
	r, err := a.q.ListJoinTokens(ctx, clusterID)
	return many(r, err, toJoinToken)
}

func (a queries) UseJoinToken(ctx context.Context, id string, usedAt int64) (bool, error) {
	return found(a.q.UseJoinToken(ctx, db.UseJoinTokenParams{UsedAt: sql.NullInt64{Int64: usedAt, Valid: true}, ID: id}))
}

func (a queries) DeleteJoinToken(ctx context.Context, id string) (bool, error) {
	return found(a.q.DeleteJoinToken(ctx, id))
}

func (a queries) InsertAttachLink(ctx context.Context, l store.AttachLink) error {
	return wrap(a.q.InsertAttachLink(ctx, db.InsertAttachLinkParams(l)))
}

func (a queries) GetAttachLink(ctx context.Context, id string) (store.AttachLink, error) {
	r, err := a.q.GetAttachLink(ctx, id)
	return one(r, err, toAttachLink)
}

func (a queries) GetAttachLinkByHash(ctx context.Context, hash string) (store.AttachLink, error) {
	r, err := a.q.GetAttachLinkByHash(ctx, hash)
	return one(r, err, toAttachLink)
}

func (a queries) ListAttachLinks(ctx context.Context, clusterID string) ([]store.AttachLink, error) {
	r, err := a.q.ListAttachLinks(ctx, clusterID)
	return many(r, err, toAttachLink)
}

func (a queries) UseAttachLink(ctx context.Context, id string, usedAt int64, joinTokenID string) (bool, error) {
	return found(a.q.UseAttachLink(ctx, db.UseAttachLinkParams{UsedAt: sql.NullInt64{Int64: usedAt, Valid: true},
		JoinTokenID: sql.NullString{String: joinTokenID, Valid: true}, ID: id}))
}

func (a queries) ClaimAttachLink(ctx context.Context, id string, c store.AttachClaim) (bool, error) {
	return found(a.q.ClaimAttachLink(ctx, db.ClaimAttachLinkParams{ID: id, ClaimKey: sql.NullString{String: c.Key, Valid: true},
		ClaimedAt: sql.NullInt64{Int64: c.ClaimedAt, Valid: true}, ClaimHost: sql.NullString{String: c.Host, Valid: true},
		ClaimSource: sql.NullString{String: c.Source, Valid: true}}))
}

func (a queries) SetAttachLinkProgress(ctx context.Context, id string, progress string) (bool, error) {
	return found(a.q.SetAttachLinkProgress(ctx, db.SetAttachLinkProgressParams{ID: id, Progress: sql.NullString{String: progress, Valid: true}}))
}

func (a queries) NoteDeniedAttachLinkFetch(ctx context.Context, id string, max int64) (bool, error) {
	return found(a.q.NoteDeniedAttachLinkFetch(ctx, db.NoteDeniedAttachLinkFetchParams{ID: id, DeniedFetches: max}))
}

func (a queries) DeleteAttachLink(ctx context.Context, id string) (bool, error) {
	return found(a.q.DeleteAttachLink(ctx, id))
}

// What the agents reported.

func (a queries) UpsertClusterObserved(ctx context.Context, o store.ClusterObserved) error {
	return wrap(a.q.UpsertClusterObserved(ctx, db.UpsertClusterObservedParams(o)))
}

func (a queries) GetClusterObserved(ctx context.Context, clusterID string) (store.ClusterObserved, error) {
	r, err := a.q.GetClusterObserved(ctx, clusterID)
	return one(r, err, toObserved)
}

func (a queries) ListClusterObserved(ctx context.Context) ([]store.ClusterObserved, error) {
	r, err := a.q.ListClusterObserved(ctx)
	return many(r, err, toObserved)
}

func (a queries) UpsertClusterReadFailure(ctx context.Context, f store.ClusterReadFailure) error {
	return wrap(a.q.UpsertClusterReadFailure(ctx, db.UpsertClusterReadFailureParams(f)))
}

func (a queries) GetClusterReadFailure(ctx context.Context, clusterID string) (store.ClusterReadFailure, error) {
	r, err := a.q.GetClusterReadFailure(ctx, clusterID)
	return one(r, err, toReadFailure)
}

func (a queries) ListClusterReadFailures(ctx context.Context) ([]store.ClusterReadFailure, error) {
	r, err := a.q.ListClusterReadFailures(ctx)
	return many(r, err, toReadFailure)
}

func (a queries) DeleteClusterReadFailure(ctx context.Context, clusterID string) error {
	return wrap(a.q.DeleteClusterReadFailure(ctx, clusterID))
}

func (a queries) UpsertIntentMatch(ctx context.Context, m store.IntentMatch) error {
	return wrap(a.q.UpsertIntentMatch(ctx, db.UpsertIntentMatchParams(m)))
}

func (a queries) UpsertIntentMemberMatch(ctx context.Context, m store.IntentMemberMatch) error {
	return wrap(a.q.UpsertIntentMemberMatch(ctx, db.UpsertIntentMemberMatchParams(m)))
}

func (a queries) ListIntentMemberMatches(ctx context.Context, clusterID string) ([]store.IntentMemberMatch, error) {
	r, err := a.q.ListIntentMemberMatches(ctx, clusterID)
	return many(r, err, func(m db.ClusterIntentMemberMatch) store.IntentMemberMatch { return store.IntentMemberMatch(m) })
}

func (a queries) DeleteIntentMemberMatch(ctx context.Context, clusterID, memberID string) (bool, error) {
	return found(a.q.DeleteIntentMemberMatch(ctx, db.DeleteIntentMemberMatchParams{ClusterID: clusterID, MemberID: memberID}))
}

func (a queries) SetClusterAgentKubeCA(ctx context.Context, id, ca string) (bool, error) {
	return found(a.q.SetClusterAgentKubeCA(ctx, db.SetClusterAgentKubeCAParams{Ca: ca, ID: id}))
}

func (a queries) SetClusterAgentIntentMembers(ctx context.Context, id string, epoch int64) (bool, error) {
	return found(a.q.SetClusterAgentIntentMembers(ctx, db.SetClusterAgentIntentMembersParams{AgentIntentMembersEpoch: epoch, ID: id}))
}

func (a queries) ListIntentMatches(ctx context.Context, clusterID string) ([]store.IntentMatch, error) {
	r, err := a.q.ListIntentMatches(ctx, clusterID)
	return many(r, err, toIntentMatch)
}

func (a queries) UpsertMachine(ctx context.Context, m store.Machine) error {
	return wrap(a.q.UpsertMachine(ctx, db.UpsertMachineParams(m)))
}

func (a queries) GetMachine(ctx context.Context, id string) (store.Machine, error) {
	r, err := a.q.GetMachine(ctx, id)
	return one(r, err, toMachine)
}

func (a queries) ListMachines(ctx context.Context) ([]store.Machine, error) {
	r, err := a.q.ListMachines(ctx)
	return many(r, err, toMachine)
}

func (a queries) ListClusterMachines(ctx context.Context, clusterID string) ([]store.Machine, error) {
	r, err := a.q.ListClusterMachines(ctx, clusterID)
	return many(r, err, toMachine)
}

func (a queries) DeleteMachine(ctx context.Context, id string) (bool, error) {
	return found(a.q.DeleteMachine(ctx, id))
}

func (a queries) GetClusterIntent(ctx context.Context, clusterID string) (store.ClusterIntent, error) {
	r, err := a.q.GetClusterIntent(ctx, clusterID)
	return store.ClusterIntent(r), wrap(err)
}

func (a queries) PutClusterIntent(ctx context.Context, i store.ClusterIntent) error {
	if err := a.q.PutClusterIntent(ctx, db.PutClusterIntentParams(i)); err != nil {
		return wrap(err)
	}
	layers, err := a.ListIntentLayers(ctx, i.ClusterID)
	if err != nil {
		return err
	}
	kept, err := json.Marshal(layers)
	if err != nil {
		return err
	}
	if err := a.q.InsertClusterIntentHistory(ctx, db.InsertClusterIntentHistoryParams{
		ClusterID: i.ClusterID, Version: i.Version, Patches: i.Patches, Digest: i.Digest,
		SavedByKind: i.SavedByKind, SavedByID: i.SavedByID, SavedAt: i.SavedAt, Layers: string(kept), Removals: i.Removals, Form: i.Form, MachineIds: i.MachineIds, Contract: i.Contract,
		Members: i.Members, CoversBy: i.CoversBy,
	}); err != nil {
		return wrap(err)
	}
	_, err = a.q.DeleteClusterIntentHistoryBeyond(ctx, db.DeleteClusterIntentHistoryBeyondParams{ClusterID: i.ClusterID, Keep: store.IntentVersionsKept, KeepHeld: store.IntentVersionsHeldKept})
	return wrap(err)
}

func (a queries) GetIntentVersion(ctx context.Context, clusterID string, version int64) (store.IntentVersion, error) {
	r, err := a.q.GetClusterIntentHistory(ctx, db.GetClusterIntentHistoryParams{ClusterID: clusterID, Version: version})
	if err != nil {
		return store.IntentVersion{}, wrap(err)
	}
	v := store.IntentVersion{ClusterID: r.ClusterID, Version: r.Version, Patches: r.Patches, Digest: r.Digest,
		SavedByKind: r.SavedByKind, SavedByID: r.SavedByID, SavedAt: r.SavedAt, Layers: []store.IntentLayer{}, Removals: r.Removals, Form: r.Form, MachineIds: r.MachineIds, Contract: r.Contract,
		Members: r.Members, CoversBy: r.CoversBy}
	if err := json.Unmarshal([]byte(r.Layers), &v.Layers); err != nil {
		return store.IntentVersion{}, fmt.Errorf("the layers of version %d of the intent of cluster %s: %w", version, clusterID, err)
	}
	return v, nil
}

func (a queries) MarkIntentVersionHeld(ctx context.Context, clusterID string, version int64) (bool, error) {
	return found(a.q.MarkClusterIntentVersionHeld(ctx, db.MarkClusterIntentVersionHeldParams{ClusterID: clusterID, Version: version}))
}

func (a queries) HeldIntentVersionBefore(ctx context.Context, clusterID string, before int64) (int64, error) {
	v, err := a.q.HeldClusterIntentVersionBefore(ctx, db.HeldClusterIntentVersionBeforeParams{ClusterID: clusterID, Before: before})
	return v, wrap(err)
}

func (a queries) ListIntentVersions(ctx context.Context, clusterID string) ([]store.IntentVersion, error) {
	r, err := a.q.ListClusterIntentHistory(ctx, clusterID)
	return many(r, err, func(v db.ListClusterIntentHistoryRow) store.IntentVersion {
		return store.IntentVersion{ClusterID: v.ClusterID, Version: v.Version, Digest: v.Digest, SavedByKind: v.SavedByKind, SavedByID: v.SavedByID, SavedAt: v.SavedAt, Form: v.Form, Contract: v.Contract}
	})
}

func (a queries) DeleteClusterIntent(ctx context.Context, clusterID string) (bool, error) {
	if _, err := a.q.DeleteClusterIntentLayers(ctx, clusterID); err != nil {
		return false, wrap(err)
	}
	return found(a.q.DeleteClusterIntent(ctx, clusterID))
}

func (a queries) PutIntentLayer(ctx context.Context, l store.IntentLayer) error {
	return wrap(a.q.PutClusterIntentLayer(ctx, db.PutClusterIntentLayerParams(l)))
}

func (a queries) GetIntentLayer(ctx context.Context, clusterID, id string) (store.IntentLayer, error) {
	r, err := a.q.GetClusterIntentLayer(ctx, db.GetClusterIntentLayerParams{ClusterID: clusterID, ID: id})
	return store.IntentLayer(r), wrap(err)
}

func (a queries) ListIntentLayers(ctx context.Context, clusterID string) ([]store.IntentLayer, error) {
	r, err := a.q.ListClusterIntentLayers(ctx, clusterID)
	return many(r, err, func(l db.ClusterIntentLayer) store.IntentLayer { return store.IntentLayer(l) })
}

func (a queries) DeleteIntentLayer(ctx context.Context, clusterID, id string) (bool, error) {
	return found(a.q.DeleteClusterIntentLayer(ctx, db.DeleteClusterIntentLayerParams{ClusterID: clusterID, ID: id}))
}

func (a queries) NextClusterIntentVersion(ctx context.Context, clusterID string) (int64, error) {
	v, err := a.q.NextClusterIntentVersion(ctx, clusterID)
	return v, wrap(err)
}

func (a queries) PutIntentReport(ctx context.Context, r store.IntentReport) error {
	if err := a.q.PutIntentReport(ctx, db.PutIntentReportParams(r)); err != nil {
		return wrap(err)
	}
	if _, err := a.q.DeleteIntentReportAside(ctx, r.MachineID); err != nil {
		return wrap(err)
	}
	_, err := a.q.DeleteIntentNotCompared(ctx, r.MachineID)
	return wrap(err)
}

func (a queries) PutIntentNotCompared(ctx context.Context, n store.IntentNotCompared) error {
	return wrap(a.q.PutIntentNotCompared(ctx, db.PutIntentNotComparedParams(n)))
}

func (a queries) GetIntentNotCompared(ctx context.Context, machineID string) (store.IntentNotCompared, error) {
	n, err := a.q.GetIntentNotCompared(ctx, machineID)
	return store.IntentNotCompared(n), wrap(err)
}

func (a queries) ListIntentNotCompared(ctx context.Context, clusterID string) ([]store.IntentNotCompared, error) {
	rows, err := a.q.ListIntentNotCompared(ctx, clusterID)
	if err != nil {
		return nil, wrap(err)
	}
	out := make([]store.IntentNotCompared, len(rows))
	for i, n := range rows {
		out[i] = store.IntentNotCompared(n)
	}
	return out, nil
}

func (a queries) SetIntentReportAside(ctx context.Context, machineID string) (bool, error) {
	if err := a.q.PutIntentReportAside(ctx, machineID); err != nil {
		return false, wrap(err)
	}
	return found(a.q.DeleteIntentReport(ctx, machineID))
}

func (a queries) GetIntentReportAside(ctx context.Context, machineID string) (store.IntentReport, error) {
	r, err := a.q.GetIntentReportAside(ctx, machineID)
	return store.IntentReport(r), wrap(err)
}

func (a queries) GetIntentReport(ctx context.Context, machineID string) (store.IntentReport, error) {
	r, err := a.q.GetIntentReport(ctx, machineID)
	return store.IntentReport(r), wrap(err)
}

func (a queries) ListIntentReports(ctx context.Context, clusterID string) ([]store.IntentReport, error) {
	rows, err := a.q.ListIntentReports(ctx, clusterID)
	if err != nil {
		return nil, wrap(err)
	}
	out := make([]store.IntentReport, len(rows))
	for i, r := range rows {
		out[i] = store.IntentReport(r)
	}
	return out, nil
}

func (a queries) DeleteIntentReport(ctx context.Context, machineID string) (bool, error) {
	return found(a.q.DeleteIntentReport(ctx, machineID))
}

func (a queries) DeleteIntentReports(ctx context.Context, clusterID string) (int64, error) {
	if _, err := a.q.DeleteIntentReportsAside(ctx, clusterID); err != nil {
		return 0, wrap(err)
	}
	if _, err := a.q.DeleteIntentNotComparedOf(ctx, clusterID); err != nil {
		return 0, wrap(err)
	}
	n, err := a.q.DeleteIntentReports(ctx, clusterID)
	return n, wrap(err)
}

func (a queries) UpsertClusterHealth(ctx context.Context, d store.ClusterDoc) error {
	return wrap(a.q.UpsertClusterHealth(ctx, db.UpsertClusterHealthParams(d)))
}

func (a queries) GetClusterHealth(ctx context.Context, clusterID string) (store.ClusterDoc, error) {
	r, err := a.q.GetClusterHealth(ctx, clusterID)
	return one(r, err, healthDoc)
}

func (a queries) UpsertClusterComponents(ctx context.Context, d store.ClusterDoc) error {
	return wrap(a.q.UpsertClusterComponents(ctx, db.UpsertClusterComponentsParams(d)))
}

func (a queries) GetClusterComponents(ctx context.Context, clusterID string) (store.ClusterDoc, error) {
	r, err := a.q.GetClusterComponents(ctx, clusterID)
	return one(r, err, componentsDoc)
}

func (a queries) UpsertClusterSettings(ctx context.Context, d store.ClusterDoc) error {
	return wrap(a.q.UpsertClusterSettings(ctx, db.UpsertClusterSettingsParams(d)))
}

func (a queries) GetClusterSettings(ctx context.Context, clusterID string) (store.ClusterDoc, error) {
	r, err := a.q.GetClusterSettings(ctx, clusterID)
	return one(r, err, settingsDoc)
}

func (a queries) InsertChange(ctx context.Context, c store.Change) error {
	return wrap(a.q.InsertChange(ctx, db.InsertChangeParams(c)))
}

func (a queries) DeleteChangesBeyond(ctx context.Context, clusterID string, keep int) ([]string, error) {
	ids, err := a.q.DeleteChangesBeyond(ctx, db.DeleteChangesBeyondParams{ClusterID: clusterID, Keep: int64(keep)})
	return ids, wrap(err)
}

func (a queries) GetChange(ctx context.Context, id string) (store.Change, error) {
	r, err := a.q.GetChange(ctx, id)
	return one(r, err, toChange)
}

func (a queries) ListClusterChanges(ctx context.Context, clusterID string, q store.ChangeQuery) ([]store.Change, error) {
	if q.Limit <= 0 {
		return nil, errors.New("postgres: the changes of a cluster are read with a limit")
	}
	if q.NewestFirst {
		r, err := a.q.ListClusterChangesNewestFirst(ctx, db.ListClusterChangesNewestFirstParams{ClusterID: clusterID, AfterTime: q.AfterTime, AfterID: q.AfterID, MaxRows: int64(q.Limit)})
		return many(r, err, toChange)
	}
	r, err := a.q.ListClusterChangesOldestFirst(ctx, db.ListClusterChangesOldestFirstParams{ClusterID: clusterID, AfterTime: q.AfterTime, AfterID: q.AfterID, MaxRows: int64(q.Limit)})
	return many(r, err, toChange)
}

// Users and their groups.

func (a queries) InsertUser(ctx context.Context, u store.User) error {
	return wrap(a.q.InsertUser(ctx, db.InsertUserParams(u)))
}

func (a queries) GetUser(ctx context.Context, id string) (store.User, error) {
	r, err := a.q.GetUser(ctx, id)
	return one(r, err, toUser)
}

func (a queries) GetUserByIdentity(ctx context.Context, issuer, subject string) (store.User, error) {
	r, err := a.q.GetUserByIdentity(ctx, db.GetUserByIdentityParams{Issuer: issuer, Subject: subject})
	return one(r, err, toUser)
}

func (a queries) ListUsers(ctx context.Context) ([]store.User, error) {
	r, err := a.q.ListUsers(ctx)
	return many(r, err, toUser)
}

func (a queries) UpdateUser(ctx context.Context, u store.User) (bool, error) {
	return found(a.q.UpdateUser(ctx, db.UpdateUserParams{DisplayName: u.DisplayName, Disabled: u.Disabled, Etag: u.Etag, ID: u.ID}))
}

func (a queries) UpdateUserSignIn(ctx context.Context, u store.User) (bool, error) {
	return found(a.q.UpdateUserSignIn(ctx, db.UpdateUserSignInParams{Email: u.Email, LastSignInAt: u.LastSignInAt, GroupsClaim: u.GroupsClaim, GroupsDropped: u.GroupsDropped, GroupsReadAt: u.GroupsReadAt, ID: u.ID}))
}

func (a queries) UpdateUserGroupsRead(ctx context.Context, u store.User) (bool, error) {
	return found(a.q.UpdateUserGroupsRead(ctx, db.UpdateUserGroupsReadParams{GroupsReadAt: u.GroupsReadAt, GroupsClaim: u.GroupsClaim, GroupsDropped: u.GroupsDropped, ID: u.ID}))
}

// DeleteUser also deletes the role bindings that name the user: their
// subject is a user id or a group name, so no foreign key does it. Groups,
// sessions and tokens go with the user by their foreign keys.
func (a queries) DeleteUser(ctx context.Context, id string) (bool, error) {
	bindings, err := a.q.ListRoleBindingsOfSubject(ctx, db.ListRoleBindingsOfSubjectParams{SubjectKind: "user", SubjectID: id})
	if err != nil {
		return false, wrap(err)
	}
	for _, b := range bindings {
		if _, err := a.q.DeleteRoleBinding(ctx, b.ID); err != nil {
			return false, wrap(err)
		}
	}
	return found(a.q.DeleteUser(ctx, id))
}

func (a queries) ReplaceUserGroups(ctx context.Context, userID string, groups []string) error {
	if err := a.q.DeleteUserGroups(ctx, userID); err != nil {
		return wrap(err)
	}
	for _, g := range groups {
		if err := a.q.InsertUserGroup(ctx, db.InsertUserGroupParams{UserID: userID, GroupName: g}); err != nil {
			return wrap(err)
		}
	}
	return nil
}

func (a queries) ListUserGroups(ctx context.Context, userID string) ([]string, error) {
	r, err := a.q.ListUserGroups(ctx, userID)
	return r, wrap(err)
}

func (a queries) ListAllUserGroups(ctx context.Context) ([]store.UserGroup, error) {
	r, err := a.q.ListAllUserGroups(ctx)
	out := make([]store.UserGroup, len(r))
	for i, g := range r {
		out[i] = store.UserGroup(g)
	}
	return out, wrap(err)
}

// Role bindings.

func (a queries) InsertRoleBinding(ctx context.Context, b store.RoleBinding) error {
	return wrap(a.q.InsertRoleBinding(ctx, db.InsertRoleBindingParams(b)))
}

func (a queries) GetRoleBinding(ctx context.Context, id string) (store.RoleBinding, error) {
	r, err := a.q.GetRoleBinding(ctx, id)
	return one(r, err, toRoleBinding)
}

func (a queries) ListRoleBindings(ctx context.Context) ([]store.RoleBinding, error) {
	r, err := a.q.ListRoleBindings(ctx)
	return many(r, err, toRoleBinding)
}

func (a queries) ListRoleBindingsOfSubject(ctx context.Context, kind, id string) ([]store.RoleBinding, error) {
	r, err := a.q.ListRoleBindingsOfSubject(ctx, db.ListRoleBindingsOfSubjectParams{SubjectKind: kind, SubjectID: id})
	return many(r, err, toRoleBinding)
}

func (a queries) UpdateRoleBinding(ctx context.Context, b store.RoleBinding) (bool, error) {
	return found(a.q.UpdateRoleBinding(ctx, db.UpdateRoleBindingParams{Role: b.Role, Scope: b.Scope, ClusterIds: b.ClusterIds, ClusterLabels: b.ClusterLabels, Etag: b.Etag, ID: b.ID}))
}

func (a queries) DeleteRoleBinding(ctx context.Context, id string) (bool, error) {
	return found(a.q.DeleteRoleBinding(ctx, id))
}

// Tokens.

func (a queries) InsertToken(ctx context.Context, t store.Token) error {
	return wrap(a.q.InsertToken(ctx, db.InsertTokenParams(t)))
}

func (a queries) GetToken(ctx context.Context, id string) (store.Token, error) {
	r, err := a.q.GetToken(ctx, id)
	return one(r, err, toToken)
}

func (a queries) GetTokenByHash(ctx context.Context, hash string) (store.Token, error) {
	r, err := a.q.GetTokenByHash(ctx, hash)
	return one(r, err, toToken)
}

func (a queries) ListTokens(ctx context.Context) ([]store.Token, error) {
	r, err := a.q.ListTokens(ctx)
	return many(r, err, toToken)
}

func (a queries) ListTokensOfUser(ctx context.Context, userID string) ([]store.Token, error) {
	r, err := a.q.ListTokensOfUser(ctx, userID)
	return many(r, err, toToken)
}

func (a queries) TouchToken(ctx context.Context, id string, at int64) (bool, error) {
	return found(a.q.TouchToken(ctx, db.TouchTokenParams{LastUsedAt: sql.NullInt64{Int64: at, Valid: true}, ID: id}))
}

func (a queries) DeleteToken(ctx context.Context, id string) (bool, error) {
	return found(a.q.DeleteToken(ctx, id))
}

func (a queries) DeleteExpiredLoginTokens(ctx context.Context, now int64) ([]string, error) {
	ids, err := a.q.DeleteExpiredLoginTokens(ctx, now)
	return ids, wrap(err)
}

// Sessions.

func (a queries) InsertSession(ctx context.Context, s store.Session) error {
	return wrap(a.q.InsertSession(ctx, db.InsertSessionParams(s)))
}

func (a queries) ListSessionsOfUser(ctx context.Context, userID string) ([]store.Session, error) {
	r, err := a.q.ListSessionsOfUser(ctx, userID)
	return many(r, err, toSession)
}

func (a queries) GetSessionByHash(ctx context.Context, hash string) (store.Session, error) {
	r, err := a.q.GetSessionByHash(ctx, hash)
	return one(r, err, toSession)
}

func (a queries) TouchSession(ctx context.Context, id string, at int64) (bool, error) {
	return found(a.q.TouchSession(ctx, db.TouchSessionParams{LastSeenAt: at, ID: id}))
}

func (a queries) DeleteSession(ctx context.Context, id string) (bool, error) {
	return found(a.q.DeleteSession(ctx, id))
}

func (a queries) DeleteSessionsOfUser(ctx context.Context, userID string) (int64, error) {
	return count(a.q.DeleteSessionsOfUser(ctx, userID))
}

func (a queries) DeleteExpiredSessions(ctx context.Context, now, idleBefore int64) (int64, error) {
	return count(a.q.DeleteExpiredSessions(ctx, db.DeleteExpiredSessionsParams{Now: now, IdleBefore: idleBefore}))
}

// The audit log.

func (a queries) InsertAuditEvent(ctx context.Context, e store.AuditEvent) error {
	return wrap(a.q.InsertAuditEvent(ctx, db.InsertAuditEventParams(e)))
}

func (a queries) GetAuditEvent(ctx context.Context, id string) (store.AuditEvent, error) {
	r, err := a.q.GetAuditEvent(ctx, id)
	return one(r, err, toAuditEvent)
}

func (a queries) ListAuditEvents(ctx context.Context, q store.AuditQuery) ([]store.AuditEvent, error) {
	if q.Limit <= 0 {
		return nil, errors.New("postgres: the audit log is read with a limit")
	}
	if q.NewestFirst {
		r, err := a.q.ListAuditEventsNewestFirst(ctx, db.ListAuditEventsNewestFirstParams{Since: q.Since, Until: q.Until, AfterTime: q.AfterTime, AfterID: q.AfterID, MaxRows: int64(q.Limit)})
		return many(r, err, toAuditEvent)
	}
	r, err := a.q.ListAuditEventsOldestFirst(ctx, db.ListAuditEventsOldestFirstParams{Since: q.Since, Until: q.Until, AfterTime: q.AfterTime, AfterID: q.AfterID, MaxRows: int64(q.Limit)})
	return many(r, err, toAuditEvent)
}

// Operations, idempotency keys and leases.

func (a queries) InsertOperation(ctx context.Context, o store.Operation) error {
	return wrap(a.q.InsertOperation(ctx, db.InsertOperationParams(o)))
}

func (a queries) GetOperation(ctx context.Context, id string) (store.Operation, error) {
	r, err := a.q.GetOperation(ctx, id)
	return one(r, err, toOperation)
}

func (a queries) ListOperations(ctx context.Context) ([]store.Operation, error) {
	r, err := a.q.ListOperations(ctx)
	return many(r, err, toOperation)
}

func (a queries) ListOperationsInState(ctx context.Context, state string) ([]store.Operation, error) {
	r, err := a.q.ListOperationsInState(ctx, state)
	return many(r, err, toOperation)
}

func (a queries) UpdateOperation(ctx context.Context, o store.Operation) (bool, error) {
	return found(a.q.UpdateOperation(ctx, db.UpdateOperationParams{State: o.State, UpdatedAt: o.UpdatedAt, Error: o.Error, ID: o.ID}))
}

func (a queries) PutIdempotencyKey(ctx context.Context, k store.IdempotencyKey) error {
	return wrap(a.q.InsertIdempotencyKey(ctx, db.InsertIdempotencyKeyParams(k)))
}

func (a queries) GetIdempotencyKey(ctx context.Context, scope, key string) (store.IdempotencyKey, error) {
	r, err := a.q.GetIdempotencyKey(ctx, db.GetIdempotencyKeyParams{Scope: scope, Key: key})
	return one(r, err, toIdempotencyKey)
}

func (a queries) DeleteFinishedOperationsBefore(ctx context.Context, before int64) (int64, error) {
	return count(a.q.DeleteFinishedOperationsBefore(ctx, before))
}

func (a queries) DeleteIdempotencyKeysBefore(ctx context.Context, before int64) (int64, error) {
	return count(a.q.DeleteIdempotencyKeysBefore(ctx, before))
}

// AcquireLease reads the lease and takes it when nobody holds it, when it has
// expired, or when the caller already holds it. The two steps are one
// decision because they run in one write transaction, and writes do not
// overlap: each one takes the write lock of the database first, which every
// replica of the hub shares (see Store.Write).
func (a queries) AcquireLease(ctx context.Context, name, holder string, now, expiresAt int64) (bool, error) {
	held, err := a.q.GetLease(ctx, name)
	switch {
	case errors.Is(err, sql.ErrNoRows):
	case err != nil:
		return false, wrap(err)
	case held.Holder != holder && held.ExpiresAt > now:
		return false, nil
	}
	return true, wrap(a.q.PutLease(ctx, db.PutLeaseParams{Name: name, Holder: holder, ExpiresAt: expiresAt}))
}

func (a queries) GetLease(ctx context.Context, name string) (store.Lease, error) {
	r, err := a.q.GetLease(ctx, name)
	return store.Lease(r), wrap(err)
}

func (a queries) ReleaseLease(ctx context.Context, name, holder string) (bool, error) {
	return found(a.q.ReleaseLease(ctx, db.ReleaseLeaseParams{Name: name, Holder: holder}))
}

// The bindings of the agent link.

func (a queries) InsertLinkBinding(ctx context.Context, binding, clusterID string, createdAt int64) error {
	return wrap(a.q.InsertLinkBinding(ctx, db.InsertLinkBindingParams{Binding: binding, ClusterID: clusterID, CreatedAt: createdAt}))
}

func toLinkBinding(r db.LinkBinding) store.LinkBinding { return store.LinkBinding(r) }

func (a queries) GetLinkBinding(ctx context.Context, binding string) (store.LinkBinding, error) {
	r, err := a.q.GetLinkBinding(ctx, binding)
	return one(r, err, toLinkBinding)
}

func (a queries) GetCurrentLinkBinding(ctx context.Context, clusterID string) (store.LinkBinding, error) {
	r, err := a.q.GetCurrentLinkBinding(ctx, clusterID)
	return one(r, err, toLinkBinding)
}

func (a queries) ActivateLinkBinding(ctx context.Context, binding string) (bool, error) {
	return found(a.q.ActivateLinkBinding(ctx, binding))
}

func (a queries) RevokeLinkBindings(ctx context.Context, clusterID string, revokedAt int64) (bool, error) {
	return found(a.q.RevokeLinkBindings(ctx, db.RevokeLinkBindingsParams{RevokedAt: sql.NullInt64{Int64: revokedAt, Valid: true}, ClusterID: clusterID}))
}

func (a queries) InsertAgentBinding(ctx context.Context, b store.NewAgentBinding) error {
	return wrap(a.q.InsertAgentBinding(ctx, db.InsertAgentBindingParams{Binding: b.Binding, ClusterID: b.ClusterID, CreatedAt: b.CreatedAt,
		BoundBy: b.BoundBy, MachineID: b.MachineID}))
}

func (a queries) ListLinkBindings(ctx context.Context, clusterID string) ([]store.LinkBinding, error) {
	r, err := a.q.ListLinkBindings(ctx, clusterID)
	return many(r, err, toLinkBinding)
}

func (a queries) ActivateLinkBindingWithKey(ctx context.Context, binding string, c store.IssuedCertificate) (bool, error) {
	if err := c.Check(); err != nil {
		return false, err
	}
	return found(a.q.ActivateLinkBindingWithKey(ctx, db.ActivateLinkBindingWithKeyParams{Binding: binding,
		KeyFingerprint: sql.NullString{String: c.KeyFingerprint, Valid: true}, LastCert: sql.NullString{String: c.PEM, Valid: true},
		CertNotBefore: sql.NullInt64{Int64: c.NotBefore, Valid: true}, CertNotAfter: sql.NullInt64{Int64: c.NotAfter, Valid: true}}))
}

func (a queries) RenewLinkBindingKey(ctx context.Context, binding, presented string, c store.IssuedCertificate) (bool, error) {
	if err := c.Check(); err != nil {
		return false, err
	}
	return found(a.q.RenewLinkBindingKey(ctx, db.RenewLinkBindingKeyParams{Binding: binding, Presented: sql.NullString{String: presented, Valid: true},
		KeyFingerprint: sql.NullString{String: c.KeyFingerprint, Valid: true}, LastCert: sql.NullString{String: c.PEM, Valid: true},
		CertNotBefore: sql.NullInt64{Int64: c.NotBefore, Valid: true}, CertNotAfter: sql.NullInt64{Int64: c.NotAfter, Valid: true}}))
}

func (a queries) RestoreLinkBindingKey(ctx context.Context, binding, current, restored string, c store.IssuedCertificate) (bool, error) {
	if err := c.Check(); err != nil {
		return false, err
	}
	return found(a.q.RestoreLinkBindingKey(ctx, db.RestoreLinkBindingKeyParams{Binding: binding, Current: sql.NullString{String: current, Valid: true},
		Restored: sql.NullString{String: restored, Valid: true}, KeyFingerprint: sql.NullString{String: c.KeyFingerprint, Valid: true},
		LastCert: sql.NullString{String: c.PEM, Valid: true}, CertNotBefore: sql.NullInt64{Int64: c.NotBefore, Valid: true},
		CertNotAfter: sql.NullInt64{Int64: c.NotAfter, Valid: true}}))
}

func (a queries) SetLinkBindingMachine(ctx context.Context, binding, machineID string) (bool, error) {
	return found(a.q.SetLinkBindingMachine(ctx, db.SetLinkBindingMachineParams{Binding: binding, MachineID: sql.NullString{String: machineID, Valid: true}}))
}

func (a queries) RevokeLinkBinding(ctx context.Context, clusterID, binding string, revokedAt int64) (bool, error) {
	return found(a.q.RevokeLinkBinding(ctx, db.RevokeLinkBindingParams{RevokedAt: sql.NullInt64{Int64: revokedAt, Valid: true},
		Binding: binding, ClusterID: clusterID}))
}

func (a queries) PutLinkAgentStatus(ctx context.Context, s store.LinkAgentStatus) (bool, error) {
	return found(a.q.PutLinkAgentStatus(ctx, db.PutLinkAgentStatusParams{HeardAt: s.HeardAt, Mode: s.Mode, AgentVersion: s.AgentVersion,
		AgentImage: s.AgentImage, Ready: s.Ready, Binding: s.Binding}))
}

func toLinkAgentStatus(r db.LinkAgentStatus) store.LinkAgentStatus { return store.LinkAgentStatus(r) }

func (a queries) ListLinkAgentStatus(ctx context.Context, clusterID string) ([]store.LinkAgentStatus, error) {
	r, err := a.q.ListLinkAgentStatus(ctx, clusterID)
	return many(r, err, toLinkAgentStatus)
}

func (a queries) RaiseLinkStreamMark(ctx context.Context, binding, stream string, mark int64) error {
	return wrap(a.q.RaiseLinkStreamMark(ctx, db.RaiseLinkStreamMarkParams{Binding: binding, Stream: stream, Mark: mark}))
}

func (a queries) GetLinkStreamMark(ctx context.Context, binding, stream string) (int64, error) {
	mark, err := a.q.GetLinkStreamMark(ctx, db.GetLinkStreamMarkParams{Binding: binding, Stream: stream})
	return mark, wrap(err)
}

func (a queries) GetLinkSession(ctx context.Context, clusterID string) (store.LinkSession, error) {
	r, err := a.q.GetLinkSession(ctx, clusterID)
	return one(r, err, func(r db.LinkSession) store.LinkSession { return store.LinkSession(r) })
}

func (a queries) OpenLinkSession(ctx context.Context, clusterID, binding, stream string) (int64, error) {
	epoch, err := a.q.OpenLinkSession(ctx, db.OpenLinkSessionParams{ClusterID: clusterID,
		Binding: sql.NullString{String: binding, Valid: true}, Stream: sql.NullString{String: stream, Valid: true}})
	return epoch, wrap(err)
}

func (a queries) GetLinkView(ctx context.Context, clusterID string) (store.LinkView, error) {
	r, err := a.q.GetLinkView(ctx, clusterID)
	return one(r, err, func(r db.LinkView) store.LinkView { return store.LinkView(r) })
}

func (a queries) PutLinkView(ctx context.Context, v store.LinkView) error {
	return wrap(a.q.PutLinkView(ctx, db.PutLinkViewParams(v)))
}

func (a queries) ReplaceLinkViewObjects(ctx context.Context, clusterID string, rows []store.LinkViewObjects) error {
	if err := a.q.DeleteLinkViewObjects(ctx, clusterID); err != nil {
		return wrap(err)
	}
	for _, r := range rows {
		if r.ClusterID != clusterID {
			return errors.New("postgres: objects of another cluster than the one whose view is replaced")
		}
		if err := a.q.InsertLinkViewObjects(ctx, db.InsertLinkViewObjectsParams{ClusterID: clusterID, Machine: r.Machine, Objects: r.Objects}); err != nil {
			return wrap(err)
		}
	}
	return nil
}

func (a queries) ListLinkViewObjects(ctx context.Context, clusterID string) ([]store.LinkViewObjects, error) {
	rows, err := a.q.ListLinkViewObjects(ctx, clusterID)
	return many(rows, err, func(r db.LinkViewObject) store.LinkViewObjects { return store.LinkViewObjects(r) })
}

func (a queries) InsertLinkGap(ctx context.Context, g store.LinkGap) error {
	if err := a.q.InsertLinkGap(ctx, db.InsertLinkGapParams{ClusterID: g.ClusterID, Binding: g.Binding, FromStream: g.FromStream,
		FromPosition: g.FromPosition, Stream: g.Stream, Position: g.Position, Reason: g.Reason, At: g.At}); err != nil {
		return wrap(err)
	}
	return wrap(a.q.DeleteLinkGapsBeyond(ctx, db.DeleteLinkGapsBeyondParams{ClusterID: g.ClusterID, Keep: store.LinkGapsKept}))
}

func (a queries) ListLinkGaps(ctx context.Context, clusterID string) ([]store.LinkGap, error) {
	rows, err := a.q.ListLinkGaps(ctx, clusterID)
	return many(rows, err, func(r db.LinkGap) store.LinkGap { return store.LinkGap(r) })
}

func (a queries) GetLinkCA(ctx context.Context) (store.LinkCA, error) {
	r, err := a.q.GetLinkCA(ctx)
	return store.LinkCA{Fingerprint: r.Fingerprint, Certificate: r.Certificate}, wrap(err)
}

func (a queries) InsertLinkCA(ctx context.Context, ca store.LinkCA, recordedAt int64) error {
	return wrap(a.q.InsertLinkCA(ctx, db.InsertLinkCAParams{Fingerprint: ca.Fingerprint, Certificate: ca.Certificate, RecordedAt: recordedAt}))
}

func (a queries) FillLinkCACertificate(ctx context.Context, fingerprint, certificate string) (bool, error) {
	n, err := a.q.FillLinkCACertificate(ctx, db.FillLinkCACertificateParams{Certificate: certificate, Fingerprint: fingerprint})
	return n == 1, wrap(err)
}

func (a queries) SetAgentImage(ctx context.Context, i store.AgentImage) error {
	return wrap(a.q.SetAgentImage(ctx, db.SetAgentImageParams(i)))
}

func (a queries) GetAgentImage(ctx context.Context, clusterID string) (store.AgentImage, error) {
	r, err := a.q.GetAgentImage(ctx, clusterID)
	return store.AgentImage(r), wrap(err)
}

func (a queries) ListAgentImages(ctx context.Context) ([]store.AgentImage, error) {
	r, err := a.q.ListAgentImages(ctx)
	return many(r, err, func(r db.AgentImage) store.AgentImage { return store.AgentImage(r) })
}

func (a queries) InsertConfigImport(ctx context.Context, i store.ConfigImport) error {
	if err := a.q.InsertConfigImport(ctx, db.InsertConfigImportParams(i)); err != nil {
		return wrap(err)
	}
	_, err := a.q.DeleteConfigImportsBeyond(ctx, db.DeleteConfigImportsBeyondParams{ClusterID: i.ClusterID, Keep: store.ConfigImportsKept})
	return wrap(err)
}

func (a queries) GetConfigImport(ctx context.Context, clusterID, id string) (store.ConfigImport, error) {
	r, err := a.q.GetConfigImport(ctx, db.GetConfigImportParams{ClusterID: clusterID, ID: id})
	return store.ConfigImport(r), wrap(err)
}

func configImportRow(r db.ListConfigImportsRow) store.ConfigImport {
	return store.ConfigImport{ID: r.ID, ClusterID: r.ClusterID, State: r.State, Failure: r.Failure, MachineIds: r.MachineIds,
		Machines: r.Machines, RequestedByKind: r.RequestedByKind, RequestedByID: r.RequestedByID, CreatedAt: r.CreatedAt,
		ReadAt: r.ReadAt, ExpiresAt: r.ExpiresAt, SentEpoch: r.SentEpoch, Contract: r.Contract}
}

func (a queries) ListConfigImports(ctx context.Context, clusterID string) ([]store.ConfigImport, error) {
	r, err := a.q.ListConfigImports(ctx, clusterID)
	return many(r, err, configImportRow)
}

func (a queries) ListOpenConfigImports(ctx context.Context) ([]store.ConfigImport, error) {
	r, err := a.q.ListOpenConfigImports(ctx)
	return many(r, err, func(r db.ListOpenConfigImportsRow) store.ConfigImport {
		return configImportRow(db.ListConfigImportsRow(r))
	})
}

func (a queries) UpdateConfigImport(ctx context.Context, i store.ConfigImport) (bool, error) {
	return found(a.q.UpdateConfigImport(ctx, db.UpdateConfigImportParams{State: i.State, Failure: i.Failure, Machines: i.Machines,
		ReadAt: i.ReadAt, ExpiresAt: i.ExpiresAt, Reading: i.Reading, SentEpoch: i.SentEpoch, ClusterID: i.ClusterID, ID: i.ID}))
}

func (a queries) DeleteConfigImport(ctx context.Context, clusterID, id string) (bool, error) {
	return found(a.q.DeleteConfigImport(ctx, db.DeleteConfigImportParams{ClusterID: clusterID, ID: id}))
}

func (a queries) ExpireConfigImports(ctx context.Context, now int64) (int64, error) {
	n, err := a.q.ExpireConfigImports(ctx, sql.NullInt64{Int64: now, Valid: true})
	return n, wrap(err)
}

func (a queries) InsertAgentUpdate(ctx context.Context, u store.AgentUpdate) error {
	return wrap(a.q.InsertAgentUpdate(ctx, db.InsertAgentUpdateParams(u)))
}

func (a queries) GetAgentUpdate(ctx context.Context, id string) (store.AgentUpdate, error) {
	r, err := a.q.GetAgentUpdate(ctx, id)
	return store.AgentUpdate(r), wrap(err)
}

func (a queries) ListAgentUpdates(ctx context.Context, clusterID string) ([]store.AgentUpdate, error) {
	r, err := a.q.ListAgentUpdates(ctx, clusterID)
	return many(r, err, func(r db.AgentUpdate) store.AgentUpdate { return store.AgentUpdate(r) })
}

func (a queries) ListOpenAgentUpdates(ctx context.Context) ([]store.AgentUpdate, error) {
	r, err := a.q.ListOpenAgentUpdates(ctx)
	return many(r, err, func(r db.AgentUpdate) store.AgentUpdate { return store.AgentUpdate(r) })
}

func (a queries) ListOpenAgentUpdatesOfCluster(ctx context.Context, clusterID string) ([]store.AgentUpdate, error) {
	r, err := a.q.ListOpenAgentUpdatesOfCluster(ctx, clusterID)
	return many(r, err, func(r db.AgentUpdate) store.AgentUpdate { return store.AgentUpdate(r) })
}

func (a queries) UpdateAgentUpdate(ctx context.Context, u store.AgentUpdate) (bool, error) {
	return found(a.q.UpdateAgentUpdate(ctx, db.UpdateAgentUpdateParams{State: u.State, Reason: u.Reason, UpdatedAt: u.UpdatedAt,
		SentAt: u.SentAt, SentEpoch: u.SentEpoch, PatchedAt: u.PatchedAt, EndedAt: u.EndedAt, ID: u.ID}))
}

func (a queries) DeleteAgentUpdatesBeyond(ctx context.Context, clusterID string, keep int) ([]string, error) {
	ids, err := a.q.DeleteAgentUpdatesBeyond(ctx, db.DeleteAgentUpdatesBeyondParams{ClusterID: clusterID, Keep: int32(keep)})
	if ids == nil {
		ids = []string{}
	}
	return ids, wrap(err)
}

func (a queries) InsertUpgradeCheck(ctx context.Context, c store.UpgradeCheck) error {
	if err := a.q.InsertUpgradeCheck(ctx, db.InsertUpgradeCheckParams(c)); err != nil {
		return wrap(err)
	}
	_, err := a.q.DeleteUpgradeChecksBeyond(ctx, db.DeleteUpgradeChecksBeyondParams{ClusterID: c.ClusterID, Keep: store.UpgradeChecksKept})
	return wrap(err)
}

func (a queries) ListUpgradeChecks(ctx context.Context, clusterID string) ([]store.UpgradeCheck, error) {
	r, err := a.q.ListUpgradeChecks(ctx, clusterID)
	return many(r, err, func(r db.UpgradeCheck) store.UpgradeCheck { return store.UpgradeCheck(r) })
}

func (a queries) ListOpenUpgradeChecks(ctx context.Context) ([]store.UpgradeCheck, error) {
	r, err := a.q.ListOpenUpgradeChecks(ctx)
	return many(r, err, func(r db.UpgradeCheck) store.UpgradeCheck { return store.UpgradeCheck(r) })
}

func (a queries) UpdateUpgradeCheck(ctx context.Context, c store.UpgradeCheck) (bool, error) {
	return found(a.q.UpdateUpgradeCheck(ctx, db.UpdateUpgradeCheckParams{State: c.State, Failure: c.Failure, CheckedAt: c.CheckedAt,
		ExpiresAt: c.ExpiresAt, Answer: c.Answer, SentEpoch: c.SentEpoch, ClusterID: c.ClusterID, ID: c.ID}))
}

func (a queries) DeleteUpgradeCheck(ctx context.Context, clusterID, id string) (bool, error) {
	return found(a.q.DeleteUpgradeCheck(ctx, db.DeleteUpgradeCheckParams{ClusterID: clusterID, ID: id}))
}

func (a queries) ExpireUpgradeChecks(ctx context.Context, now int64) (int64, error) {
	n, err := a.q.ExpireUpgradeChecks(ctx, sql.NullInt64{Int64: now, Valid: true})
	return n, wrap(err)
}

func (a queries) InsertUpgradeRequest(ctx context.Context, r store.UpgradeRequest) error {
	return wrap(a.q.InsertUpgradeRequest(ctx, db.InsertUpgradeRequestParams(r)))
}

func (a queries) GetUpgradeRequest(ctx context.Context, id string) (store.UpgradeRequest, error) {
	r, err := a.q.GetUpgradeRequest(ctx, id)
	return store.UpgradeRequest(r), wrap(err)
}

func (a queries) ListUpgradeRequests(ctx context.Context, clusterID string) ([]store.UpgradeRequest, error) {
	r, err := a.q.ListUpgradeRequests(ctx, clusterID)
	return many(r, err, func(r db.UpgradeRequest) store.UpgradeRequest { return store.UpgradeRequest(r) })
}

func (a queries) ListUpgradeRequestHeads(ctx context.Context, clusterID string) ([]store.UpgradeRequestHead, error) {
	r, err := a.q.ListUpgradeRequestHeads(ctx, clusterID)
	return many(r, err, func(r db.ListUpgradeRequestHeadsRow) store.UpgradeRequestHead { return store.UpgradeRequestHead(r) })
}

func (a queries) ListOpenUpgradeRequestsOfCluster(ctx context.Context, clusterID string) ([]store.UpgradeRequest, error) {
	r, err := a.q.ListOpenUpgradeRequestsOfCluster(ctx, clusterID)
	return many(r, err, func(r db.UpgradeRequest) store.UpgradeRequest { return store.UpgradeRequest(r) })
}

func (a queries) LastTalosUpgradeEnd(ctx context.Context, clusterID string) (int64, error) {
	r, err := a.q.LastTalosUpgradeEnd(ctx, clusterID)
	return r.Int64, wrap(err)
}

func (a queries) ListOpenUpgradeRequests(ctx context.Context) ([]store.UpgradeRequest, error) {
	r, err := a.q.ListOpenUpgradeRequests(ctx)
	return many(r, err, func(r db.UpgradeRequest) store.UpgradeRequest { return store.UpgradeRequest(r) })
}

func (a queries) UpdateUpgradeRequest(ctx context.Context, r store.UpgradeRequest) (bool, error) {
	return found(a.q.UpdateUpgradeRequest(ctx, db.UpdateUpgradeRequestParams{State: r.State, Reason: r.Reason, CancelRequested: r.CancelRequested,
		CanceledByKind: r.CanceledByKind, CanceledByID: r.CanceledByID, UpdatedAt: r.UpdatedAt, SentAt: r.SentAt, SentEpoch: r.SentEpoch,
		StartedAt: r.StartedAt, HeardAt: r.HeardAt, EndedAt: r.EndedAt, Machines: r.Machines, ResumeAsked: r.ResumeAsked, AgentEnded: r.AgentEnded, CancelAt: r.CancelAt,
		FrozenMachines: r.FrozenMachines, Resumed: r.Resumed, TakeoverSent: r.TakeoverSent, PauseHeld: r.PauseHeld,
		Revision: r.Revision, RefusedBecause: r.RefusedBecause,
		PauseAfterEachStep: r.PauseAfterEachStep, WithoutPauses: r.WithoutPauses, NextMachine: r.NextMachine, NextPart: r.NextPart, Manifests: r.Manifests, HandedOverEpoch: r.HandedOverEpoch,
		PausedFor: r.PausedFor, PodDeletions: r.PodDeletions, ResumePicks: r.ResumePicks, PausedAt: r.PausedAt, ID: r.ID}))
}

func (a queries) ListHeldUpgradeRequestsOfCluster(ctx context.Context, clusterID string, endedSince int64) ([]store.UpgradeRequest, error) {
	r, err := a.q.ListHeldUpgradeRequestsOfCluster(ctx, db.ListHeldUpgradeRequestsOfClusterParams{ClusterID: clusterID, EndedSince: sql.NullInt64{Int64: endedSince, Valid: true}})
	return many(r, err, func(r db.UpgradeRequest) store.UpgradeRequest { return store.UpgradeRequest(r) })
}

func (a queries) DeleteUpgradeRequestsBeyond(ctx context.Context, clusterID string, keep int, heldSince int64) ([]string, error) {
	ids, err := a.q.DeleteUpgradeRequestsBeyond(ctx, db.DeleteUpgradeRequestsBeyondParams{ClusterID: clusterID, Keep: int32(keep), HeldSince: sql.NullInt64{Int64: heldSince, Valid: true}})
	if ids == nil {
		ids = []string{}
	}
	return ids, wrap(err)
}

func (a queries) SetClusterAgentUpgrades(ctx context.Context, id string, epoch int64, schematic, kubernetes, steps, drainHolds, checks bool) (bool, error) {
	return found(a.q.SetClusterAgentUpgrades(ctx, db.SetClusterAgentUpgradesParams{AgentUpgrades: epoch != 0, AgentUpgradesEpoch: epoch,
		AgentUpgradeSchematicEpoch: saidEpoch(epoch, schematic), AgentUpgradeKubernetesEpoch: saidEpoch(epoch, kubernetes),
		AgentUpgradeStepsEpoch: saidEpoch(epoch, steps), AgentUpgradeDrainHoldsEpoch: saidEpoch(epoch, steps && drainHolds),
		AgentUpgradeChecksEpoch: saidEpoch(epoch, checks), ID: id}))
}

// saidEpoch is the epoch an agent's word that comes with upgrade_requests
// (a named schematic, kind kubernetes, steps, drain holds) is bound to:
// epoch when said, 0 otherwise.
func saidEpoch(epoch int64, said bool) int64 {
	if said {
		return epoch
	}
	return 0
}

func (a queries) SetClusterAgentIntentSettings(ctx context.Context, id string, epoch int64) (bool, error) {
	return found(a.q.SetClusterAgentIntentSettings(ctx, db.SetClusterAgentIntentSettingsParams{AgentIntentSettingsEpoch: epoch, ID: id}))
}

func (a queries) SetClusterAgentIntentMatch(ctx context.Context, id string, epoch int64) (bool, error) {
	return found(a.q.SetClusterAgentIntentMatch(ctx, db.SetClusterAgentIntentMatchParams{AgentIntentMatchEpoch: epoch, ID: id}))
}

func (a queries) SetClusterAgentConfigImport(ctx context.Context, id string, epoch int64, setting string) (bool, error) {
	return found(a.q.SetClusterAgentConfigImport(ctx, db.SetClusterAgentConfigImportParams{AgentConfigImportEpoch: epoch, AgentConfigImport: setting, ID: id}))
}

func (a queries) GetClusterDescription(ctx context.Context, clusterID string) (store.ClusterDescription, error) {
	r, err := a.q.GetClusterDescription(ctx, clusterID)
	return store.ClusterDescription(r), wrap(err)
}

func (a queries) PutClusterDescription(ctx context.Context, d store.ClusterDescription) error {
	return wrap(a.q.PutClusterDescription(ctx, db.PutClusterDescriptionParams(d)))
}

func (a queries) DeleteClusterDescription(ctx context.Context, clusterID string) (bool, error) {
	return found(a.q.DeleteClusterDescription(ctx, clusterID))
}

func (a queries) NextClusterDescriptionVersion(ctx context.Context, clusterID string) (int64, error) {
	v, err := a.q.NextClusterDescriptionVersion(ctx, clusterID)
	return v, wrap(err)
}

func (a queries) GetClusterLead(ctx context.Context, clusterID string) (store.ClusterLead, error) {
	r, err := a.q.GetClusterLead(ctx, clusterID)
	return store.ClusterLead(r), wrap(err)
}

func (a queries) PutClusterLead(ctx context.Context, l store.ClusterLead) error {
	return wrap(a.q.PutClusterLead(ctx, db.PutClusterLeadParams(l)))
}
