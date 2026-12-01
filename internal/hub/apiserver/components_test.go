package apiserver

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The cluster of these tests: two control plane machines and a worker.
const cpA, cpB, wk = "10.0.0.1", "10.0.0.2", "10.0.0.3"

func members(read ...string) []ObservedMachine {
	isRead := map[string]bool{}
	for _, r := range read {
		isRead[r] = true
	}
	var out []ObservedMachine
	for _, a := range []string{cpA, cpB, wk} {
		m := server.Machine{Role: server.Worker}
		if a != wk {
			m.Role = server.Controlplane
		}
		if isRead[a] {
			m.LastSeenAt = time.Unix(1, 0)
		}
		out = append(out, ObservedMachine{UID: a, Machine: m})
	}
	return out
}

func obj(machine, kind, name string, fields ...string) *linkv1alpha1.ObservedObject {
	o := &linkv1alpha1.ObservedObject{Machine: machine, Kind: kind}
	if name != "" {
		o.Name = wireClear(name)
	}
	for i := 0; i < len(fields); i += 2 {
		o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i], Value: wireClear(fields[i+1])})
	}
	return o
}

func up(machine, id string) *linkv1alpha1.ObservedObject {
	return obj(machine, content.KindService, id, "health.healthy", "true", "state", "Running")
}

func row(c server.ClusterComponents, name string) string {
	for _, x := range c.Components {
		if x.Name == name {
			return fmt.Sprintf("%d/%d %s", x.Ready, x.Desired, x.State)
		}
	}
	return "absent"
}

// The control plane's three rows stand whenever the agent reports
// components: with every control plane machine silent, and with static pod
// lists that are read and empty, each is wanted on every control plane
// member and not ready.
func TestTheControlPlaneRowsStandWithoutAPod(t *testing.T) {
	silent := ComponentsOf(View{Objects: []*linkv1alpha1.ObservedObject{up(wk, "kubelet")},
		Problems: []*linkv1alpha1.Problem{{Machine: cpA, What: content.KindStaticPod, Code: "read-failed"}, {Machine: cpB, What: content.KindStaticPod, Code: "read-failed"}}},
		members(wk))
	empty := ComponentsOf(View{Objects: []*linkv1alpha1.ObservedObject{
		up(cpA, "etcd"), up(cpB, "etcd"), obj(cpA, content.KindEtcdStatus, "", "version", "3.6.5"),
	}}, members(cpA, cpB, wk))
	for what, c := range map[string]server.ClusterComponents{"every control plane machine silent": silent, "empty static pod lists": empty} {
		for _, name := range controlPlanePods {
			if got := row(c, name); got != "0/2 unhealthy" {
				t.Errorf("%s, %s: %s, want 0/2 unhealthy", what, name, got)
			}
		}
		if len(c.TalosNotRead) != 0 {
			t.Errorf("%s: %v is named as not answered", what, c.TalosNotRead)
		}
	}
}

// A component shows at most 8 distinct images and says that there are
// more.
func TestAComponentSaysItHasMoreImagesThanShown(t *testing.T) {
	workload := func(name string, n int) *linkv1alpha1.ObservedObject {
		fields := []string{"desired", "1"}
		for i := range n {
			fields = append(fields, fmt.Sprintf("images[%d]", i), fmt.Sprintf("registry.k8s.io/x%d:v1", i))
		}
		fields = append(fields, "ready", "1")
		return obj("", content.KindDeployment, name, fields...)
	}
	c := ComponentsOf(View{Objects: []*linkv1alpha1.ObservedObject{workload("eight", 8), workload("nine", 9)}}, members(cpA, cpB, wk))
	for _, x := range c.Components {
		switch x.Name {
		case "eight":
			if len(x.Images) != 8 || x.MoreImages {
				t.Errorf("eight images: %d shown, more %v", len(x.Images), x.MoreImages)
			}
		case "nine":
			if len(x.Images) != 8 || !x.MoreImages {
				t.Errorf("nine images: %d shown, more %v", len(x.Images), x.MoreImages)
			}
		}
	}
}

// Services that could not be read: on a control plane machine etcd is
// unknown, on a worker only the kubelet is; a list of services longer than
// the agent sends is not a part Talos did not answer for.
func TestServicesNotReadMakeTheirRowsUnknown(t *testing.T) {
	base := []*linkv1alpha1.ObservedObject{up(cpA, "etcd"), up(cpA, "kubelet"), up(cpB, "etcd"), up(cpB, "kubelet"), up(wk, "kubelet")}
	for name, c := range map[string]struct {
		problem       *linkv1alpha1.Problem
		etcd, kubelet string
		notRead       []server.TalosComponentPart
	}{
		"a control plane machine": {&linkv1alpha1.Problem{Machine: cpB, What: content.KindService, Code: "read-failed"}, "2/2 unknown", "3/3 unknown", []server.TalosComponentPart{server.Services}},
		"a worker":                {&linkv1alpha1.Problem{Machine: wk, What: content.KindService, Code: "permission-denied"}, "2/2 healthy", "3/3 unknown", []server.TalosComponentPart{server.Services}},
		"too many services":       {&linkv1alpha1.Problem{Machine: wk, What: content.KindService, Code: "too-many"}, "2/2 healthy", "3/3 healthy", []server.TalosComponentPart{}},
	} {
		got := ComponentsOf(View{Objects: base, Problems: []*linkv1alpha1.Problem{c.problem}}, members(cpA, cpB, wk))
		if row(got, "etcd") != c.etcd || row(got, "kubelet") != c.kubelet || !slices.Equal(got.TalosNotRead, c.notRead) {
			t.Errorf("%s: etcd %s, kubelet %s, not read %v; want %s, %s, %v", name, row(got, "etcd"), row(got, "kubelet"), got.TalosNotRead, c.etcd, c.kubelet, c.notRead)
		}
	}
}

// What kube-system's lists say: refused over failed over too many,
// whatever order the problems come in.
func TestTheStateOfKubeSystemsListsHasAnOrder(t *testing.T) {
	p := func(code string) *linkv1alpha1.Problem {
		return &linkv1alpha1.Problem{What: content.KindDaemonSet, Code: code}
	}
	for want, codes := range map[server.KubernetesComponentsRead][][]string{
		server.KubernetesComponentsReadDenied:  {{"permission-denied", "read-failed", "too-many"}, {"too-many", "read-failed", "permission-denied"}, {"read-failed", "permission-denied"}},
		server.KubernetesComponentsReadFailed:  {{"too-many", "read-failed"}, {"read-failed", "too-many"}},
		server.KubernetesComponentsReadTooMany: {{"too-many"}},
		server.KubernetesComponentsReadRead:    {{}},
	} {
		for _, cs := range codes {
			var problems []*linkv1alpha1.Problem
			for _, c := range cs {
				problems = append(problems, p(c))
			}
			got := ComponentsOf(View{Objects: []*linkv1alpha1.ObservedObject{up(cpA, "etcd")}, Problems: problems}, members(cpA, cpB, wk))
			if len(problems) == 0 {
				// An agent that reports components and no problem of the lists.
				got = ComponentsOf(View{Objects: []*linkv1alpha1.ObservedObject{obj(cpA, content.KindEtcdStatus, "", "version", "3.6.5")}}, members(cpA, cpB, wk))
			}
			if got.Kubernetes != want {
				t.Errorf("problems %s: %s, want %s", strings.Join(cs, ", "), got.Kubernetes, want)
			}
		}
	}
}
