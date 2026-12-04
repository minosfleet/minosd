package upgrade

import (
	"context"
	"strings"
)

// check is one read of the gates of a machine, as the apply engine reads
// them: the machine answers; Talos says it is running and ready (its time,
// network, services, static pods and its node's Ready); its kubelet is
// running and healthy; on a control plane etcd runs there, the member list
// holds every control plane and no learner, every member answers now with
// a leader, no error and no alarm, and the API server's pod is Ready. Only
// whether it passed comes back, never what Talos said.
func (e *Engine) check(ctx context.Context, t Talos, en *entry, cps []*entry) bool {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	if _, err := t.Version(rctx, en.addr); err != nil {
		return false
	}
	st, err := t.MachineStatus(rctx, en.addr)
	if err != nil || st.Stage != "running" || !st.Ready || len(st.Unmet) > 0 {
		return false
	}
	services, err := t.Services(rctx, en.addr)
	if err != nil {
		return false
	}
	up := func(id string) bool {
		for _, s := range services {
			if s.ID == id {
				return s.State == "Running" && s.Healthy && !s.HealthUnknown
			}
		}
		return false
	}
	if !up("kubelet") {
		return false
	}
	if !en.cp {
		return true
	}
	if !up("etcd") || !e.etcdGate(ctx, t, en, cps) {
		return false
	}
	pods, err := t.StaticPodStatuses(rctx, en.addr)
	if err != nil {
		return false
	}
	for _, p := range pods {
		if strings.HasPrefix(p.ID, "kube-system/kube-apiserver-") && p.Ready {
			return true
		}
	}
	return false
}

// etcdGate is etcd as a control plane may be upgraded with it, read through
// the control plane en: the member list holds as many members as the
// cluster has control planes, each started (it has a name) and voting (not
// a learner); and every control plane's member answers now with a leader,
// no error and no alarm.
func (e *Engine) etcdGate(ctx context.Context, t Talos, en *entry, cps []*entry) bool {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	members, err := t.EtcdMembers(rctx, en.addr)
	if err != nil || len(members) != len(cps) {
		return false
	}
	for _, m := range members {
		if m.Hostname == "" || m.Learner {
			return false
		}
	}
	for _, cp := range cps {
		if ok, err := t.EtcdMemberHealthy(rctx, cp.addr); err != nil || !ok {
			return false
		}
	}
	return true
}
