package run

import (
	"context"
	"log/slog"
	"time"
)

// templateEvery is how often an agent in the manage mode reads its own
// Deployment, beside the read before every ask of the hub.
const templateEvery = 30 * time.Second

// templateRead bounds one read of the agent's own Deployment.
const templateRead = 10 * time.Second

// rejoinBackoff and rejoinBackoffMax bound how long a retired process
// waits, beside the holder's own pace, after a second failed read of its
// Deployment in a row: twice as long after each.
const (
	rejoinBackoff    = time.Minute
	rejoinBackoffMax = 5 * time.Minute
)

// The reasons a process gives the Lease up, each until its Deployment is
// this pod's again (Rejoin): after an agent update, until it names the
// image the pod runs; for the mode, until it runs the manage mode.
const (
	retiredMode    = "its Deployment no longer runs the manage mode"
	retiredUpdated = "it took an agent update and its pod is being replaced"
)

// Retired reports whether this process has given up acting: the Lease's
// holder then gives the Lease up and takes it no more while Rejoin says
// no, so that a pod of the Deployment's current template serves. It is read after Run
// has returned.
func (a *Agent) Retired() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.retired != ""
}

// Yielded says that this process handed an upgrade request over to a
// standby pod in the term that ended, before a step on the machine it
// runs on, or that the term ended because it found no identity for the
// hub (giveWay): the Lease's holder waits a pause (kube.YieldPause)
// before it takes the Lease again, so that the standby, which tries every
// few seconds, takes it. Read after Run returned, like Retired.
func (a *Agent) Yielded() bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.yielding != "" || a.unidentified != ""
}

// Changing reports whether an engine of this process works on an apply or an
// upgrade request, and does not wait for the owner's resume: what it changes
// may take the API server away, and the Lease's holder writes the longer
// duration meanwhile (kube.ChangingDuration).
func (a *Agent) Changing() bool { return a.changing.Load() > 0 }

// giveWay ends a term that has gone for long without an identity for the
// hub (unserved): its identity cannot be read, or enrolment fails, so it
// reports nothing. This pod may run what its
// Deployment no longer says (a rollout of new values is under way), and
// a standby pod of the current template may do better: it gives the
// Lease up, as at a hand-over, and takes it again only after the
// standby had its turn. A term that had an identity never ends here, so
// no session, apply run or upgrade run of this term is cut. When every
// pod fails alike, they take turns, and none reports either way.
func (a *Agent) giveWay(after time.Duration) {
	a.mu.Lock()
	first := a.unidentified == ""
	a.unidentified = "no identity for the hub"
	a.mu.Unlock()
	if first {
		a.say(slog.LevelWarn, StateEnrolling, "this pod has found no identity for the hub since it took the agent's Lease; it gives the Lease up so that another pod of the agent may serve", "after", after.Round(time.Second).String())
	}
}

// unserved says whether the time without an identity counts towards the
// give-way: always, but while the agent is stopped and waits for a join
// token, a readable one other than the one it spent (as whileStopped
// waits), which every pod reads alike. A stopped pod that fails to enrol
// with a new token counts; as the term's time is counted from its start,
// a pod stopped for long gives way at its first failed try with it.
func (a *Agent) unserved() bool {
	if a.stopped == "" {
		return true
	}
	s := a.stamp()
	return s.ok && s != a.tried
}

// yield ends the term for the upgrade request handed over: Run returns
// after the step.
func (a *Agent) yield(request string) {
	a.mu.Lock()
	first := a.yielding == ""
	a.yielding = request
	a.mu.Unlock()
	if first {
		a.say(slog.LevelInfo, StateWaiting, "this pod handed the upgrade request over before a step on the machine it runs on; it gives the agent's Lease up so that a standby pod takes it", "request", request)
	}
}

