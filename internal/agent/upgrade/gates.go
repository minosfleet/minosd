package upgrade

import (
	"context"
	"strings"

	"github.com/minosfleet/minosd/internal/agent/apigate"
)

// check is one read of the gates of a machine, as the apply engine reads
// them: the machine answers; Talos says it is running and ready (its time,
// network, services, static pods and its node's Ready); its kubelet is
// running and healthy; on a control plane etcd runs there, the member list
// holds every control plane and no learner, every member answers now with
// a leader, no error and no alarm, and the API server answers.
//
// The API server passes only when it answers 200 to /readyz, asked now at
// the address the agent names the machine by and the port its
// configuration gives, on a machine whose Node is a control plane's
// (apiServerReady). Talos's StaticPodStatus is no proof that it runs:
// Talos keeps the last status it read when its read through the kubelet
// fails, and that read fails while the API server is down (the kubelet
// asks the API server whether machined may read it), so a status can stay
// Ready over an API server that is gone. The status's Ready is kept as a
// condition that can only refuse: a pod it says is not Ready, or none,
// fails the gate. Only the gate's word and the machine come back, never
// what Talos or the API server said.
func (e *Engine) check(ctx context.Context, t Talos, en *entry, cps []*entry) failedGate {
	at := func(gate string) failedGate { return failedGate{gate, en.addr} }
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	if _, err := t.Version(rctx, en.addr); err != nil {
		return at(gateUnreachable)
	}
	st, err := t.MachineStatus(rctx, en.addr)
	switch {
	case err != nil:
		return at(gateUnreachable)
	case st.Stage != "running":
		return at(gateNotRunning)
	case !st.Ready, len(st.Unmet) > 0:
		for _, u := range st.Unmet {
			if u.Name == kubeletCondition {
				return at(gateNodeReady)
			}
		}
		return at(gateNotReady)
	}
	services, err := t.Services(rctx, en.addr)
	if err != nil {
		return at(gateUnreachable)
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
		return at(gateKubelet)
	}
	if !en.cp {
		return failedGate{}
	}
	if !up("etcd") {
		return at(gateEtcd)
	}
	if g := e.etcdGate(ctx, t, en, cps); g.gate != "" {
		return g
	}
	pods, err := t.StaticPodStatuses(rctx, en.addr)
	if err != nil {
		return at(gateUnreachable)
	}
	ready := false
	for _, p := range pods {
		if strings.HasPrefix(p.ID, "kube-system/kube-apiserver-") && p.Ready {
			ready = true
		}
	}
	if !ready || !e.apiServerReady(rctx, t, en) {
		return at(gateAPIServer)
	}
	return failedGate{}
}

// failedGate is the gate that did not pass and the address of the machine
// it read; the zero one says that every gate passed. The words are the
// apply engine's (apply.Gate): the hub and the console know one list.
type failedGate struct{ gate, machine string }

const (
	gateUnreachable = "machineUnreachable"
	gateNotRunning  = "machineNotRunning"
	gateNotReady    = "machineNotReady"
	gateNodeReady   = "kubeletNotReady"
	gateKubelet     = "kubeletUnhealthy"
	gateEtcd        = "etcdUnhealthy"
	gateEtcdMembers = "etcdMembersWrong"
	gateEtcdMember  = "etcdMemberUnhealthy"
	gateAPIServer   = "apiServerNotReady"
	gatePod         = "staticPodNotRestarted"
	gateAPIRefused  = "kubernetesApiRefused"
)

// kubeletCondition is the name of Talos's unmet condition for the
// machine's Kubernetes node.
const kubeletCondition = "nodeReady"

// apiServerReady asks the control plane's API server at the address the
// agent names the machine by (en.addr) and the port of its configuration
// whether it is ready: true only for an answer 200. The machine's Node
// must carry the control-plane role first (notControlPlaneNode), and the
// reader sends the request only to a certificate with the API server's
// subject (notAPIServer). A Node or a port that cannot be read fails, as
// does every answer that is not 200. The log says the
// class of a failure when it changes, never the answer's body.
func (e *Engine) apiServerReady(ctx context.Context, t Talos, en *entry) bool {
	// The machine says itself that it is a control plane (discovery): its
	// Node must say so too, by a label its kubelet cannot set, before the
	// agent's token goes to it. This is a second line against a claim in
	// discovery alone; the certificate subject checked by the reader is
	// the check that holds against anyone who may write Nodes.
	if cp, err := e.cfg.Nodes.ControlPlane(ctx, Machine{Address: en.addr, Hostname: en.hostname}); err != nil || !cp {
		e.saidAPIServer(en.addr, apigate.ClassNotControlPlaneNode)
		return false
	}
	port, err := t.APIServerPort(ctx, en.addr)
	if err != nil {
		e.saidAPIServer(en.addr, apigate.ClassPortUnread)
		return false
	}
	class := apigate.Ask(ctx, e.cfg.APIServer, en.addr, port, e.cfg.ReadyzTimeout)
	e.saidAPIServer(en.addr, class)
	return class == ""
}

// saidAPIServer logs the class of a control plane's API server's answer
// ("" for ready) when it differs from the last one logged for that
// address. A first ready is not logged.
func (e *Engine) saidAPIServer(addr, class string) {
	if !e.apiSaid.Changed(addr, class) {
		return
	}
	if class == "" {
		e.cfg.Log.Info("upgrade: a control plane's API server answers ready again", "machine", addr)
		return
	}
	e.cfg.Log.Info("upgrade: a control plane's API server does not answer ready", "machine", addr, "class", class)
}

// etcdGate is etcd as a control plane may be upgraded with it, read through
// the control plane en: the member list holds as many members as the
// cluster has control planes, each started (it has a name) and voting (not
// a learner); and every control plane's member answers now with a leader,
// no error and no alarm.
func (e *Engine) etcdGate(ctx context.Context, t Talos, en *entry, cps []*entry) failedGate {
	rctx, cancel := context.WithTimeout(ctx, e.cfg.ReadTimeout)
	defer cancel()
	members, err := t.EtcdMembers(rctx, en.addr)
	if err != nil {
		return failedGate{gateEtcd, en.addr}
	}
	if len(members) != len(cps) {
		return failedGate{gateEtcdMembers, en.addr}
	}
	for _, m := range members {
		if m.Hostname == "" || m.Learner {
			return failedGate{gateEtcdMembers, en.addr}
		}
	}
	for _, cp := range cps {
		if ok, err := t.EtcdMemberHealthy(rctx, cp.addr); err != nil || !ok {
			return failedGate{gateEtcdMember, cp.addr}
		}
	}
	return failedGate{}
}
