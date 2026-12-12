package history

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
)

func clearOf(text string) *server.ObservedValue {
	var v server.ObservedValue
	if err := v.FromClearValue(server.ClearValue{Kind: "clear", Text: text}); err != nil {
		panic(err)
	}
	return &v
}

func digest() *server.ObservedValue {
	var v server.ObservedValue
	if err := v.FromDigestValue(server.DigestValue{Kind: "digest"}); err != nil {
		panic(err)
	}
	return &v
}

// kubeUpgrade is a Kubernetes upgrade to v1.37.3 whose step on m1 ran from
// t0 to ten minutes later, as the q3k stand's run of 2026-12-08 reported it.
func kubeUpgrade(m string) server.UpgradeRequest {
	return server.UpgradeRequest{Id: "ur-1", Kind: server.UpgradeKindKubernetes, ToVersion: "v1.37.3", CreatedAt: t0.Add(-time.Minute), Machines: []server.MachineUpgradeProgress{
		{Machine: "10.0.0.1", MachineId: &m, StartedAt: at(0), EndedAt: at(10 * time.Minute)},
	}}
}

func TestAnUpgradeOwnsOnlyTheImagesItMovesOnItsMachinesInTheirStepsToItsVersion(t *testing.T) {
	m, other := "m1", "m2"
	now := t0.Add(time.Hour)
	cases := []struct {
		name    string
		r       server.UpgradeRequest
		machine string
		seen    time.Duration
		kind    server.ChangeKind
		path    string
		after   *server.ObservedValue
		own     bool
	}{
		{"an API server image of 1.14", kubeUpgrade(m), m, 2 * time.Minute, server.Modified, "KubeAPIServerConfig.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.3"), true},
		{"the same field of v1alpha1", kubeUpgrade(m), m, 2 * time.Minute, server.Modified, "cluster.apiServer.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.3"), true},
		{"a kubelet image with Talos's suffix", kubeUpgrade(m), m, 9 * time.Minute, server.Modified, "KubeletConfig.image", clearOf("ghcr.io/siderolabs/kubelet:v1.37.3-fat"), true},
		{"a kube-proxy field the upgrade adds", kubeUpgrade(m), m, 3 * time.Minute, server.Added, "KubeProxyConfig.image", clearOf("registry.k8s.io/kube-proxy:v1.37.3"), true},
		{"just inside before the step", kubeUpgrade(m), m, -CoverBefore, server.Modified, "KubeSchedulerConfig.image", clearOf("registry.k8s.io/kube-scheduler:v1.37.3"), true},
		{"just inside after the step", kubeUpgrade(m), m, 10*time.Minute + CoverAfter, server.Modified, "machine.kubelet.image", clearOf("ghcr.io/siderolabs/kubelet:v1.37.3"), true},
		{"before the step", kubeUpgrade(m), m, -CoverBefore - time.Second, server.Modified, "KubeAPIServerConfig.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.3"), false},
		{"after the step", kubeUpgrade(m), m, 10*time.Minute + CoverAfter + time.Second, server.Modified, "KubeAPIServerConfig.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.3"), false},
		{"another machine", kubeUpgrade(m), other, 2 * time.Minute, server.Modified, "KubeAPIServerConfig.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.3"), false},
		{"a field it does not move", kubeUpgrade(m), m, 2 * time.Minute, server.Modified, "machine.certSANs", clearOf("v1.37.3"), false},
		{"another version", kubeUpgrade(m), m, 2 * time.Minute, server.Modified, "KubeAPIServerConfig.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.2"), false},
		{"a version that only begins the same", kubeUpgrade(m), m, 2 * time.Minute, server.Modified, "KubeAPIServerConfig.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.30"), false},
		{"an image pinned by digest", kubeUpgrade(m), m, 2 * time.Minute, server.Modified, "KubeAPIServerConfig.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.3@sha256:" + strings.Repeat("a", 64)), false},
		{"a value as a digest", kubeUpgrade(m), m, 2 * time.Minute, server.Modified, "KubeAPIServerConfig.image", digest(), false},
		{"a field removed", kubeUpgrade(m), m, 2 * time.Minute, server.Removed, "KubeAPIServerConfig.image", nil, false},
		{"a Talos upgrade's installer", talosUpgrade(m), m, 2 * time.Minute, server.Modified, "machine.install.image", clearOf("factory.talos.dev/installer/abc:v1.14.8"), true},
		{"a Talos upgrade does not move images of Kubernetes", talosUpgrade(m), m, 2 * time.Minute, server.Modified, "KubeletConfig.image", clearOf("ghcr.io/siderolabs/kubelet:v1.14.8"), false},
		{"a step that ran on, ended now", running(kubeUpgrade(m)), m, 50 * time.Minute, server.Modified, "KubeAPIServerConfig.image", clearOf("registry.k8s.io/kube-apiserver:v1.37.3"), true},
	}
	for _, c := range cases {
		ch := server.Change{Id: "ch-1", MachineId: &c.machine, ObservedAt: t0.Add(c.seen), Kind: c.kind, Path: c.path, After: c.after}
		got := ownChanges([]server.Change{ch}, []server.UpgradeRequest{c.r}, now)["ch-1"] != ""
		if got != c.own {
			t.Errorf("%s: the upgrade's own %v, want %v", c.name, got, c.own)
		}
	}
}

