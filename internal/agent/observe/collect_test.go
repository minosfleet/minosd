package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/talostest"
)

// fakeTalos answers from memory. A string of it that holds "LEAK" must never
// be found in a snapshot.
type fakeTalos struct {
	// silent names a machine that accepts a call and never answers.
	silent    string
	members   []Member
	membersEr error
	versions  map[string]Version
	configs   map[string][]byte
	configEr  error
	// configReads counts the reads of each machine's configuration.
	configReads map[string]int
	// nodeIPs are the node IPs of the machines, by the address they are
	// asked at; a machine without one answers an error.
	nodeIPs map[string][]netip.Addr
	// down are machines every call of which fails.
	down map[string]bool
	// slowNodeIP names a machine whose node IP read never answers; the
	// rest of it answers.
	slowNodeIP string
	// etcd, when set, is the etcd member list every control plane answers.
	etcd []EtcdMember
	// kernels and boots are what each machine says of its kernel and boot
	// time; a machine without one answers an error.
	kernels map[string]string
	boots   map[string]time.Time
	closed  int
}

var errDown = errors.New("LEAK-machine-down")

func (f *fakeTalos) Close() error { f.closed++; return nil }
func (f *fakeTalos) Members(context.Context) ([]Member, error) {
	return f.members, f.membersEr
}
func (f *fakeTalos) Version(ctx context.Context, node string) (Version, error) {
	if err := ctx.Err(); err != nil {
		return Version{}, err
	}
	if f.down[node] {
		return Version{}, errDown
	}
	if node != "" && node == f.silent {
		<-ctx.Done()
		return Version{}, ctx.Err()
	}
	v, ok := f.versions[node]
	if !ok {
		return Version{}, errors.New("LEAK-version-error")
	}
	return v, nil
}
func (f *fakeTalos) MachineStatus(ctx context.Context, node string) (MachineStatus, error) {
	if f.down[node] {
		return MachineStatus{}, errDown
	}
	if node != "" && node == f.silent {
		<-ctx.Done()
		return MachineStatus{}, ctx.Err()
	}
	return MachineStatus{Stage: "running", Ready: false, Unmet: []UnmetCondition{{Name: "services", Reason: "LEAK reason sentence"}}}, nil
}
func (f *fakeTalos) Services(_ context.Context, node string) ([]Service, error) {
	if f.down[node] {
		return nil, errDown
	}
	return []Service{
		{ID: "kubelet", State: "Running", Healthy: true},
		{ID: "LEAK Service", State: "LEAK state with spaces", LastMessage: "LEAK message"},
	}, nil
}
func (f *fakeTalos) EtcdMembers(_ context.Context, node string) ([]EtcdMember, error) {
	if f.down[node] {
		return nil, errDown
	}
	if f.etcd != nil {
		return f.etcd, nil
	}
	return []EtcdMember{{ID: 0xabc, Hostname: "cp-1"}}, nil
}
func (f *fakeTalos) StaticPodStatuses(_ context.Context, node string) ([]StaticPodStatus, error) {
	if f.down[node] {
		return nil, errDown
	}
	return []StaticPodStatus{
		// A static pod whose name only begins like the API server's: never
		// taken for it, also when it comes first.
		{ID: "kube-system/kube-apiserver-proxy-LEAK-node-1", Ready: true, Images: []string{"registry.example.com/proxy:v9.9.9"}},
		{ID: "kube-system/kube-apiserver-LEAK-node-1", Ready: true, Images: []string{"registry.k8s.io/kube-apiserver:v1.35.0"},
			// What the upgrade engine reads of a container: never sent.
			Containers: []ContainerStatus{{Image: "registry.k8s.io/kube-apiserver:v1.35.0", Restarts: 7, Waiting: WaitingCrashLoop, LastFailed: true}}},
		{ID: "kube-system/kube-scheduler-LEAK-node-1", Images: []string{"LEAK not an image"}},
		// The node name of another machine: not this machine's pod.
		{ID: "kube-system/kube-controller-manager-other-node", Ready: true, Images: []string{"registry.k8s.io/kube-controller-manager:v1.35.0"}},
		// The owner's own static pod: never read into a snapshot.
		{ID: "kube-system/LEAK-owners-pod-cp-1", Ready: true, Images: []string{"registry.example.com/leak/owners:v1"}},
	}, nil
}
func (f *fakeTalos) KubeletImage(_ context.Context, node string) (string, error) {
	if f.down[node] {
		return "", errDown
	}
	return "ghcr.io/siderolabs/kubelet:v1.35.0", nil
}
func (f *fakeTalos) EtcdStatus(_ context.Context, node string) (EtcdStatus, error) {
	if f.down[node] {
		return EtcdStatus{}, errDown
	}
	return EtcdStatus{Version: "3.6.5", MemberID: 0xabc, Errors: 2, HasLeader: true}, nil
}
func (f *fakeTalos) KernelRelease(ctx context.Context, node string) (string, error) {
	if node != "" && node == f.silent {
		<-ctx.Done()
		return "", ctx.Err()
	}
	k, ok := f.kernels[node]
	if !ok || f.down[node] {
		return "", errors.New("LEAK-kernel-error")
	}
	return k, nil
}
func (f *fakeTalos) BootTime(ctx context.Context, node string) (time.Time, error) {
	if node != "" && node == f.silent {
		<-ctx.Done()
		return time.Time{}, ctx.Err()
	}
	b, ok := f.boots[node]
	if !ok || f.down[node] {
		return time.Time{}, errors.New("LEAK-boot-error")
	}
	return b, nil
}
func (f *fakeTalos) NodeIP(ctx context.Context, node string) ([]netip.Addr, error) {
	if node != "" && (node == f.silent || node == f.slowNodeIP) {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	ips, ok := f.nodeIPs[node]
	if !ok || f.down[node] {
		return nil, errors.New("LEAK-nodeip-error")
	}
	return ips, nil
}
func (f *fakeTalos) rawConfig(_ context.Context, node string) ([]byte, error) {
	if f.configReads != nil {
		f.configReads[node]++
	}
	if f.down[node] {
		return nil, errDown
	}
	if f.configEr != nil {
		return nil, f.configEr
	}
	return f.configs[node], nil
}

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (f *fakeTalos) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	return splitRead(f.rawConfig(ctx, node))
}

