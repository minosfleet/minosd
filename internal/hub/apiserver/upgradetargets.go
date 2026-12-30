package apiserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// The upgrade targets of a cluster: the Talos versions of the hub's list
// (the image factory's, or a file's), or the Kubernetes versions of the
// release markers (or a file's), with the checks the hub makes of each from
// what it holds: the cluster's view and its own records. Nothing is asked
// of the cluster, and nothing is stored.

// GetUpgradeTargets reads the versions an upgrade request of a kind may
// name for a cluster, with the hub's checks of each.
func (s *Server) GetUpgradeTargets(ctx context.Context, req server.GetUpgradeTargetsRequestObject) (resp server.GetUpgradeTargetsResponseObject, err error) {
	kind := server.UpgradeKindTalos
	if req.Params.Kind != nil {
		kind = *req.Params.Kind
	}
	if kind != server.UpgradeKindTalos && kind != server.UpgradeKindKubernetes {
		return server.GetUpgradeTargets400ApplicationProblemPlusJSONResponse(problem(400, "kind is not one this hub knows: talos or kubernetes")), nil
	}
	var c upgradetargets.Cluster
	found := false
	now := s.now()
	err = s.store.Read(ctx, func(q store.Queries) error {
		var err error
		c, found, err = s.targetsCluster(ctx, q, req.ClusterId, now)
		if err != nil || !found {
			return err
		}
		if c.UpgradeOpen, err = openUpgrade(ctx, q, req.ClusterId, now, s.upgradeNotTaken(), s.applyLostAfter()); err != nil {
			return err
		}
		if c.ApplyOpen, err = openApply(ctx, q, req.ClusterId, now, s.applyLostAfter()); err != nil {
			return err
		}
		c.AgentUpdateOpen, err = openAgentUpdate(ctx, q, req.ClusterId, now, s.agentUpdateLost())
		return err
	})
	if err != nil {
		return nil, err
	}
	if !found {
		return server.GetUpgradeTargets404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	if kind == server.UpgradeKindKubernetes {
		return s.kubernetesTargets(ctx, req.ClusterId, c)
	}
	// The list is read outside the store's transaction: it may wait for the
	// factory.
	if s.versions == nil {
		return noVersionList("this hub has no list of Talos versions: give it talos-factory-url or talos-versions-file", server.VersionListNoSource), nil
	}
	// The source logs its own failures, once each.
	list, err := s.versions.Versions(ctx)
	switch {
	case err != nil && ctx.Err() != nil:
		// The caller went away while the factory was read: the read goes
		// on for the next caller.
		return nil, ctx.Err()
	case err != nil:
		return noVersionList("the hub could not read its list of Talos versions and holds no earlier copy: try again later, or give the hub talos-versions-file", server.VersionListUnreadable), nil
	}
	return server.GetUpgradeTargets200JSONResponse(upgradetargets.Answer(req.ClusterId, list, c)), nil
}

// kubernetesTargets answers the read of kind kubernetes: the markers of the
// two minors the cluster's lowest Kubernetes names are read outside the
// store's transaction; none when no version is known.
func (s *Server) kubernetesTargets(ctx context.Context, clusterID string, c upgradetargets.Cluster) (server.GetUpgradeTargetsResponseObject, error) {
	if s.kubeVersions == nil {
		return noVersionList("this hub has no list of Kubernetes versions: give it kubernetes-release-url, or a kubernetes list in talos-versions-file", server.VersionListNoSource), nil
	}
	minors := upgradetargets.KubernetesMinors(c)
	if len(minors) == 0 {
		// Nothing to offer, and nothing is asked of the source.
		return server.GetUpgradeTargets200JSONResponse(upgradetargets.KubernetesAnswer(clusterID, upgradetargets.List{Source: upgradetargets.SourceOf(s.kubeVersions), ListedAt: s.now()}, c)), nil
	}
	list, err := s.kubeVersions.KubernetesVersions(ctx, minors)
	switch {
	case err != nil && ctx.Err() != nil:
		return nil, ctx.Err()
	case errors.Is(err, upgradetargets.ErrNoKubernetesList):
		return noVersionList("this hub's talos-versions-file holds no list of Kubernetes versions: add one (\"kubernetes\": [...])", server.VersionListNoSource), nil
	case err != nil:
		return noVersionList("the hub could not read the Kubernetes release markers it needs and holds no earlier copy: try again later, or give the hub a kubernetes list in talos-versions-file", server.VersionListUnreadable), nil
	}
	return server.GetUpgradeTargets200JSONResponse(upgradetargets.KubernetesAnswer(clusterID, list, c)), nil
}

// targetsCluster reads what the checks of upgrade targets, and the rules of
// a request of kind kubernetes, judge a cluster by: its view, its setting
// and the words of its agent. found is false when there is no such cluster.
// The open requests are left to the caller.
func (s *Server) targetsCluster(ctx context.Context, q store.Queries, clusterID string, now time.Time) (c upgradetargets.Cluster, found bool, err error) {
	row, err := q.GetCluster(ctx, clusterID)
	if errors.Is(err, store.ErrNotFound) {
		return c, false, nil
	}
	if err != nil {
		return c, false, err
	}
	c = upgradetargets.Cluster{ApplyOnRequest: row.ApplySetting == store.ApplyOnRequest, Manage: row.AgentMode == store.AgentManage}
	if c.RunsUpgrades, err = runsUpgrades(ctx, q, row); err != nil {
		return c, true, err
	}
	c.RunsKubernetes = c.RunsUpgrades && row.AgentUpgradeKubernetesEpoch == row.AgentUpgradesEpoch
	c.Checks = c.RunsUpgrades && answersChecks(row)
	if c.ContainerForm, err = containerForm(ctx, q, clusterID); err != nil {
		return c, true, err
	}
	// The checks judge the view only while the agent reports.
	var lastSeen sql.NullInt64
	o, err := q.GetClusterObserved(ctx, clusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return c, true, err
	default:
		lastSeen = o.LastSeenAt
		if o.Observed.Valid {
			var observed server.ClusterObserved
			if err := json.Unmarshal([]byte(o.Observed.String), &observed); err != nil {
				return c, true, fmt.Errorf("observed state of cluster %s: %w", clusterID, err)
			}
			c.ObservedAt = observed.ObservedAt
		}
	}
	c.ViewCurrent = AttachmentState(row.AttachmentState, lastSeen, now, s.stale, s.silence) == server.AttachmentStateConnected
	ended, err := q.LastTalosUpgradeEnd(ctx, clusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return c, true, err
	default:
		c.TalosUpgradeEnded = store.Time(ended)
	}
	machines, err := q.ListClusterMachines(ctx, clusterID)
	if err != nil {
		return c, true, err
	}
	for _, m := range machines {
		var v server.Machine
		if err := json.Unmarshal([]byte(m.Doc), &v); err != nil {
			return c, true, fmt.Errorf("machine %s: %w", m.ID, err)
		}
		um := upgradetargets.Machine{ID: v.Id, ControlPlane: v.Role == server.Controlplane, Talos: v.Versions.Talos}
		if v.Versions.Kubelet != nil {
			um.Kubelet = *v.Versions.Kubelet
		}
		c.Machines = append(c.Machines, um)
	}
	doc, err := q.GetClusterHealth(ctx, clusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return c, true, err
	default:
		var h server.ClusterHealth
		if err := json.Unmarshal([]byte(doc.Doc), &h); err != nil {
			return c, true, fmt.Errorf("health of cluster %s: %w", clusterID, err)
		}
		c.Etcd = h.EtcdMembers
	}
	comps, err := q.GetClusterComponents(ctx, clusterID)
	switch {
	case errors.Is(err, store.ErrNotFound):
	case err != nil:
		return c, true, err
	default:
		var cc storedComponents
		if err := json.Unmarshal([]byte(comps.Doc), &cc); err != nil {
			return c, true, fmt.Errorf("components of cluster %s: %w", clusterID, err)
		}
		c.ControlPlaneVersions, c.ComponentsKnown = upgradetargets.ControlPlaneVersionsOf(cc.ClusterComponents)
		// Only a session whose Hello said that a held drain pauses sends
		// the holds; of any other, none in the view says nothing.
		if cc.Holds != nil && (cc.Holds.Read || cc.Holds.Unread) && cc.Holds.Epoch != 0 && c.RunsUpgrades && row.AgentUpgradeDrainHoldsEpoch == row.AgentUpgradesEpoch && cc.Holds.Epoch == row.AgentUpgradeDrainHoldsEpoch {
			c.HoldsReported, c.HoldsUnread, c.Holds = true, cc.Holds.Unread, cc.Holds.Machines
		}
		// Pinned pods count only of the session that runs the upgrades: a
		// manage agent's, which reads them when its hub takes them.
		if cc.Pinned != nil && (cc.Pinned.Read || cc.Pinned.Unread) && cc.Pinned.Epoch != 0 && c.RunsUpgrades && cc.Pinned.Epoch == row.AgentUpgradesEpoch {
			c.PinnedReported, c.PinnedUnread, c.PinnedDenied, c.Pinned = true, cc.Pinned.Unread, cc.Pinned.Denied, cc.Pinned.Machines
		}
	}
	return c, true, nil
}

// openApply says that the cluster has an apply request that has not ended
// at now, as a read shows it.
func openApply(ctx context.Context, q store.Queries, clusterID string, now time.Time, lost time.Duration) (bool, error) {
	rows, err := q.ListOpenApplyRequestsOfCluster(ctx, clusterID)
	if err != nil {
		return false, err
	}
	for _, r := range rows {
		if state, _, _, _ := applyDue(r, now, lost); !applyFinal(state) {
			return true, nil
		}
	}
	return false, nil
}

// noVersionList is the 502 of a hub without a list of Talos versions.
func noVersionList(detail string, why server.VersionListUnavailable) server.GetUpgradeTargets502ApplicationProblemPlusJSONResponse {
	p := problem(502, detail)
	return server.GetUpgradeTargets502ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, VersionList: why}
}