// retire ends this process's service until its Deployment is this pod's
// again (Rejoin): Run returns after the step, and the term ends as at a lost Lease (a run is called off, an
// upgrade request's run is fenced, the session is handed over).
func (a *Agent) retire(why string) {
	a.mu.Lock()
	first := a.retired == ""
	if first {
		a.retired = why
	}
	a.mu.Unlock()
	if !first {
		return
	}
	if why == retiredMode && !a.updated {
		a.say(slog.LevelWarn, StateWaiting, "this pod serves no more and gives the agent's Lease up, so that a pod of the Deployment's current template takes it; it waits to be replaced, and serves again if its Deployment runs the manage mode again first", "why", why)
		return
	}
	a.say(slog.LevelWarn, StateWaiting, "this pod serves no more and gives the agent's Lease up, so that another pod takes it; it waits to be replaced, and serves again if its Deployment names the image this pod runs again first", "why", why)
}

// Rejoin is asked while this process is retired (kube.Holder's Rejoin):
// a process that retired because its Deployment no longer ran the manage
// mode serves again once the Deployment runs it again: the same check a
// pod makes at its start, the mode alone. The owner may switch the mode
// off and back on before the rollout replaced this pod; the template may
// then be this pod's own again, and nothing would replace it. A process
// that took an agent update (or may have), whatever reason it retired for,
// serves again only once the Deployment also names the image this pod runs
// (OwnTemplate): the update was undone, or never written, and nothing would
// replace the pod. While the Deployment names the new image, the rollout's
// new pods and the old pods that made no update serve. Serving again is no
// more than a try for the Lease, which one pod holds. A Deployment that
// cannot be read decides nothing, and is read less often each time.
func (a *Agent) Rejoin(ctx context.Context) bool {
	a.mu.Lock()
	why := a.retired
	a.mu.Unlock()
	read, said := a.cfg.Template, "agent: this pod's Deployment runs the manage mode again; the pod serves again and tries for the agent's Lease"
	if a.updated || why == retiredUpdated {
		read, said = a.cfg.OwnTemplate, "agent: this pod's Deployment names the image this pod runs again, or still: the agent update this pod made is undone or was never written; the pod serves again and tries for the agent's Lease"
	}
	if why == "" || !a.manage() || read == nil || a.now().Before(a.nextRejoin) {
		return false
	}
	rctx, cancel := context.WithTimeout(ctx, templateRead)
	defer cancel()
	ours, err := read(rctx)
	if err != nil {
		if a.rejoinFails++; a.rejoinFails > 1 {
			a.nextRejoin = a.now().Add(min(rejoinBackoff<<min(a.rejoinFails-2, 3), rejoinBackoffMax))
		}
		return false
	}
	a.rejoinFails = 0
	if !ours {
		return false
	}
	a.mu.Lock()
	a.retired = ""
	a.mu.Unlock()
	a.updated, a.updateReport = false, nil
	a.nextTemplate = time.Time{}
	a.log.Info(said)
	return true
}

// retireDue retires the process when its Deployment no longer runs the
// manage mode (read every TemplateEvery) or it took an agent update whose
// report was taken or dropped, and reports whether it is retired.
func (a *Agent) retireDue(ctx context.Context) bool {
	if a.Retired() {
		return true
	}
	if a.updated && a.updateReport == nil {
		a.retire(retiredUpdated)
		return true
	}
	if a.manage() && a.cfg.Template != nil && !a.now().Before(a.nextTemplate) {
		a.templateManage(ctx)
	}
	return a.Retired()
}

// templateManage reads the agent's own Deployment now and reports whether
// it still runs the manage mode. A Deployment that says another mode
// retires the process; one that cannot be read decides nothing and is
// answered false: nothing is asked of the hub until it is read.
func (a *Agent) templateManage(ctx context.Context) bool {
	if a.Retired() {
		return false
	}
	if !a.manage() || a.cfg.Template == nil {
		return true
	}
	a.nextTemplate = a.now().Add(a.cfg.TemplateEvery)
	rctx, cancel := context.WithTimeout(ctx, templateRead)
	defer cancel()
	manage, err := a.cfg.Template(rctx)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			a.log.Warn("agent: the agent's own Deployment could not be read; nothing is asked of the hub until it is", "error", err.Error())
		}
		return false
	case !manage:
		a.retire(retiredMode)
		return false
	}
	return true
}