func generatedConfig(t *testing.T, mt machine.Type) []byte {
	t.Helper()
	in, err := talostest.NewInput("minosd-test", "https://10.255.0.1:6443", talostest.Kubernetes, talostest.Newest)
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(mt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func collector(f *fakeTalos, key *Key) *Collector {
	return &Collector{Open: func(context.Context) (TalosReader, error) { return f, nil }, Keys: StaticKey{key}}
}

func kinds(s Snapshot, machine string) map[string]int {
	out := map[string]int{}
	for _, o := range s.Objects {
		if o.Machine == machine {
			out[strings.SplitN(o.Kind, "/", 2)[0]+"/"]++
			out[o.Kind]++
		}
	}
	return out
}

func TestCollect(t *testing.T) {
	cp, w := "10.0.0.2", "10.0.0.3"
	f := &fakeTalos{
		members: []Member{
			{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(cp)}},
			{ID: "LEAK Node Name", Hostname: "LEAK Host", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(w)}},
		},
		versions: map[string]Version{cp: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}, w: {Tag: "LEAK tag", OS: "linux", Arch: "arm64"}},
		configs:  map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane), w: generatedConfig(t, machine.TypeWorker)},
	}
	key := testKey(t)
	snap, err := collector(f, key).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if f.closed != 1 {
		t.Errorf("the reader was closed %d times", f.closed)
	}
	if snap.KeyGen != key.Gen() {
		t.Errorf("the snapshot names key generation %q, the key is %q", snap.KeyGen, key.Gen())
	}
	out, err := json.Marshal(snap)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), "LEAK") {
		t.Errorf("a text that has no allowed form is in the snapshot")
	}
	if rePEM.Match(out) {
		t.Errorf("a PEM block is in the snapshot")
	}

	got := kinds(snap, cp)
	for kind, n := range map[string]int{KindMember: 1, KindVersion: 1, KindMachineStatus: 1, KindService: 2, KindEtcdMember: 1} {
		if got[kind] != n {
			t.Errorf("control plane: %d objects of %s, want %d", got[kind], kind, n)
		}
	}
	if got["config/"] < 10 {
		t.Errorf("control plane: %d configuration documents", got["config/"])
	}
	if kinds(snap, w)[KindEtcdMember] != 0 {
		t.Error("etcd was asked of a worker")
	}

	// The worker's version has no form of a version: no line, no list, so
	// its configuration is there, as digests and withheld fields only.
	var lineProblem bool
	for _, p := range snap.Problems {
		if p.Machine == w && p.What == WhatConfig && p.Code == ProblemLineNotSupported {
			lineProblem = true
		}
	}
	if !lineProblem {
		t.Errorf("no problem recorded for a machine without a Talos line: %+v", snap.Problems)
	}
	clearCP, clearW := 0, 0
	for _, o := range snap.Objects {
		if !strings.HasPrefix(o.Kind, ConfigKindPrefix) {
			continue
		}
		for _, fl := range o.Fields {
			if fl.Value.Kind == KindClear {
				if o.Machine == cp {
					clearCP++
				} else {
					clearW++
				}
			}
			if fl.Value.Kind == KindDigest && fl.Value.KeyGen != key.Gen() {
				t.Fatalf("a digest without the key generation at %s %s", o.Kind, fl.Path)
			}
		}
	}
	if clearCP == 0 || clearW != 0 {
		t.Errorf("clear configuration values: %d on the machine with a list, %d on the one without (want some, and none)", clearCP, clearW)
	}
}