func talosUpgrade(m string) server.UpgradeRequest {
	r := kubeUpgrade(m)
	r.Kind, r.ToVersion = server.UpgradeKindTalos, "v1.14.8"
	return r
}

func running(r server.UpgradeRequest) server.UpgradeRequest {
	r.Machines[0].EndedAt = nil
	return r
}

func TestAnUpgradesOwnChangesAreInItsEntryAndTheRestStayOutside(t *testing.T) {
	m := "m1"
	r := kubeUpgrade(m)
	changes := []server.Change{
		{Id: "ch-1", MachineId: &m, ObservedAt: t0.Add(time.Minute), Kind: server.Modified, Path: "KubeAPIServerConfig.image", After: clearOf("registry.k8s.io/kube-apiserver:v1.37.3")},
		// Seen with the scheduler's image in one report: a change by hand in the upgrade's time.
		{Id: "ch-2", MachineId: &m, ObservedAt: t0.Add(2 * time.Minute), Kind: server.Modified, Path: "KubeSchedulerConfig.image", After: clearOf("registry.k8s.io/kube-scheduler:v1.37.3")},
		{Id: "ch-3", MachineId: &m, ObservedAt: t0.Add(2 * time.Minute), Kind: server.Added, Path: "machine.certSANs", After: clearOf("x")},
		// Long after the upgrade.
		{Id: "ch-4", MachineId: &m, ObservedAt: t0.Add(time.Hour), Kind: server.Modified, Path: "KubeAPIServerConfig.image", After: clearOf("registry.k8s.io/kube-apiserver:v1.37.3")},
	}
	describe := func(es []Entry) []string {
		var out []string
		for _, e := range es {
			switch e.Kind {
			case server.HistoryKindUpgrade:
				u, _ := e.Item.AsHistoryUpgradeEntry()
				var cs []string
				for _, c := range u.Changes {
					cs = append(cs, c.MachineId+" "+c.Path)
				}
				out = append(out, fmt.Sprintf("upgrade %s [%s] left out %d, not its own %d", u.Id, strings.Join(cs, ", "), u.ChangesLeftOut, u.NotItsOwn))
			case server.HistoryKindChange:
				c, _ := e.Item.AsHistoryChangeEntry()
				var ps []string
				for _, p := range c.Paths {
					ps = append(ps, p.Path)
				}
				by := "by hand"
				if c.UpgradeRequestId != nil {
					by = "upgrade " + *c.UpgradeRequestId
				}
				if c.ThroughMinosd != (c.UpgradeRequestId != nil) {
					by += " (through minosd disagrees)"
				}
				out = append(out, fmt.Sprintf("change %s [%s] %s", c.Id, strings.Join(ps, ", "), by))
			}
		}
		slices.Sort(out)
		return out
	}
	now := t0.Add(2 * time.Hour)
	all, err := Entries(nil, nil, []server.UpgradeRequest{r}, changes, nil, Namer{line: "1.14"}, now)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{
		"change ch-3 [machine.certSANs] by hand",
		"change ch-4 [KubeAPIServerConfig.image] by hand",
		"upgrade ur-1 [m1 KubeAPIServerConfig.image, m1 KubeSchedulerConfig.image] left out 0, not its own 1",
	}
	if got := describe(all); !slices.Equal(got, want) {
		t.Errorf("all kinds:\n got %q\nwant %q", got, want)
	}
	only, err := Entries(nil, nil, []server.UpgradeRequest{r}, changes, []server.HistoryKind{server.HistoryKindChange}, Namer{line: "1.14"}, now)
	if err != nil {
		t.Fatal(err)
	}
	want = []string{
		"change ch-1 [KubeAPIServerConfig.image] upgrade ur-1",
		"change ch-2 [KubeSchedulerConfig.image] upgrade ur-1",
		"change ch-3 [machine.certSANs] by hand",
		"change ch-4 [KubeAPIServerConfig.image] by hand",
	}
	if got := describe(only); !slices.Equal(got, want) {
		t.Errorf("changes only:\n got %q\nwant %q", got, want)
	}
	ups, err := Entries(nil, nil, []server.UpgradeRequest{r}, changes, []server.HistoryKind{server.HistoryKindUpgrade}, Namer{line: "1.14"}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := describe(ups), []string{"upgrade ur-1 [m1 KubeAPIServerConfig.image, m1 KubeSchedulerConfig.image] left out 0, not its own 1"}; !slices.Equal(got, want) {
		t.Errorf("upgrades only:\n got %q\nwant %q", got, want)
	}
	// A viewer reads the entry as it is: it holds no value.
	for _, e := range all {
		if _, err := WithoutValues(e.Item); err != nil {
			t.Errorf("%s: %v", e.ID, err)
		}
	}
}

func TestAnUpgradeListsAtMostAHundredOfItsChanges(t *testing.T) {
	m := "m1"
	r := running(kubeUpgrade(m))
	var changes []server.Change
	for i := range MaxUpgradeChanges + 3 {
		changes = append(changes, server.Change{Id: fmt.Sprintf("ch-%03d", i), MachineId: &m, ObservedAt: t0.Add(time.Duration(i) * time.Second), Kind: server.Modified, Path: "KubeletConfig.image", After: clearOf("ghcr.io/siderolabs/kubelet:v1.37.3")})
	}
	es, err := Entries(nil, nil, []server.UpgradeRequest{r}, changes, nil, Namer{line: "1.14"}, t0.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(es) != 1 {
		t.Fatalf("%d entries, want the upgrade's alone", len(es))
	}
	u, _ := es[0].Item.AsHistoryUpgradeEntry()
	if len(u.Changes) != MaxUpgradeChanges || u.ChangesLeftOut != 3 || !u.Changes[0].At.Equal(t0) {
		t.Errorf("%d listed, %d left out, first at %v", len(u.Changes), u.ChangesLeftOut, u.Changes[0].At)
	}
}

// A Kubernetes try that did not pass its gates is set back to the image it
// replaced: on n4 of the night test of 2026-12-10, Talos took the
// scheduler of controlplane-1 back 13 s after the request ended failed.
// That change is the request's own; a like change elsewhere is not.
func TestAKubernetesTryTakenBackIsTheRequestsOwn(t *testing.T) {
	m, other := "m1", "m2"
	now := t0.Add(time.Hour)
	failed := func(r server.UpgradeRequest) server.UpgradeRequest {
		r.Machines[0].State = server.MachineUpgradeFailed
		return r
	}
	newer, older := clearOf("registry.k8s.io/kube-scheduler:v1.37.3"), clearOf("registry.k8s.io/kube-scheduler:v1.36.3")
	cases := []struct {
		name          string
		r             server.UpgradeRequest
		machine       string
		seen          time.Duration
		kind          server.ChangeKind
		before, after *server.ObservedValue
		own           bool
	}{
		{"taken back on the failed machine", failed(kubeUpgrade(m)), m, 10*time.Minute + 13*time.Second, server.Modified, newer, older, true},
		{"the machine's step did not fail", kubeUpgrade(m), m, 10*time.Minute + 13*time.Second, server.Modified, newer, older, false},
		{"another machine", failed(kubeUpgrade(m)), other, 10*time.Minute + 13*time.Second, server.Modified, newer, older, false},
		{"after the step's time", failed(kubeUpgrade(m)), m, 10*time.Minute + CoverAfter + time.Second, server.Modified, newer, older, false},
		{"not from the request's version", failed(kubeUpgrade(m)), m, 10*time.Minute + 13*time.Second, server.Modified, clearOf("registry.k8s.io/kube-scheduler:v1.36.2"), older, false},
		{"the field removed", failed(kubeUpgrade(m)), m, 10*time.Minute + 13*time.Second, server.Removed, newer, nil, false},
		{"a before value as a digest", failed(kubeUpgrade(m)), m, 10*time.Minute + 13*time.Second, server.Modified, digest(), older, false},
		{"a Talos upgrade changes no field back", failed(talosUpgrade(m)), m, 10*time.Minute + 13*time.Second, server.Modified, clearOf("factory.talos.dev/installer/abc:v1.14.8"), clearOf("factory.talos.dev/installer/abc:v1.14.7"), false},
	}
	for _, c := range cases {
		path := "KubeSchedulerConfig.image"
		if c.r.Kind == server.UpgradeKindTalos {
			path = "machine.install.image"
		}
		ch := server.Change{Id: "ch-1", MachineId: &c.machine, ObservedAt: t0.Add(c.seen), Kind: c.kind, Path: path, Before: c.before, After: c.after}
		got := ownChanges([]server.Change{ch}, []server.UpgradeRequest{c.r}, now)["ch-1"] != ""
		if got != c.own {
			t.Errorf("%s: the upgrade's own %v, want %v", c.name, got, c.own)
		}
	}
}
