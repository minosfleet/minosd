//go:build devserver

package main

// Apply requests of the invented fleet. There is no agent here: these
// stand in for the mode an agent says and for what it reports of the
// newest unfinished request of a cluster, so that every state of applying
// can be shown and tested in a browser (dev.go has the paths).

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/api/memory"
	"github.com/minosfleet/minosd/internal/api/server"
)

// applySteps are what an agent can report of a request, by the name a
// test asks for.
var applySteps = []string{"take", "run", "stop", "done", "fail", "refuse", "unsure", "lost", "nottaken"}

// reportApply reports one step of the cluster's newest unfinished request
// over the cluster's machines, control planes first.
func reportApply(srv *memory.Server, clusterID, step string, now time.Time) error {
	ctx := context.Background()
	id, err := openRequest(ctx, srv, clusterID)
	if err != nil {
		return err
	}
	ms, err := rolloutOf(ctx, srv, clusterID)
	if err != nil {
		return err
	}
	at := func(s int) *time.Time { t := now.Add(time.Duration(s) * time.Second); return &t }
	set := func(i int, st server.MachineApplyState, reason server.MachineApplyReason, from, to int) {
		if i >= len(ms) {
			return
		}
		ms[i].State, ms[i].StartedAt = st, at(from)
		if reason != "" {
			ms[i].Reason = &reason
		}
		if to != 0 {
			ms[i].EndedAt = at(to)
		}
	}
	rest := func(from int, st server.MachineApplyState, reason server.MachineApplyReason) {
		for i := from; i < len(ms); i++ {
			ms[i].State = st
			if reason != "" {
				ms[i].Reason = &reason
			}
		}
	}
	reason := func(r server.ApplyRequestReason) *server.ApplyRequestReason { return &r }
	// logOf gives a machine the log an agent of this version reports: the
	// steps of a confirmed machine, or of one whose checks after the try
	// failed (kubelet NotReady) and that Talos took back. A machine of the
	// "lost" step keeps none, as from an older agent.
	logOf := func(i, from int, failed bool) {
		if i >= len(ms) {
			return
		}
		step := func(k server.ApplyStepKind, o server.ApplyStepOutcome, s int) server.MachineApplyStep {
			return server.MachineApplyStep{Step: k, Outcome: o, At: *at(from + s)}
		}
		sec := func(v int32) *int32 { return &v }
		paths := []server.ApplyStepPath{{Document: "v1alpha1", Path: "machine.nodeLabels.zone"}}
		log := []server.MachineApplyStep{
			step(server.ApplyStepPlanned, server.ApplyStepDone, -2),
			step(server.ApplyStepChecksBefore, server.ApplyStepDone, 0),
			step(server.ApplyStepReadConfig, server.ApplyStepDone, 0),
			step(server.ApplyStepBuilt, server.ApplyStepDone, 0),
			step(server.ApplyStepReadAgain, server.ApplyStepDone, 1),
			step(server.ApplyStepSentTry, server.ApplyStepDone, 1),
			step(server.ApplyStepSettled, server.ApplyStepDone, 81),
		}
		log[3].Paths = &paths
		log[5].Seconds, log[6].Seconds = sec(150), sec(80)
		if failed {
			gate, why, addr := server.ApplyGateKubeletNotReady, server.MachineApplyReasonGatesFailed, ms[i].Machine
			after := step(server.ApplyStepChecksAfter, server.ApplyStepFailed, 121)
			after.Gate, after.GateMachine, after.Reason = &gate, &addr, &why
			back := step(server.ApplyStepRolledBack, server.ApplyStepDone, 170)
			back.Reason = &why
			log = append(log, after, back)
		} else {
			log = append(log, step(server.ApplyStepChecksAfter, server.ApplyStepDone, 96), step(server.ApplyStepKept, server.ApplyStepDone, 97))
		}
		ms[i].Steps = &log
	}
	switch step {
	case "take":
		return srv.ReportApply(id, server.ApplySent, nil, nil)
	case "run":
		set(0, server.MachineApplyConfirmed, "", -100, -20)
		set(1, server.MachineApplyApplying, "", -18, 0)
		return srv.ReportApply(id, server.ApplyRunning, nil, ms)
	case "stop":
		set(0, server.MachineApplyConfirmed, "", -100, -20)
		set(1, server.MachineApplyRolledBack, server.MachineApplyReasonCanceled, -18, -1)
		rest(2, server.MachineApplySkipped, server.MachineApplyReasonCanceled)
		return srv.ReportApply(id, server.ApplyCanceled, reason(server.ApplyReasonCanceled), ms)
	case "done":
		for i := range ms {
			set(i, server.MachineApplyConfirmed, "", -100+i*3, -98+i*3)
		}
		set(len(ms)-1, server.MachineApplyRefused, server.MachineApplyReasonNoChange, -2, -1)
		return srv.ReportApply(id, server.ApplyDone, nil, ms)
	case "fail":
		set(0, server.MachineApplyConfirmed, "", -100, -20)
		set(1, server.MachineApplyRolledBack, server.MachineApplyReasonGatesFailed, -18, -1)
		rest(2, server.MachineApplySkipped, server.MachineApplyReasonHalted)
		logOf(0, -200, false)
		logOf(1, -190, true)
		return srv.ReportApply(id, server.ApplyFailed, reason(server.ApplyReasonMachineNotConfirmed), ms)
	case "refuse":
		set(0, server.MachineApplyRefused, server.MachineApplyReasonFieldNotLive, -3, -2)
		rest(1, server.MachineApplySkipped, server.MachineApplyReasonHalted)
		return srv.ReportApply(id, server.ApplyFailed, reason(server.ApplyReasonMachineNotConfirmed), ms)
	case "unsure":
		set(0, server.MachineApplyConfirmed, "", -100, -20)
		set(1, server.MachineApplyFailed, server.MachineApplyReasonRollbackNotSeen, -18, -1)
		rest(2, server.MachineApplySkipped, server.MachineApplyReasonHalted)
		return srv.ReportApply(id, server.ApplyFailed, reason(server.ApplyReasonMachineNotConfirmed), ms)
	case "lost":
		set(0, server.MachineApplyConfirmed, "", -700, -620)
		set(1, server.MachineApplyApplying, "", -618, 0)
		return srv.ReportApply(id, server.ApplyFailed, reason(server.ApplyReasonAgentLost), ms)
	case "nottaken":
		return srv.ReportApply(id, server.ApplyFailed, reason(server.ApplyReasonNotTaken), nil)
	}
	return devError(fmt.Sprintf("no step %q (%s)", step, strings.Join(applySteps, ", ")))
}