func TestCollectFailsClosed(t *testing.T) {
	cp := "10.0.0.2"
	good := func() *fakeTalos {
		return &fakeTalos{
			members:  []Member{{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", Addresses: []netip.Addr{netip.MustParseAddr(cp)}}},
			versions: map[string]Version{cp: {Tag: "v1.14.5"}},
			configs:  map[string][]byte{cp: generatedConfig(t, machine.TypeWorker)},
		}
	}

	t.Run("no key, no snapshot", func(t *testing.T) {
		if _, err := collector(good(), nil).Collect(context.Background()); err == nil {
			t.Fatal("a snapshot was made without a digest key")
		}
		c := &Collector{Open: func(context.Context) (TalosReader, error) { return good(), nil }, Keys: failingKeys{}}
		if _, err := c.Collect(context.Background()); err == nil {
			t.Fatal("a snapshot was made although the key store failed")
		}
	})

	t.Run("a configuration that does not decode sends nothing of itself", func(t *testing.T) {
		f := good()
		f.configs[cp] = []byte("version: v1alpha1\nmachine:\n  type: worker\n  LEAKunknownField: LEAK-value\n")
		snap, err := collector(f, testKey(t)).Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		out, _ := json.Marshal(snap)
		if strings.Contains(string(out), "LEAK") || kinds(snap, cp)["config/"] != 0 {
			t.Error("something of an undecodable configuration is in the snapshot")
		}
		// The settings, made from the same configuration, say the same.
		if len(snap.Problems) != 2 || snap.Problems[0].Code != ProblemConfigNotUnderstood || snap.Problems[1] != (Problem{Machine: cp, What: WhatSettings, Code: ProblemConfigNotUnderstood}) {
			t.Errorf("problems: %+v", snap.Problems)
		}
		if _, err := ConfigObjects(cp, f.configs[cp], nil, testKey(t), true); !errors.Is(err, ErrConfigNotUnderstood) || strings.Contains(err.Error(), "LEAK") {
			t.Errorf("the error of an undecodable configuration: %v", err)
		}
	})

	t.Run("a document of a kind no supported line knows sends nothing of the configuration", func(t *testing.T) {
		// Talos 1.15 knows the kind, and so does the machinery of this
		// build; the hub refuses every object of a kind no list has.
		f := good()
		f.configs[cp] = append(append([]byte{}, f.configs[cp]...), []byte("\n---\napiVersion: v1alpha1\nkind: CPUScalingConfig\nname: LEAK-name\n")...)
		snap, err := collector(f, testKey(t)).Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		out, _ := json.Marshal(snap)
		if strings.Contains(string(out), "LEAK") || strings.Contains(string(out), "CPUScalingConfig") || kinds(snap, cp)["config/"] != 0 {
			t.Error("something of a configuration with a document of 1.15 is in the snapshot")
		}
		if len(snap.Problems) != 2 || snap.Problems[0].Code != ProblemConfigNotUnderstood || snap.Problems[1] != (Problem{Machine: cp, What: WhatSettings, Code: ProblemConfigNotUnderstood}) {
			t.Errorf("problems: %+v", snap.Problems)
		}
	})

	t.Run("an error's text never enters the snapshot", func(t *testing.T) {
		f := good()
		f.configEr = status.Error(codes.PermissionDenied, "LEAK-denied-message")
		f.membersEr = fmt.Errorf("LEAK-members-error")
		c := collector(f, testKey(t))
		c.Nodes = []string{cp}
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		out, _ := json.Marshal(snap)
		if strings.Contains(string(out), "LEAK") {
			t.Error("the text of an error is in the snapshot")
		}
		codesSeen := map[string]string{}
		for _, p := range snap.Problems {
			codesSeen[p.What] = p.Code
		}
		if codesSeen[WhatConfig] != ProblemDenied || codesSeen[KindMember] != ProblemRead {
			t.Errorf("problems: %+v", snap.Problems)
		}
	})

	t.Run("a panic in the pipeline sends nothing", func(t *testing.T) {
		p := &configPipeline{key: testKey(t), decide: func(*configPipeline, string, string, allowlist.ValueLeaf) Value { panic("LEAK-panic") }}
		objects, err := p.objects(cp, generatedConfig(t, machine.TypeWorker))
		if err == nil || objects != nil || strings.Contains(err.Error(), "LEAK") {
			t.Fatalf("after a panic: %d objects, error %v", len(objects), err)
		}
	})

	t.Run("nothing to read is an error", func(t *testing.T) {
		f := good()
		f.members = nil
		if _, err := collector(f, testKey(t)).Collect(context.Background()); err == nil {
			t.Fatal("a snapshot of no machine was made")
		}
		c := collector(f, testKey(t))
		c.Nodes = []string{"not an address LEAK"}
		if _, err := c.Collect(context.Background()); err == nil || strings.Contains(err.Error(), "LEAK") {
			t.Fatalf("a node that is not an address: %v", err)
		}
	})
}

// What Talos reports about the machines is held to the same rules as the
// configuration: no host name in clear out of the form of a DNS name, no
// address with a zone, and a machine that cannot be named by an address is
// a problem, not a silence.
func TestCollectMembers(t *testing.T) {
	a, b := "10.0.0.2", "10.0.0.4"
	zoned := netip.MustParseAddr("fe80::1%MinosdMarkerZone")
	f := &fakeTalos{
		members: []Member{
			{ID: "n1", Hostname: "hunter2-DB-Prod", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(a)}},
			{ID: "n2", Hostname: "hunter2_web_prod", MachineType: "worker", Addresses: []netip.Addr{zoned, netip.MustParseAddr(b)}},
			{ID: "n3", Hostname: "hunter2 only zoned", MachineType: "worker", Addresses: []netip.Addr{zoned}},
			{ID: "n4", Hostname: "hunter2-no-address.", MachineType: "worker"},
		},
		etcd:     []EtcdMember{{ID: 0xabc, Hostname: "hunter2.example.com."}},
		versions: map[string]Version{a: {Tag: "v1.14.5"}, b: {Tag: "v1.14.5"}},
		configs:  map[string][]byte{a: generatedConfig(t, machine.TypeControlPlane), b: generatedConfig(t, machine.TypeWorker)},
	}
	key := testKey(t)
	snap, err := collector(f, key).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out, _ := json.Marshal(snap)
	for _, text := range []string{"hunter2", "MinosdMarkerZone", "fe80::1%"} {
		if strings.Contains(string(out), text) {
			t.Errorf("LEAK: the text %q of a member is in the snapshot", text)
		}
	}
	machines := map[string]bool{}
	hostnames := 0
	for _, o := range snap.Objects {
		machines[o.Machine] = true
		if netip.MustParseAddr(o.Machine).Zone() != "" {
			t.Errorf("an object is named by an address with a zone")
		}
		for _, fl := range o.Fields {
			if (o.Kind == KindMember || o.Kind == KindEtcdMember) && fl.Path == "hostname" {
				hostnames++
				if fl.Value.Kind != KindDigest {
					t.Errorf("the host name of a %s is not a digest", o.Kind)
				}
			}
			if o.Kind == KindMember && o.Machine == b {
				switch fl.Path {
				case "addresses[0]":
					if fl.Value != key.Digest(KindMember, "addresses[]", []byte("s:"+zoned.String())) {
						t.Errorf("an address with a zone is not a digest")
					}
				case "addresses[1]":
					if fl.Value.Kind != KindClear || fl.Value.Clear != b {
						t.Errorf("a plain address is not in clear")
					}
				}
			}
		}
	}
	if len(machines) != 2 || !machines[a] || !machines[b] {
		t.Errorf("machines in the snapshot: %v, want %s and %s", machines, a, b)
	}
	if hostnames != 3 { // two members, one etcd member
		t.Errorf("%d host name fields, want 3", hostnames)
	}
	noAddress := 0
	for _, p := range snap.Problems {
		if p.What == KindMember && p.Code == ProblemNoAddress && p.Machine == "" {
			noAddress++
		}
	}
	if noAddress != 2 {
		t.Errorf("%d members without a usable address were recorded, want 2: %+v", noAddress, snap.Problems)
	}

	c := collector(f, key)
	c.Nodes = []string{"fe80::1%MinosdMarkerZone"}
	if _, err := c.Collect(context.Background()); err == nil || strings.Contains(err.Error(), "MinosdMarkerZone") {
		t.Errorf("a node with a zone was taken, or its text is in the error: %v", err)
	}
}

// A member's host name, and an etcd member's, leaves in clear only in the
// strict form of a DNS name: lower-case labels of letters, digits and inner
// "-", each of 1 to 63 characters, at most 253 in all, no trailing dot.
// Anything else leaves as the keyed digest it always was. The member's id
// (its node name) stays a digest whatever its form.
func TestCollectSendsAHostNameInClearOnlyInForm(t *testing.T) {
	label := strings.Repeat("h", 63)
	longest := label + "." + label + "." + label + "." + strings.Repeat("h", 61) // 253
	for _, c := range []struct {
		name  string
		clear bool
	}{
		{"cp-1", true},
		{"node-17.example.com", true},
		{"10", false},
		{"10.0.0.3", false},
		{"1.example.com", true},
		{label, true},
		{longest, true},
		{"CP-1", false},
		{"Cp-1", false},
		{"cp_1", false},
		{"cp 1", false},
		{"cp-1.", false},
		{".cp-1", false},
		{"-cp", false},
		{"cp-", false},
		{"a..b", false},
		{label + "h", false},
		{longest + "h", false},
		{"cp-1\n", false},
		{"user:pass@cp-1", false},
		{"key=value", false},
		{"", false},
	} {
		addr := "10.0.0.2"
		f := &fakeTalos{
			members:  []Member{{ID: c.name, Hostname: c.name, MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(addr)}}},
			versions: map[string]Version{addr: {Tag: "v1.14.5"}},
			configs:  map[string][]byte{addr: generatedConfig(t, machine.TypeControlPlane)},
			etcd:     []EtcdMember{{ID: 0xabc, Hostname: c.name}},
		}
		key := testKey(t)
		snap, err := collector(f, key).Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		seen := 0
		for _, o := range snap.Objects {
			if o.Kind != KindMember && o.Kind != KindEtcdMember {
				continue
			}
			for _, fl := range o.Fields {
				switch {
				case fl.Path == "id":
					if fl.Value != key.Digest(o.Kind, "id", []byte("s:"+c.name)) {
						t.Errorf("%q: the member's id is not its digest", c.name)
					}
				case fl.Path != "hostname":
				case c.clear:
					seen++
					if fl.Value.Kind != KindClear || fl.Value.Clear != c.name {
						t.Errorf("%q: the host name of a %s in the form of a DNS name is not in clear", c.name, o.Kind)
					}
				default:
					seen++
					if fl.Value != key.Digest(o.Kind, "hostname", []byte("s:"+c.name)) {
						t.Errorf("LEAK: %q: the host name of a %s out of form is not its digest", c.name, o.Kind)
					}
				}
			}
		}
		if seen != 2 {
			t.Errorf("%q: %d host name fields, want 2 (a member and an etcd member)", c.name, seen)
		}
		// A hub that does not take host names in clear is sent each one's
		// digest, and nothing else of the snapshot changes.
		without := WithoutHostNames(snap)
		if len(without.Objects) != len(snap.Objects) {
			t.Fatalf("%q: without host names, %d objects of %d", c.name, len(without.Objects), len(snap.Objects))
		}
		for i, o := range without.Objects {
			for j, fl := range o.Fields {
				if (o.Kind == KindMember || o.Kind == KindEtcdMember) && fl.Path == "hostname" {
					if fl.Value != key.Digest(o.Kind, "hostname", []byte("s:"+c.name)) {
						t.Errorf("%q: without host names, the host name of a %s is not its digest: %+v", c.name, o.Kind, fl.Value)
					}
				} else if fl != snap.Objects[i].Fields[j] {
					t.Errorf("%q: without host names, %s %s changed", c.name, o.Kind, fl.Path)
				}
			}
		}
	}
}

