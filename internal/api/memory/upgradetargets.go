package memory

import (
	"context"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/upgradetargets"
)

// TalosVersions is the list of Talos versions this server's upgrade targets
// offer, as an operator's file would give it: there is no factory here.
// The hub of the conformance test is given the same list.
var TalosVersions = upgradetargets.List{
	Versions: []string{"v1.15.1", "v1.14.8", "v1.14.7", "v1.13.13", "v1.13.12", "v1.12.12"},
	Source:   server.TalosVersionSourceFile,
	ListedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
}

// GetUpgradeTargets reads the Talos versions an upgrade request may name
// for a cluster, with the checks of each, from the same rules as the hub.
func (s *Server) GetUpgradeTargets(ctx context.Context, req server.GetUpgradeTargetsRequestObject) (server.GetUpgradeTargetsResponseObject, error) {
	s.mu.Lock()
	cl, ok := s.clusters[req.ClusterId]
	if !ok {
		s.mu.Unlock()
		return server.GetUpgradeTargets404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	c := upgradetargets.Cluster{
		ViewCurrent:    cl.Attachment.State == server.AttachmentStateConnected,
		ApplyOnRequest: applySettingOf(cl) == server.OnRequest,
		Manage:         cl.Attachment.Mode == server.Manage,
		RunsUpgrades:   s.agentUpgrades[req.ClusterId] && cl.Attachment.Mode == server.Manage,
		UpgradeOpen:    s.openUpgradeOf(req.ClusterId),
	}
	for _, m := range s.machines {
		if m.ClusterId != req.ClusterId {
			continue
		}
		um := upgradetargets.Machine{ControlPlane: m.Role == server.Controlplane, Talos: m.Versions.Talos}
		if m.Versions.Kubelet != nil {
			um.Kubelet = *m.Versions.Kubelet
		}
		c.Machines = append(c.Machines, um)
	}
	if h, ok := s.health[req.ClusterId]; ok {
		c.Etcd = clone(h.EtcdMembers)
	}
	for _, r := range s.applyRequests {
		if r.ClusterId == req.ClusterId && !applyFinal(r.State) {
			c.ApplyOpen = true
		}
	}
	for _, u := range s.agentUpdates {
		if u.ClusterId == req.ClusterId && !agentUpdateFinal(u.State) {
			c.AgentUpdateOpen = true
		}
	}
	if cl.Observed != nil {
		c.ObservedAt = cl.Observed.ObservedAt
	}
	src := s.talosVersions
	s.mu.Unlock()

	list, err := src.Versions(ctx)
	if err != nil {
		p := problem(502, "the server could not read its list of Talos versions")
		return server.GetUpgradeTargets502ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, VersionList: server.VersionListUnreadable}, nil
	}
	return server.GetUpgradeTargets200JSONResponse(upgradetargets.Answer(req.ClusterId, list, c)), nil
}
