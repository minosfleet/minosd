//go:build devserver

package main

// Upgrade requests of the invented fleet. There is no agent here: these
// stand in for its Hello saying it runs upgrade requests and for its
// reports of the newest unfinished request of a cluster, so that every
// state of an upgrade's page can be shown and tested in a browser (dev.go
// has the path).

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// upgradeSteps are what an agent can report of an upgrade request, by the
// name a test asks for.
var upgradeSteps = []string{"take", "run", "pause", "step", "done", "rollback", "stop"}

// reportUpgrade reports one step of the cluster's newest unfinished
// upgrade request over its machines, control planes first.
func reportUpgrade(srv *memory.Server, clusterID, step string, now time.Time) error {
	ctx := context.Background()
	r, err := openUpgrade(ctx, srv, clusterID)
	if err != nil {
		return err
	}
	all, err := rolloutOf(ctx, srv, clusterID)
	if err != nil {
		return err
	}
	at := func(s int) *time.Time { t := now.Add(time.Duration(s) * time.Second); return &t }
	// The machines of the request in the agent's order, and those not chosen.
	var ms, other []server.MachineUpgradeProgress
	for _, a := range all {
		m := server.MachineUpgradeProgress{Machine: a.Machine, ControlPlane: a.ControlPlane, State: server.MachineUpgradePending}
		if r.MachineIds != nil && !slices.Contains(*r.MachineIds, memory.MachineID(clusterID, a.Machine)) {
			m.State = server.MachineUpgradeNotChosen
			other = append(other, m)
			continue
		}
		ms = append(ms, m)
	}
	from, err := versionsOf(ctx, srv, clusterID)
	if err != nil {
		return err
	}
	set := func(i int, st server.MachineUpgradeState, reason string, start, end int) {
		if i >= len(ms) {
			return
		}
		ms[i].State, ms[i].StartedAt = st, at(start)
		if v, ok := from[ms[i].Machine]; ok {
			ms[i].FromVersion = &v
		}
		if reason != "" {
			ms[i].Reason = &reason
		}
		if end != 0 {
			ms[i].EndedAt = at(end)
		}
	}
	rest := func(from int, st server.MachineUpgradeState, reason string) {
		for i := from; i < len(ms); i++ {
			ms[i].State = st
			if reason != "" {
				ms[i].Reason = &reason
			}
		}
	}
	out := func() []server.MachineUpgradeProgress { return append(ms, other...) }
	switch step {
	case "take":
		set(0, server.MachineUpgradeInstalling, "", -20, 0)
		return srv.ReportUpgrade(r.Id, memory.UpgradePhaseRunning, "", out())
	case "run":
		// The agent runs on the first control plane, with no standby ready:
		// that machine is put off, after every other one.
		if len(ms) > 2 {
			ms = append(ms[1:], ms[0])
			ms[len(ms)-1].PutOff = ptr(true)
		}
		set(0, server.MachineUpgradeDone, "", -400, -160)
		set(1, server.MachineUpgradeRebooting, "", -150, 0)
		return srv.ReportUpgrade(r.Id, memory.UpgradePhaseRunning, "", out())
	case "pause":
		// Every control plane and the first worker done.
		k := 0
		for i, m := range ms {
			if m.ControlPlane || k == 0 {
				if !m.ControlPlane {
					k++
				}
				set(i, server.MachineUpgradeDone, "", -900+i*240, -700+i*240)
			}
		}
		return srv.ReportUpgrade(r.Id, memory.UpgradePhasePaused, "", out())
	case "step":
		// Step mode: the first machine done, paused before the next one;
		// for Kubernetes before a worker's kubelet or a control plane
		// whole.
		set(0, server.MachineUpgradeDone, "", -400, -160)
		if len(ms) < 2 {
			return devError("a pause between steps needs two machines")
		}
		next := server.UpgradeStep{Machine: ms[1].Machine, Part: server.UpgradeStepMachine}
		if r.Kind == server.UpgradeKindKubernetes && !ms[1].ControlPlane {
			next.Part = server.UpgradeStepKubelet
		}
		return srv.ReportUpgradeStep(r.Id, memory.UpgradePhasePaused, "", out(), &next)
	case "done":
		for i := range ms {
			set(i, server.MachineUpgradeDone, "", -900+i*200, -720+i*200)
		}
		if r.Kind == server.UpgradeKindKubernetes {
			// A Kubernetes request is done only with its manifests synced.
			if err := srv.ReportUpgrade(r.Id, memory.UpgradePhaseRunning, "", out()); err != nil {
				return err
			}
			cp := ms[0].Machine
			if err := srv.ReportUpgradeManifests(r.Id, server.UpgradeManifestsStep{State: server.ManifestsSyncDone, Machine: &cp, StartedAt: at(-60), EndedAt: at(-20)}); err != nil {
				return err
			}
		}
		return srv.ReportUpgrade(r.Id, memory.UpgradePhaseEnded, "", out())
	case "rollback":
		set(0, server.MachineUpgradeDone, "", -600, -360)
		set(1, server.MachineUpgradeRolledBackByTalos, "rolledBackByTalos", -350, -20)
		rest(2, server.MachineUpgradeSkipped, "halted")
		return srv.ReportUpgrade(r.Id, memory.UpgradePhaseEnded, server.UpgradeReasonRolledBackByTalos, out())
	case "stop":
		// Asked to stop while the second machine was installed: it is left
		// installed and not rebooted.
		set(0, server.MachineUpgradeDone, "", -600, -360)
		set(1, server.MachineUpgradeInstalledNotRebooted, "canceled", -350, -20)
		rest(2, server.MachineUpgradeSkipped, "canceled")
		return srv.ReportUpgrade(r.Id, memory.UpgradePhaseEnded, server.UpgradeReasonCanceled, out())
	}
	return devError(fmt.Sprintf("no step %q (%s)", step, strings.Join(upgradeSteps, ", ")))
}