// A machine on two networks is named by, and read at, the address its
// kubelet registers (its node IP), not by the lowest of its addresses,
// which is the one Talos lists first. Without a node IP that is one of the
// member's own sendable addresses, it is named by its first address, or,
// when another machine answers there (its node IP is none of the member's
// addresses), by the next one; and nothing of the node IP leaves.
func TestCollectNamesAMachineByItsNodeIP(t *testing.T) {
	low, kubelet := "10.7.0.2", "10.8.0.2"
	// The zoned address is the member's own too: only its zone keeps it
	// from naming the machine.
	addrs := []netip.Addr{netip.MustParseAddr(low), netip.MustParseAddr(kubelet), netip.MustParseAddr("fd00::8"), netip.MustParseAddr("fd00::8%MinosdMarkerZone")}
	cases := []struct {
		name    string
		nodeIPs map[string][]netip.Addr
		want    string
	}{
		{"the node IP is one of the member's addresses", map[string][]netip.Addr{low: {netip.MustParseAddr(kubelet)}}, kubelet},
		{"the second of two node IPs is the member's", map[string][]netip.Addr{low: {netip.MustParseAddr("fd00::77"), netip.MustParseAddr(kubelet)}}, kubelet},
		{"the node IP cannot be read", nil, low},
		{"the node IP is none of the member's addresses", map[string][]netip.Addr{low: {netip.MustParseAddr("192.0.2.77")}}, kubelet},
		{"the node IP has a zone", map[string][]netip.Addr{low: {netip.MustParseAddr("fd00::8%MinosdMarkerZone")}}, low},
		{"Talos gives no node IP", map[string][]netip.Addr{low: {}}, low},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeTalos{
				members:  []Member{{ID: "n1", Hostname: "h", MachineType: "worker", Addresses: addrs}},
				versions: map[string]Version{low: {Tag: "v1.14.5"}, kubelet: {Tag: "v1.14.5"}},
				configs:  map[string][]byte{low: generatedConfig(t, machine.TypeWorker), kubelet: generatedConfig(t, machine.TypeWorker)},
				nodeIPs:  tc.nodeIPs,
			}
			snap, err := collector(f, testKey(t)).Collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			machines := map[string]bool{}
			for _, o := range snap.Objects {
				machines[o.Machine] = true
			}
			if len(machines) != 1 || !machines[tc.want] {
				t.Errorf("the machine is named %v, want %s", machines, tc.want)
			}
			got := kinds(snap, tc.want)
			for _, kind := range []string{KindMember, KindVersion, KindMachineStatus} {
				if got[kind] != 1 {
					t.Errorf("%d objects of %s at %s, want 1", got[kind], kind, tc.want)
				}
			}
			out, _ := json.Marshal(snap)
			for _, text := range []string{"192.0.2.77", "fd00::77", "MinosdMarkerZone", "LEAK"} {
				if strings.Contains(string(out), text) {
					t.Errorf("the text %q is in the snapshot", text)
				}
			}
		})
	}

	// A node named to the collector by a member's other address is that
	// member: it is not read a second time under its own name.
	f := &fakeTalos{
		members:  []Member{{ID: "n1", Hostname: "h", MachineType: "worker", Addresses: addrs}},
		versions: map[string]Version{low: {Tag: "v1.14.5"}, kubelet: {Tag: "v1.14.5"}},
		configs:  map[string][]byte{low: generatedConfig(t, machine.TypeWorker), kubelet: generatedConfig(t, machine.TypeWorker)},
		nodeIPs:  map[string][]netip.Addr{low: {netip.MustParseAddr(kubelet)}},
	}
	c := collector(f, testKey(t))
	c.Nodes = []string{low}
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range snap.Objects {
		if o.Machine != kubelet {
			t.Fatalf("an object of %s: the member was read again by its other address", o.Machine)
		}
	}
}