// openRequest is the id of the cluster's newest request that has not ended.
func openRequest(ctx context.Context, srv *memory.Server, clusterID string) (string, error) {
	resp, err := srv.ListApplyRequests(ctx, server.ListApplyRequestsRequestObject{ClusterId: clusterID, Params: server.ListApplyRequestsParams{
		State: &[]server.ApplyRequestState{server.ApplyPending, server.ApplySent, server.ApplyRunning},
	}})
	if err != nil {
		return "", err
	}
	page, ok := resp.(server.ListApplyRequests200JSONResponse)
	if !ok || len(page.Items) == 0 {
		return "", devError("no unfinished apply request of " + clusterID)
	}
	return page.Items[0].Id, nil
}

// rolloutOf is every machine of the cluster as the agent would take them:
// control planes first, then workers, each by its first address.
func rolloutOf(ctx context.Context, srv *memory.Server, clusterID string) ([]server.MachineApplyProgress, error) {
	resp, err := srv.ListMachines(ctx, server.ListMachinesRequestObject{Params: server.ListMachinesParams{ClusterId: &[]string{clusterID}, PageSize: ptr(server.PageParamsPageSize(200))}})
	if err != nil {
		return nil, err
	}
	page, ok := resp.(server.ListMachines200JSONResponse)
	if !ok {
		return nil, errNoCluster
	}
	items := slices.Clone(page.Items)
	slices.SortFunc(items, func(a, b server.Machine) int {
		if (a.Role == server.Controlplane) != (b.Role == server.Controlplane) {
			if a.Role == server.Controlplane {
				return -1
			}
			return 1
		}
		return strings.Compare(a.Hostname, b.Hostname)
	})
	out := make([]server.MachineApplyProgress, 0, len(items))
	for _, m := range items {
		addr := m.Hostname
		if len(m.Addresses) > 0 {
			addr = m.Addresses[0]
		}
		out = append(out, server.MachineApplyProgress{Machine: addr, ControlPlane: m.Role == server.Controlplane, State: server.MachineApplyPending})
	}
	return out, nil
}