// openUpgrade is the cluster's newest upgrade request that has not ended.
func openUpgrade(ctx context.Context, srv *memory.Server, clusterID string) (server.UpgradeRequest, error) {
	resp, err := srv.ListUpgradeRequests(ctx, server.ListUpgradeRequestsRequestObject{ClusterId: clusterID, Params: server.ListUpgradeRequestsParams{
		State: &[]server.UpgradeRequestState{server.UpgradePending, server.UpgradeSent, server.UpgradeRunning, server.UpgradePaused},
	}})
	if err != nil {
		return server.UpgradeRequest{}, err
	}
	page, ok := resp.(server.ListUpgradeRequests200JSONResponse)
	if !ok || len(page.Items) == 0 {
		return server.UpgradeRequest{}, devError("no unfinished upgrade request of " + clusterID)
	}
	return page.Items[0], nil
}

// versionsOf is the Talos version of each machine of the cluster, by its
// first address.
func versionsOf(ctx context.Context, srv *memory.Server, clusterID string) (map[string]string, error) {
	resp, err := srv.ListMachines(ctx, server.ListMachinesRequestObject{Params: server.ListMachinesParams{ClusterId: &[]string{clusterID}, PageSize: ptr(server.PageParamsPageSize(200))}})
	if err != nil {
		return nil, err
	}
	page, ok := resp.(server.ListMachines200JSONResponse)
	if !ok {
		return nil, errNoCluster
	}
	out := map[string]string{}
	for _, m := range page.Items {
		if len(m.Addresses) > 0 {
			out[m.Addresses[0]] = m.Versions.Talos
		}
	}
	return out, nil
}