// Only the addresses the member object sends name a machine: the first
// maxAddresses. A node IP past them is not one.
func TestCollectNamesOnlyBySentAddresses(t *testing.T) {
	low, kubelet := "10.7.0.2", "10.8.0.2"
	addrs := []netip.Addr{netip.MustParseAddr(low)}
	for i := range maxAddresses + 1 {
		if i == maxAddresses {
			addrs = append(addrs, netip.MustParseAddr(kubelet))
			break
		}
		addrs = append(addrs, netip.MustParseAddr(fmt.Sprintf("10.9.0.%d", i+1)))
	}
	if len(addrs) != 34 {
		t.Fatalf("%d addresses", len(addrs))
	}
	f := &fakeTalos{
		members:  []Member{{ID: "n1", Hostname: "h", MachineType: "worker", Addresses: addrs}},
		versions: map[string]Version{low: {Tag: "v1.14.5"}, kubelet: {Tag: "v1.14.5"}},
		configs:  map[string][]byte{low: generatedConfig(t, machine.TypeWorker), kubelet: generatedConfig(t, machine.TypeWorker)},
		nodeIPs:  map[string][]netip.Addr{low: {netip.MustParseAddr(kubelet)}},
	}
	snap, err := collector(f, testKey(t)).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for _, o := range snap.Objects {
		if o.Machine != low {
			t.Fatalf("an object of %s: a node IP the member does not send named the machine", o.Machine)
		}
	}
}

// Two members with the same addresses are one machine, read once, at its
// node IP when that is read and at the first address otherwise. The second
// member sends no member object (the hub refuses one machine with two) and
// leaves the problem too-many of the kind member at that machine, once.
func TestTwoMembersAtOneNodeIP(t *testing.T) {
	low, kubelet := "10.7.0.2", "10.8.0.2"
	addrs := []netip.Addr{netip.MustParseAddr(low), netip.MustParseAddr(kubelet)}
	for _, tc := range []struct {
		name    string
		nodeIPs map[string][]netip.Addr
		at      string
	}{
		{"the node IP is read", map[string][]netip.Addr{low: {netip.MustParseAddr(kubelet)}}, kubelet},
		{"the node IP cannot be read", nil, low},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &fakeTalos{
				members: []Member{
					{ID: "n1", Hostname: "h", MachineType: "worker", Addresses: addrs},
					{ID: "n2", Hostname: "h", MachineType: "worker", Addresses: addrs},
					{ID: "n3", Hostname: "h", MachineType: "worker", Addresses: addrs},
				},
				versions: map[string]Version{low: {Tag: "v1.14.5"}, kubelet: {Tag: "v1.14.5"}},
				configs:  map[string][]byte{low: generatedConfig(t, machine.TypeWorker), kubelet: generatedConfig(t, machine.TypeWorker)},
				nodeIPs:  tc.nodeIPs,
			}
			snap, err := collector(f, testKey(t)).Collect(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			for _, o := range snap.Objects {
				if o.Machine != tc.at {
					t.Fatalf("an object of %s: a member was shown or read elsewhere than %s", o.Machine, tc.at)
				}
			}
			got := kinds(snap, tc.at)
			if got[KindMember] != 1 || got[KindVersion] != 1 {
				t.Errorf("at %s: %d members and %d versions, want 1 and 1", tc.at, got[KindMember], got[KindVersion])
			}
			want := []Problem{{Machine: tc.at, What: KindMember, Code: ProblemTooMany}}
			if !reflect.DeepEqual(snap.Problems, want) {
				t.Errorf("problems %+v, want %+v", snap.Problems, want)
			}
		})
	}
}

// What is kept of a node IP: never an address the member no longer has, it
// is forgotten when the member leaves the list, and a member list that
// could not be read forgets nothing.
func TestTheKeptNodeIPs(t *testing.T) {
	low, kubelet, other := "10.7.0.2", "10.8.0.2", "10.9.0.2"
	member := func(id string, addrs ...string) Member {
		m := Member{ID: id, Hostname: "h", MachineType: "worker"}
		for _, a := range addrs {
			m.Addresses = append(m.Addresses, netip.MustParseAddr(a))
		}
		return m
	}
	setup := func(t *testing.T) (*fakeTalos, *Collector) {
		f := &fakeTalos{
			members:  []Member{member("n1", low, kubelet)},
			versions: map[string]Version{low: {Tag: "v1.14.5"}, kubelet: {Tag: "v1.14.5"}, other: {Tag: "v1.14.5"}},
			configs:  map[string][]byte{low: generatedConfig(t, machine.TypeWorker), kubelet: generatedConfig(t, machine.TypeWorker), other: generatedConfig(t, machine.TypeWorker)},
			nodeIPs:  map[string][]netip.Addr{low: {netip.MustParseAddr(kubelet)}},
		}
		return f, collector(f, testKey(t))
	}
	named := func(t *testing.T, c *Collector) []string {
		t.Helper()
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, o := range snap.Objects {
			if o.Kind == KindMember {
				out = append(out, o.Machine)
			}
		}
		return out
	}
	want := func(t *testing.T, got []string, at string) {
		t.Helper()
		if len(got) != 1 || got[0] != at {
			t.Fatalf("the member is shown at %v, want %s", got, at)
		}
	}

	t.Run("an address the member lost is not used", func(t *testing.T) {
		f, c := setup(t)
		want(t, named(t, c), kubelet)
		f.members = []Member{member("n1", low, other)}
		f.nodeIPs = nil
		want(t, named(t, c), low)
	})
	t.Run("a member that left the list is forgotten", func(t *testing.T) {
		f, c := setup(t)
		want(t, named(t, c), kubelet)
		f.members = []Member{member("n2", other)}
		f.nodeIPs = nil
		want(t, named(t, c), other)
		f.members = []Member{member("n1", low, kubelet)}
		want(t, named(t, c), low)
	})
	t.Run("an address another machine took is not used", func(t *testing.T) {
		f, c := setup(t)
		f.nodeIPs[low] = addrs(low)
		want(t, named(t, c), low)
		// Another machine answers at the kept address, nobody at the other.
		f.nodeIPs[low] = addrs("192.0.2.77")
		want(t, named(t, c), kubelet)
	})
	t.Run("a machine that says it has no node IP is not named by an earlier one", func(t *testing.T) {
		f, c := setup(t)
		want(t, named(t, c), kubelet)
		f.nodeIPs[low] = nil
		want(t, named(t, c), low)
		f.nodeIPs = nil
		want(t, named(t, c), low)
	})
	t.Run("a member list that failed forgets nothing", func(t *testing.T) {
		f, c := setup(t)
		want(t, named(t, c), kubelet)
		f.members, f.membersEr = nil, errors.New("LEAK-members")
		if _, err := c.Collect(context.Background()); err == nil {
			t.Fatal("a snapshot without the member list and without a node to read")
		}
		f.members, f.membersEr = []Member{member("n1", low, kubelet)}, nil
		f.nodeIPs = nil
		want(t, named(t, c), kubelet)
	})
}