// switchApply sets the cluster's setting apply, as its owner would through
// the API.
func switchApply(ctx context.Context, srv *memory.Server, clusterID string, to server.ApplySetting) error {
	got, err := srv.GetCluster(ctx, server.GetClusterRequestObject{Id: clusterID})
	if err != nil {
		return err
	}
	cur, ok := got.(server.GetCluster200JSONResponse)
	if !ok {
		return errNoCluster
	}
	c := cur.Body
	resp, err := srv.ReplaceCluster(ctx, server.ReplaceClusterRequestObject{
		Id: clusterID, Params: server.ReplaceClusterParams{IfMatch: `"` + c.Etag + `"`},
		Body: &server.ClusterReplace{Name: c.Name, Description: c.Description, Labels: c.Labels, Apply: &to},
	})
	if err != nil {
		return err
	}
	if _, ok := resp.(server.ReplaceCluster200JSONResponse); !ok {
		return fmt.Errorf("apply setting of %s: %T %+v", clusterID, resp, resp)
	}
	return nil
}

// askApply makes an apply request of the cluster's current intent.
func askApply(ctx context.Context, srv *memory.Server, clusterID string) error {
	got, err := srv.GetClusterIntent(ctx, server.GetClusterIntentRequestObject{ClusterId: clusterID})
	if err != nil {
		return err
	}
	in, ok := got.(server.GetClusterIntent200JSONResponse)
	if !ok {
		return errors.New("no intent of " + clusterID)
	}
	resp, err := srv.CreateApplyRequest(ctx, server.CreateApplyRequestRequestObject{ClusterId: clusterID, Body: &server.ApplyRequestCreate{IntentVersion: in.Body.Version}})
	if err != nil {
		return err
	}
	if _, ok := resp.(server.CreateApplyRequest201JSONResponse); !ok {
		return fmt.Errorf("apply request of %s: %T %+v", clusterID, resp, resp)
	}
	return nil
}

// seedApply gives prod-us-gw an agent in the manage mode that takes apply
// requests, and a history: one rollout that failed on its second machine
// and rolled back, one canceled, and the last one done.
func seedApply(srv *memory.Server, now time.Time) error {
	ctx := context.Background()
	ids, err := clusterIDs(ctx, srv, "prod-us-gw")
	if err != nil {
		return err
	}
	id := ids[0]
	if err := srv.SetAgentMode(id, true, true); err != nil {
		return err
	}
	if err := switchApply(ctx, srv, id, server.OnRequest); err != nil {
		return err
	}
	for _, steps := range [][]string{{"take", "run", "fail"}, {"take", "run", "stop"}, {"take", "run", "done"}} {
		if err := askApply(ctx, srv, id); err != nil {
			return err
		}
		for _, s := range steps {
			if err := reportApply(srv, id, s, now); err != nil {
				return fmt.Errorf("seed apply %s: %w", s, err)
			}
		}
	}
	return nil
}
