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

// KubernetesVersions is the list of Kubernetes versions this server's
// upgrade targets of kind kubernetes offer, as an operator's file would
// give it. The hub of the conformance test is given the same list.
var KubernetesVersions = upgradetargets.List{
	Versions: []string{"v1.38.1", "v1.37.3", "v1.37.2", "v1.36.7", "v1.35.11", "v1.35.2", "v1.34.9"},
	Source:   server.TalosVersionSourceFile,
	ListedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC),
}

// GetUpgradeTargets reads the versions an upgrade request of a kind may
// name for a cluster, with the checks of each, from the same rules as the
// hub.
func (s *Server) GetUpgradeTargets(ctx context.Context, req server.GetUpgradeTargetsRequestObject) (server.GetUpgradeTargetsResponseObject, error) {
	kind := server.UpgradeKindTalos
	if req.Params.Kind != nil {
		kind = *req.Params.Kind
	}
	if kind != server.UpgradeKindTalos && kind != server.UpgradeKindKubernetes {
		return server.GetUpgradeTargets400ApplicationProblemPlusJSONResponse(problem(400, "kind is not one this server knows: talos or kubernetes")), nil
	}
	s.mu.Lock()
	cl, ok := s.clusters[req.ClusterId]
	if !ok {
		s.mu.Unlock()
		return server.GetUpgradeTargets404ApplicationProblemPlusJSONResponse(problem(404, "no such cluster")), nil
	}
	c := s.targetsClusterOf(req.ClusterId, cl)
	c.UpgradeOpen = s.openUpgradeOf(req.ClusterId)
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
	src, kube := s.talosVersions, s.kubeVersions
	s.mu.Unlock()

	unreadable := func(what string) server.GetUpgradeTargetsResponseObject {
		p := problem(502, "the server could not read its list of "+what+" versions")
		return server.GetUpgradeTargets502ApplicationProblemPlusJSONResponse{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, VersionList: server.VersionListUnreadable}
	}
	if kind == server.UpgradeKindKubernetes {
		minors := upgradetargets.KubernetesMinors(c)
		if len(minors) == 0 {
			return server.GetUpgradeTargets200JSONResponse(upgradetargets.KubernetesAnswer(req.ClusterId, upgradetargets.List{Source: upgradetargets.SourceOf(kube), ListedAt: s.now()}, c)), nil
		}
		list, err := kube.KubernetesVersions(ctx, minors)
		if err != nil {
			return unreadable("Kubernetes"), nil
		}
		return server.GetUpgradeTargets200JSONResponse(upgradetargets.KubernetesAnswer(req.ClusterId, list, c)), nil
	}
	list, err := src.Versions(ctx)
	if err != nil {
		return unreadable("Talos"), nil
	}
	return server.GetUpgradeTargets200JSONResponse(upgradetargets.Answer(req.ClusterId, list, c)), nil
}

// targetsClusterOf is what the checks of upgrade targets and the rules of a
// request of kind kubernetes judge the cluster cl by; the open requests are
// left to the caller. s.mu is held.
func (s *Server) targetsClusterOf(clusterID string, cl *server.Cluster) upgradetargets.Cluster {
	runs := s.agentUpgrades[clusterID] && cl.Attachment.Mode == server.Manage
	c := upgradetargets.Cluster{
		ViewCurrent:    cl.Attachment.State == server.AttachmentStateConnected,
		ApplyOnRequest: applySettingOf(cl) == server.OnRequest,
		Manage:         cl.Attachment.Mode == server.Manage,
		RunsUpgrades:   runs,
		RunsKubernetes: runs && s.agentKubernetes[clusterID],
		Checks:         runs && s.agentChecks[clusterID],
	}
	for _, m := range s.machines {
		if m.ClusterId != clusterID {
			continue
		}
		um := upgradetargets.Machine{ID: m.Id, ControlPlane: m.Role == server.Controlplane, Talos: m.Versions.Talos}
		if m.Versions.Kubelet != nil {
			um.Kubelet = *m.Versions.Kubelet
		}
		c.Machines = append(c.Machines, um)
	}
	if h, ok := s.health[clusterID]; ok {
		c.Etcd = clone(h.EtcdMembers)
	}
	if cc, ok := s.components[clusterID]; ok && cc != nil {
		c.ControlPlaneVersions, c.ComponentsKnown = upgradetargets.ControlPlaneVersionsOf(*cc)
	}
	if cl.Observed != nil {
		c.ObservedAt = cl.Observed.ObservedAt
	}
	for _, r := range s.upgradeRequests {
		if r.ClusterId == clusterID && r.Kind == server.UpgradeKindTalos && r.StartedAt != nil && r.EndedAt != nil && r.EndedAt.After(c.TalosUpgradeEnded) {
			c.TalosUpgradeEnded = *r.EndedAt
		}
	}
	return c
}