// A node IP read that never answers costs a quarter of the machine's
// deadline and no more: the rest of the machine is still read.
func TestASlowNodeIPLeavesTheMachineItsDeadline(t *testing.T) {
	a := "10.7.0.2"
	f := &fakeTalos{
		members:    []Member{{ID: "n1", Hostname: "h", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(a)}}},
		versions:   map[string]Version{a: {Tag: "v1.14.5"}},
		configs:    map[string][]byte{a: generatedConfig(t, machine.TypeWorker)},
		slowNodeIP: a,
	}
	c := collector(f, testKey(t))
	c.MachineTimeout = 400 * time.Millisecond
	snap, err := c.Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Problems) != 0 || kinds(snap, a)[KindVersion] != 1 {
		t.Errorf("a slow node IP read cost the machine: problems %+v", snap.Problems)
	}
}

// A machine keeps its name through passes that cannot read its node IP:
// only a read that answers renames it. Its problems stand under the name
// it keeps, so the hub does not take it for another machine.
func TestAMachineKeepsItsNameWhenItsNodeIPCannotBeRead(t *testing.T) {
	low, kubelet := "10.7.0.2", "10.8.0.2"
	f := &fakeTalos{
		members:  []Member{{ID: "n1", Hostname: "h", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(low), netip.MustParseAddr(kubelet)}}},
		versions: map[string]Version{low: {Tag: "v1.14.5"}, kubelet: {Tag: "v1.14.5"}},
		configs:  map[string][]byte{low: generatedConfig(t, machine.TypeWorker), kubelet: generatedConfig(t, machine.TypeWorker)},
		nodeIPs:  map[string][]netip.Addr{low: {netip.MustParseAddr(kubelet)}},
	}
	c := collector(f, testKey(t))
	pass := func(t *testing.T, want string, wantProblems bool) {
		t.Helper()
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		for _, o := range snap.Objects {
			if o.Machine != want {
				t.Fatalf("an object of %s, want every object at %s", o.Machine, want)
			}
		}
		if kinds(snap, want)[KindMember] != 1 {
			t.Fatalf("the member is not shown at %s", want)
		}
		for _, p := range snap.Problems {
			if p.Machine != want {
				t.Fatalf("a problem of %s, want every problem at %s: %+v", p.Machine, want, snap.Problems)
			}
		}
		if wantProblems != (len(snap.Problems) > 0) {
			t.Fatalf("problems %+v, want some: %v", snap.Problems, wantProblems)
		}
	}
	t.Run("read", func(t *testing.T) { pass(t, kubelet, false) })
	t.Run("the machine is down", func(t *testing.T) {
		f.down = map[string]bool{low: true, kubelet: true}
		pass(t, kubelet, true)
		f.down = nil
	})
	t.Run("only the node IP fails", func(t *testing.T) {
		kept := f.nodeIPs
		f.nodeIPs = nil
		pass(t, kubelet, false)
		f.nodeIPs = kept
	})
	t.Run("another machine answers at its first address", func(t *testing.T) {
		f.nodeIPs = map[string][]netip.Addr{low: {netip.MustParseAddr("192.0.2.77")}}
		pass(t, kubelet, false)
	})
	t.Run("a read that answers otherwise renames", func(t *testing.T) {
		f.nodeIPs = map[string][]netip.Addr{low: {netip.MustParseAddr(low)}}
		pass(t, low, false)
	})
	t.Run("and then a failed read keeps the new name", func(t *testing.T) {
		f.nodeIPs = nil
		pass(t, low, false)
	})
}

// A pass has limits of its own: one machine that never answers costs its
// deadline and no more, and what Talos answers is not trusted to be small.
func TestCollectLimits(t *testing.T) {
	a, b := "10.0.0.2", "10.0.0.3"
	fresh := func() *fakeTalos {
		return &fakeTalos{
			members: []Member{
				{ID: "n1", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(a)}},
				{ID: "n2", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(b)}},
			},
			versions: map[string]Version{a: {Tag: "v1.14.5"}, b: {Tag: "v1.14.5"}},
			configs:  map[string][]byte{a: generatedConfig(t, machine.TypeWorker), b: generatedConfig(t, machine.TypeWorker)},
		}
	}
	has := func(s Snapshot, machine, what, code string) bool {
		for _, p := range s.Problems {
			if p.Machine == machine && p.What == what && p.Code == code {
				return true
			}
		}
		return false
	}

	t.Run("a machine that never answers", func(t *testing.T) {
		f := fresh()
		f.silent = a
		c := collector(f, testKey(t))
		c.MachineTimeout = 100 * time.Millisecond
		start := time.Now()
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("the pass took %s with a deadline of %s per machine", d, c.MachineTimeout)
		}
		if !has(snap, a, KindVersion, ProblemRead) || !has(snap, a, KindMachineStatus, ProblemRead) {
			t.Errorf("the silent machine left no problems: %+v", snap.Problems)
		}
		if kinds(snap, b)[KindVersion] != 1 || kinds(snap, b)["config/"] == 0 {
			t.Error("the machine after the silent one was not read")
		}
	})

	t.Run("a pass that is called off gives no snapshot", func(t *testing.T) {
		f := fresh()
		f.silent = a
		ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
		defer cancel()
		if snap, err := collector(f, testKey(t)).Collect(ctx); err == nil {
			t.Errorf("a stopped pass gave a snapshot with %d objects", len(snap.Objects))
		}
	})

	t.Run("more machines than a pass reads", func(t *testing.T) {
		c := collector(fresh(), testKey(t))
		c.MaxMachines = 1
		snap, err := c.Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if len(kinds(snap, a)) == 0 || len(kinds(snap, b)) != 0 || !has(snap, "", KindMember, ProblemTooMany) {
			t.Errorf("with a limit of one machine: %v, %v, %+v", kinds(snap, a), kinds(snap, b), snap.Problems)
		}
	})

	t.Run("a configuration larger than a pass reads", func(t *testing.T) {
		f := fresh()
		f.configs[a] = append(f.configs[a], make([]byte, MaxConfigBytes)...)
		snap, err := collector(f, testKey(t)).Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if kinds(snap, a)["config/"] != 0 || !has(snap, a, WhatConfig, ProblemTooLarge) || kinds(snap, b)["config/"] == 0 {
			t.Errorf("an oversized configuration: %+v", snap.Problems)
		}
	})
}

