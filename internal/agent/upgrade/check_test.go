package upgrade

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// writesOf are every change a run made: of a machine, of a Node, a sync.
func writesOf(c *cluster) []string { return append(slices.Clone(c.writes), c.syncs...) }

var foundTwo = []Finding{
	{Kind: FindingFlag, Component: "kubelet", Value: "cadvisor-port", Machines: []string{"10.0.1.10"}},
	{Kind: FindingAPI, Value: "workloads.v1alpha2.scheduling.k8s.io", Objects: 3},
}

// A check of a request says what the request would be refused with, by the
// same word on the same machine, and changes nothing: for each way the
// start of a run refuses, and for none. What the target removes is named
// and refuses only the request.
func TestTheCheckSaysWhatTheRequestWould(t *testing.T) {
	for name, c := range map[string]struct {
		from string
		edit func(c *cluster, r *Request)
	}{
		"nothing in the way": {k8sFrom, func(*cluster, *Request) {}},
		"a version too far":  {"v1.35.1", func(*cluster, *Request) {}},
		"an older version":   {"v1.37.9", func(*cluster, *Request) {}},
		"manifests unread":   {k8sFrom, func(c *cluster, _ *Request) { c.checkWord = ReasonManifestsUnread }},
		"no signature": {k8sFrom, func(c *cluster, _ *Request) {
			c.imageWords = map[string]Reason{RepoKubelet + ":" + k8sTo: ReasonImageSigMissing}
		}},
		"the workers first":   {k8sFrom, func(_ *cluster, r *Request) { r.Machines = []string{"10.0.1.10"} }},
		"a machine not there": {k8sFrom, func(_ *cluster, r *Request) { r.Machines = []string{"10.0.9.9"} }},
	} {
		t.Run(name, func(t *testing.T) {
			made := func() (*cluster, *Engine, Request) {
				cl, r := newKubeCluster(1, 2, c.from), kreq(k8sTo)
				c.edit(cl, &r)
				return cl, kubeEngine(t, cl, "10.0.1.10"), r
			}
			cl, e, r := made()
			got := e.Check(context.Background(), r)
			if w := writesOf(cl); len(w) != 0 {
				t.Fatalf("the check wrote %v", w)
			}
			_, e, r = made()
			rep := e.Run(context.Background(), r, Control{})
			if got.Refused != rep.Refused {
				t.Errorf("the check says %q, the request ended %q (%q)", got.Refused, rep.End, rep.Refused)
			}
			for _, m := range rep.Machines {
				if m.Reason == rep.Refused && m.Reason != "" && m.Machine != got.Machine {
					t.Errorf("the check names %q, the request %q", got.Machine, m.Machine)
				}
			}
			if got.Refused == "" && (!got.ManifestsRead || len(got.Manifests) != 1 || !slices.Equal(cl.previews, []string{k8sTo + " 1"})) {
				t.Errorf("the manifests %v, read %v, dry runs %v", got.Manifests, got.ManifestsRead, cl.previews)
			}
		})
	}
}

// What the target removes refuses a request until each thing is accepted
// by its name: one accepted leaves the other, a name of another component
// accepts nothing, and all accepted lets the upgrade run.
func TestFindingsAreAcceptedByName(t *testing.T) {
	flag, api := foundTwo[0].Name(), foundTwo[1].Name()
	if flag != "flag/kubelet/cadvisor-port" || api != "api//workloads.v1alpha2.scheduling.k8s.io" {
		t.Fatalf("names %q, %q", flag, api)
	}
	for _, c := range []struct {
		accepted []string
		want     Reason
	}{
		{nil, ReasonRemovedKubeletFlags},
		{[]string{flag}, ReasonRemovedAPIs},
		{[]string{api}, ReasonRemovedKubeletFlags},
		{[]string{"flag/kube-apiserver/cadvisor-port", api}, ReasonRemovedKubeletFlags},
		{[]string{flag, api}, ""},
	} {
		cl := newKubeCluster(1, 1, "v1.36.5")
		cl.findings = foundTwo
		r := kreq(k8sTo)
		r.Accepted = c.accepted
		rep := kubeEngine(t, cl, "10.0.1.10").Run(context.Background(), r, Control{})
		if rep.Refused != c.want || (c.want == "") != (rep.End == "") {
			t.Errorf("accepted %v: end %q (%q), want %q", c.accepted, rep.End, rep.Refused, c.want)
		}
		if c.want != "" && len(writesOf(cl)) != 0 {
			t.Errorf("accepted %v: wrote %v", c.accepted, writesOf(cl))
		}
	}
	// The check names them, accepted or not, and is not refused for them.
	cl := newKubeCluster(1, 1, "v1.36.5")
	cl.findings = foundTwo
	if got := kubeEngine(t, cl, "10.0.1.10").Check(context.Background(), kreq(k8sTo)); got.Refused != "" || fmt.Sprint(got.Findings) != fmt.Sprint(foundTwo) {
		t.Errorf("the check: refused %q, found %v", got.Refused, got.Findings)
	}
}