// seedUpgrades has prod-us-gw's agent say that it runs upgrade requests,
// of Kubernetes too and in steps, as the manage agent of this release does,
// and gives the cluster one upgrade that Talos rolled back on its second
// control plane: its machines still run the version they ran.
func seedUpgrades(srv *memory.Server, now time.Time) error {
	ctx := context.Background()
	ids, err := clusterIDs(ctx, srv, "prod-us-gw")
	if err != nil {
		return err
	}
	id := ids[0]
	if err := srv.SetAgentUpgradesSteps(id); err != nil {
		return err
	}
	resp, err := srv.CreateUpgradeRequest(ctx, server.CreateUpgradeRequestRequestObject{ClusterId: id, Body: &server.UpgradeRequestCreate{Kind: server.UpgradeKindTalos, ToVersion: "v1.14.7"}})
	if err != nil {
		return err
	}
	if _, ok := resp.(server.CreateUpgradeRequest201JSONResponse); !ok {
		return fmt.Errorf("upgrade request of %s: %T %+v", id, resp, resp)
	}
	for _, s := range []string{"take", "rollback"} {
		if err := reportUpgrade(srv, id, s, now); err != nil {
			return fmt.Errorf("seed upgrade %s: %w", s, err)
		}
	}
	return nil
}

// answerCheck answers the cluster's newest open check of an upgrade as its
// agent would: found, with an API and a flag of a worker the version
// removes and what the manifests' sync would write; signature, with an
// image whose signature did not verify; or clean.
func answerCheck(srv *memory.Server, clusterID, what string) error {
	ctx := context.Background()
	resp, err := srv.ListUpgradeChecks(ctx, server.ListUpgradeChecksRequestObject{ClusterId: clusterID})
	if err != nil {
		return err
	}
	page, ok := resp.(server.ListUpgradeChecks200JSONResponse)
	if !ok || len(page.Items) == 0 {
		return devError("no check of an upgrade of " + clusterID)
	}
	a := server.UpgradeCheckRequest{ManifestsRead: true}
	switch what {
	case "clean":
	case "signature":
		a.RefusedBecause, a.ManifestsRead = ptr("imageSignatureInvalid"), false
	case "found":
		machines, err := srv.ListMachines(ctx, server.ListMachinesRequestObject{Params: server.ListMachinesParams{ClusterId: &[]string{clusterID}, PageSize: ptr(server.PageParamsPageSize(200))}})
		if err != nil {
			return err
		}
		list, ok := machines.(server.ListMachines200JSONResponse)
		if !ok {
			return errNoCluster
		}
		flag := server.UpgradeFinding{Name: "flag/kubelet/event-storage-age-limit", Kind: server.UpgradeFindingFlag, Component: ptr("kubelet"), Value: "event-storage-age-limit"}
		for _, m := range list.Items {
			if m.Role == server.Worker && len(m.Addresses) > 0 && len(flag.Machines) < 2 {
				flag.Machines = append(flag.Machines, server.UpgradeFindingMachine{Machine: m.Addresses[0], MachineId: ptr(m.Id)})
			}
		}
		a.Findings = []server.UpgradeFinding{
			{Name: "api//podgroups.v1alpha2.scheduling.k8s.io", Kind: server.UpgradeFindingApi, Value: "podgroups.v1alpha2.scheduling.k8s.io", Machines: []server.UpgradeFindingMachine{}, Objects: ptr(int32(3))},
			flag,
		}
		a.Manifests = []server.ManifestChange{
			{Action: server.ManifestChangeChange, Group: ptr("apps"), Kind: "DaemonSet", Namespace: ptr("kube-system"), Name: ptr("kube-proxy")},
			{Action: server.ManifestChangeChange, Kind: "ConfigMap", Namespace: ptr("kube-system"), Name: ptr("cilium-config")},
			{Action: server.ManifestChangeCreate, Kind: "Secret", Namespace: ptr("kube-system")},
		}
	default:
		return devError("a check is answered found, signature or clean")
	}
	return srv.AnswerUpgradeCheck(page.Items[0].Id, a)
}