type failingKeys struct{}

func (failingKeys) Key(context.Context) (*Key, error) { return nil, errors.New("no key today") }

// Equal values at one place give equal digests, and the place and the key
// are part of the digest.
func TestDigest(t *testing.T) {
	k1, k2 := testKey(t), testKey(t)
	a := k1.Digest("config/K", "a.b", []byte("s:v"))
	if a != k1.Digest("config/K", "a.b", []byte("s:v")) {
		t.Error("the same value at the same place has two digests")
	}
	for name, other := range map[string]Value{
		"another value": k1.Digest("config/K", "a.b", []byte("s:w")),
		"another path":  k1.Digest("config/K", "a.c", []byte("s:v")),
		"another kind":  k1.Digest("config/L", "a.b", []byte("s:v")),
		"another key":   k2.Digest("config/K", "a.b", []byte("s:v")),
	} {
		if other.Digest == a.Digest {
			t.Errorf("%s gives the same digest", name)
		}
	}
	if a.Kind != KindDigest || a.KeyGen != k1.Gen() || a.Clear != "" {
		t.Errorf("a digest value: %+v", a.Kind)
	}
	// The key prints as its generation, whatever the verb, as a pointer, as
	// a copy of the value and inside another value.
	bytesOf := []string{
		fmt.Sprintf("%d %d %d", k1.key[0], k1.key[1], k1.key[2]),
		fmt.Sprintf("%x", k1.key[:4]), fmt.Sprintf("%X", k1.key[:4]),
		fmt.Sprintf("%q", k1.key[:4]),
	}
	held := struct {
		K  Key
		P  *Key
		KS KeyStore
	}{*k1, k1, StaticKey{k1}}
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%x", "%X", "%d", "%q", "%o", "%b"} {
		for _, x := range []any{k1, *k1, held, &held, []Key{*k1}, map[string]*Key{"k": k1}} {
			s := fmt.Sprintf(verb, x)
			for _, b := range bytesOf {
				if strings.Contains(s, b) {
					t.Errorf("a key printed with %s as %T shows its bytes", verb, x)
				}
			}
			if !strings.Contains(s, k1.Gen()) {
				t.Errorf("a key printed with %s as %T does not name its generation", verb, x)
			}
		}
	}
	if s := fmt.Sprintln(*k1, k1); strings.Count(s, k1.Gen()) != 2 {
		t.Errorf("a printed key: %d bytes", len(s))
	}
	js, err := json.Marshal(k1)
	if err != nil || string(js) != "{}" {
		t.Errorf("a key written as JSON: %s %v", js, err)
	}
	if (Value{}).Kind == KindClear {
		t.Error("the zero value is in clear")
	}
}

// A machine's kernel release and boot time go with its version and its
// status: in clear in their forms, a kernel release of another form as a
// digest, and a read that fails or hangs leaves the field out with nothing
// else of the machine missing and no problem. A hub that does not take
// them is sent neither (WithoutKernelAndBoot).
func TestTheKernelAndTheBootTime(t *testing.T) {
	cp := "10.0.0.2"
	booted := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
	fake := func() *fakeTalos {
		return &fakeTalos{
			members:  []Member{{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", Addresses: []netip.Addr{netip.MustParseAddr(cp)}}},
			versions: map[string]Version{cp: {Tag: "v1.14.5"}},
			configs:  map[string][]byte{cp: generatedConfig(t, machine.TypeWorker)},
			kernels:  map[string]string{cp: "6.18.5-talos"},
			boots:    map[string]time.Time{cp: booted},
		}
	}
	of := func(t *testing.T, s Snapshot, kind, path string) (Value, bool) {
		t.Helper()
		for _, o := range s.Objects {
			if o.Machine == cp && o.Kind == kind {
				for _, f := range o.Fields {
					if f.Path == path {
						return f.Value, true
					}
				}
				return Value{}, false
			}
		}
		t.Fatalf("no %s object", kind)
		return Value{}, false
	}
	collect := func(t *testing.T, f *fakeTalos) Snapshot {
		t.Helper()
		snap, err := collector(f, testKey(t)).Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return snap
	}

	snap := collect(t, fake())
	if v, _ := of(t, snap, KindVersion, "kernel"); v.Kind != KindClear || v.Clear != "6.18.5-talos" {
		t.Errorf("the kernel: %+v", v)
	}
	if v, _ := of(t, snap, KindMachineStatus, "bootTime"); v.Kind != KindClear || v.Clear != "1796112000" {
		t.Errorf("the boot time: %+v", v)
	}
	without := WithoutKernelAndBoot(snap)
	if _, ok := of(t, without, KindVersion, "kernel"); ok {
		t.Error("the kernel is sent to a hub that does not take it")
	}
	if _, ok := of(t, without, KindMachineStatus, "bootTime"); ok {
		t.Error("the boot time is sent to a hub that does not take it")
	}
	if v, ok := of(t, without, KindVersion, "tag"); !ok || v.Clear != "v1.14.5" {
		t.Error("the version went with the kernel")
	}

	f := fake()
	f.kernels[cp] = "LEAK a sentence, not a release"
	f.boots[cp] = time.Unix(12, 0) // a clock that was wrong at boot
	snap = collect(t, f)
	if v, _ := of(t, snap, KindVersion, "kernel"); v.Kind != KindDigest {
		t.Errorf("a kernel release of another form: %+v", v)
	}
	if _, ok := of(t, snap, KindMachineStatus, "bootTime"); ok {
		t.Error("a boot time before 2001 is sent")
	}

	f = fake()
	f.kernels, f.boots = nil, nil
	snap = collect(t, f)
	if _, ok := of(t, snap, KindVersion, "kernel"); ok {
		t.Error("a kernel that could not be read is sent")
	}
	if _, ok := of(t, snap, KindMachineStatus, "bootTime"); ok {
		t.Error("a boot time that could not be read is sent")
	}
	for _, p := range snap.Problems {
		if p.What == KindVersion || p.What == KindMachineStatus {
			t.Errorf("a failed optional read left a problem: %+v", p)
		}
	}
	if out, _ := json.Marshal(snap); strings.Contains(string(out), "LEAK") {
		t.Error("an error's text is in the snapshot")
	}
}

// with115Field is a configuration with a field only Talos 1.15 has, in a
// kind 1.13 and 1.14 have: what a machine upgraded in place with talosctl
// may hold.
func with115Field(raw []byte) []byte {
	return append(append([]byte{}, raw...), []byte("\n---\napiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\nurl: tcp://192.0.2.1:5000/\nextraTags:\n  site: one\n")...)
}

// A machine of a line newer than the newest supported one costs only
// itself: its configuration is not read, it alone says so, and the rest of
// the cluster reports as before, all of it taken by the hub.
func TestAMachineOfALineBeyondTheNewestCostsOnlyItself(t *testing.T) {
	cp, w := "10.0.0.2", "10.0.0.3"
	f := &fakeTalos{
		members: []Member{
			{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(cp)}},
			{ID: "w-1", Hostname: "w-1", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(w)}},
		},
		versions:    map[string]Version{cp: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}, w: {Tag: "v1.15.0", OS: "linux", Arch: "arm64"}},
		configs:     map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane), w: with115Field(generatedConfig(t, machine.TypeWorker))},
		configReads: map[string]int{},
	}
	snap, err := collector(f, testKey(t)).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checked(t, snap)
	if got := kinds(snap, w); got["config/"] != 0 || got["settings/"] != 0 {
		t.Errorf("the 1.15 machine sent its configuration: %v", got)
	}
	if f.configReads[w] != 0 {
		t.Errorf("the 1.15 machine's configuration was read %d times", f.configReads[w])
	}
	var mine []Problem
	for _, p := range snap.Problems {
		if p.Machine == w {
			mine = append(mine, p)
		} else if p.What == WhatConfig || p.What == WhatSettings {
			t.Errorf("another machine says of its configuration: %+v", p)
		}
	}
	want := []Problem{{Machine: w, What: WhatConfig, Code: ProblemLineNotSupported}, {Machine: w, What: WhatSettings, Code: ProblemLineNotSupported}}
	if !slices.Equal(mine, want) {
		t.Errorf("the 1.15 machine's problems: %+v, want %+v", mine, want)
	}
	if got := kinds(snap, cp); got["config/"] == 0 || got["settings/"] == 0 {
		t.Errorf("the 1.14 machine's configuration is not sent: %v", got)
	}
}