// A signature that does not pass refuses whatever was accepted.
func TestNoAcceptanceMovesASignature(t *testing.T) {
	cl := newKubeCluster(1, 1, "v1.36.5")
	cl.findings = foundTwo
	cl.imageWords = map[string]Reason{RepoAPIServer + ":" + k8sTo: ReasonImageSigInvalid}
	r := kreq(k8sTo)
	r.Accepted = []string{foundTwo[0].Name(), foundTwo[1].Name()}
	if rep := kubeEngine(t, cl, "10.0.1.10").Run(context.Background(), r, Control{}); rep.Refused != ReasonImageSigInvalid || len(writesOf(cl)) != 0 {
		t.Errorf("end %q (%q), wrote %v", rep.End, rep.Refused, writesOf(cl))
	}
}

// Manifests left as they are: the machines are upgraded, nothing is synced,
// and the run ends as one that did all it was asked.
func TestManifestsAreLeftWhenAsked(t *testing.T) {
	cl := newKubeCluster(1, 1, k8sFrom)
	r := kreq(k8sTo)
	r.LeaveManifests = true
	rep := kubeEngine(t, cl, "10.0.1.10").Run(context.Background(), r, Control{})
	if rep.End != "" || manifestsOf(rep) != "skipped/manifestsLeft " || len(cl.syncs) != 0 || !cl.checkLeave || len(cl.tries()) == 0 {
		t.Errorf("end %q, manifests %s, syncs %v, tries %v", rep.End, manifestsOf(rep), cl.syncs, cl.tries())
	}
	if got := kubeEngine(t, newKubeCluster(1, 1, k8sFrom), "10.0.1.10").Check(context.Background(), r); got.Refused != "" || got.ManifestsRead {
		t.Errorf("the check: %+v", got)
	}
}

// A batch is at most 50 machines or 50 percent, one of the two, as the API's
// document says.
func TestABatchHasABound(t *testing.T) {
	for _, c := range []struct {
		count, percent int
		ok             bool
	}{{0, 0, true}, {1, 0, true}, {50, 0, true}, {51, 0, false}, {-1, 0, false}, {0, 1, true}, {0, 50, true}, {0, 51, false}, {0, -1, false}, {1, 1, false}} {
		r := Request{ToVersion: "v1.14.6", BatchCount: c.count, BatchPercent: c.percent}
		if r.valid() != c.ok {
			t.Errorf("a batch of %d machines, %d percent: taken %v, want %v", c.count, c.percent, !c.ok, c.ok)
		}
	}
}

// The names of a request are of the form of a finding's name, of a
// Kubernetes request alone.
func TestAcceptedNamesHaveAForm(t *testing.T) {
	many := make([]string, MaxAccepted+1)
	for i := range many {
		many[i] = fmt.Sprintf("flag/kubelet/f%d", i)
	}
	for _, bad := range [][]string{{""}, {"force"}, {"flag/kubelet"}, {"signature/x/y"}, {"flag/kubelet/a b"}, {"flag/a/b", "flag/a/b"},
		{"flag/a/" + strings.Repeat("x", MaxFindingName)}, many} {
		r := kreq(k8sTo)
		r.Accepted = bad
		if r.valid() {
			t.Errorf("%.60q is taken", bad)
		}
	}
	r := kreq(k8sTo)
	r.Accepted = many[:MaxAccepted]
	if !r.valid() {
		t.Error("the bound's own number of names is refused")
	}
	r = Request{ToVersion: "v1.14.6", Accepted: []string{"flag/a/b"}}
	if r.valid() {
		t.Error("a Talos request accepts findings")
	}
	r.Accepted, r.LeaveManifests = nil, true
	if r.valid() {
		t.Error("a Talos request leaves manifests")
	}
}
