package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// The upgrade targets of a cluster: the Talos versions of the hub's list
// (the image factory's, or a file's) with the checks the hub makes of each
// from what it holds: the cluster's view and its own records. Nothing is
// asked of the cluster, and nothing is stored.

// GetUpgradeTargets reads the Talos versions an upgrade request may name for
// a cluster, with the hub's checks of each.
func (s *Server) GetUpgradeTargets(ctx context.Context, req server.GetUpgradeTargetsRequestObject) (resp server.GetUpgradeTargetsResponseObject, err error) {
	var c upgradetargets.Cluster
	found := false
	now := s.now()
	err = s.store.Read(ctx, func(q store.Queries) error {
		row, err := q.GetCluster(ctx, req.ClusterId)
		if errors.Is(err, store.ErrNotFound) {
			return nil
		}
		if err != nil {
			return err
		}
		found = true
		c = upgradetargets.Cluster{ApplyOnRequest: row.ApplySetting == store.ApplyOnRequest, Manage: row.AgentMode == store.AgentManage}
		if c.RunsUpgrades, err = runsUpgrades(ctx, q, row); err != nil {
			return err
		}
		machines, err := q.ListClusterMachines(ctx, req.ClusterId)
		if err != nil {
			return err
		}
		for _, m := range machines {
			var v server.Machine
			if err := json.Unmarshal([]byte(m.Doc), &v); err != nil {
				return fmt.Errorf("machine %s: %w", m.ID, err)
			}
			um := upgradetargets.Machine{ControlPlane: v.Role == server.Controlplane, Talos: v.Versions.Talos}
			if v.Versions.Kubelet != nil {
				um.Kubelet = *v.Versions.Kubelet
			}
			c.Machines = append(c.Machines, um)
		}
		doc, err := q.GetClusterHealth(ctx, req.ClusterId)
		switch {
		case errors.Is(err, store.ErrNotFound):
		case err != nil:
			return err
		default:
			var h server.ClusterHealth
			if err := json.Unmarshal([]byte(doc.Doc), &h); err != nil {
				return fmt.Errorf("health of cluster %s: %w", req.ClusterId, err)
			}
			c.Etcd = h.EtcdMembers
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
	// The list is read outside the store's transaction: it may wait for the
	// factory.
	if s.versions == nil {
		return server.GetUpgradeTargets502ApplicationProblemPlusJSONResponse(problem(502, "this hub has no list of Talos versions: give it talos-factory-url or talos-versions-file")), nil
	}
	list, err := s.versions.Versions(ctx)
	if err != nil {
		s.log.WarnContext(ctx, "the list of Talos versions could not be read", "error", err.Error())
		return server.GetUpgradeTargets502ApplicationProblemPlusJSONResponse(problem(502, "the hub could not read its list of Talos versions and holds no earlier copy: try again later, or give the hub talos-versions-file")), nil
	}
	return server.GetUpgradeTargets200JSONResponse(upgradetargets.Answer(req.ClusterId, list, c)), nil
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