// A field no list of the hub has, from a machine whose version is not
// known: the agent sends nothing of that configuration, which the hub
// would refuse with the cluster's snapshot, and the rest is taken.
func TestAFieldNoListHasSendsNothingOfTheConfiguration(t *testing.T) {
	cp, w := "10.0.0.2", "10.0.0.3"
	f := &fakeTalos{
		members: []Member{
			{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(cp)}},
			{ID: "w-1", Hostname: "w-1", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(w)}},
		},
		versions: map[string]Version{cp: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}},
		configs:  map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane), w: with115Field(generatedConfig(t, machine.TypeWorker))},
	}
	snap, err := collector(f, testKey(t)).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checked(t, snap)
	if got := kinds(snap, w); got["config/"] != 0 {
		t.Errorf("a configuration with a field no list has was sent: %v", got)
	}
	if got := kinds(snap, cp); got["config/"] == 0 {
		t.Errorf("the other machine's configuration is not sent: %v", got)
	}
	if _, err := ConfigObjects(w, f.configs[w], nil, testKey(t), true); !errors.Is(err, ErrConfigNotUnderstood) {
		t.Errorf("ConfigObjects of it: %v, want ErrConfigNotUnderstood", err)
	}
}

// A user and group a container runs as leave in clear, as the list of the
// line says: Talos 1.14 types them int32, the linked machinery uint32, and
// the value is the same number.
func TestARunAsIDLeavesInClearWhateverItsIntegerType(t *testing.T) {
	list, err := allowlist.Load("1.14")
	if err != nil {
		t.Fatal(err)
	}
	raw := append(generatedConfig(t, machine.TypeWorker), []byte("\n---\napiVersion: v1alpha1\nkind: ContainerConfig\nname: app\nimage: registry.example.com/app:v1\nrunAs:\n  uid: 1000\n  gid: 2000\n")...)
	objects, err := ConfigObjects("10.0.0.3", raw, list, testKey(t), true)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]Value{}
	for _, o := range objects {
		if o.Kind == ConfigKindPrefix+"ContainerConfig" {
			for _, f := range o.Fields {
				got[f.Path] = f.Value
			}
		}
	}
	for path, want := range map[string]string{"runAs.uid": "1000", "runAs.gid": "2000"} {
		if v := got[path]; v.Kind != KindClear || v.Clear != want {
			t.Errorf("%s: %+v, want %s in clear", path, v, want)
		}
	}
}

// A machine of a supported line whose configuration holds a YAML date
// without quotes in an untyped field, which the Talos 1.15 library cannot
// copy: the machine answered, so its configuration and settings are said to
// be not understood, not a failed read, and the rest of it is sent.
func TestADateTheLibraryCannotCopyIsNotUnderstoodNotAFailedRead(t *testing.T) {
	cp, w := "10.0.0.2", "10.0.0.3"
	dated := bytes.Replace(generatedConfig(t, machine.TypeWorker), []byte("\nmachine:\n"),
		[]byte("\nmachine:\n    baseRuntimeSpecOverrides:\n        annotations:\n            since: 2024-01-01\n"), 1)
	f := &fakeTalos{
		members: []Member{
			{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(cp)}},
			{ID: "w-1", Hostname: "w-1", MachineType: "worker", Addresses: []netip.Addr{netip.MustParseAddr(w)}},
		},
		versions: map[string]Version{cp: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}, w: {Tag: "v1.14.5", OS: "linux", Arch: "arm64"}},
		configs:  map[string][]byte{cp: generatedConfig(t, machine.TypeControlPlane), w: dated},
	}
	if !bytes.Contains(dated, []byte("since: 2024-01-01")) {
		t.Fatal("the date was not planted")
	}
	snap, err := collector(f, testKey(t)).Collect(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	checked(t, snap)
	var mine []Problem
	for _, p := range snap.Problems {
		if p.Machine == w && (p.What == WhatConfig || p.What == WhatSettings) {
			mine = append(mine, p)
		}
	}
	want := []Problem{{Machine: w, What: WhatConfig, Code: ProblemConfigNotUnderstood}, {Machine: w, What: WhatSettings, Code: ProblemConfigNotUnderstood}}
	if !slices.Equal(mine, want) {
		t.Errorf("the machine's problems: %+v, want %+v", mine, want)
	}
	if got := kinds(snap, w); got["config/"] != 0 || got["settings/"] != 0 {
		t.Errorf("something of the configuration was sent: %v", got)
	}
}
