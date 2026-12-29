package observe_test

// A pass over a cluster whose Talos API fails: one machine of several, one
// call of a machine, a machine that takes a call and never answers, the
// member list, and a machine configuration that arrives damaged.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/faults"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
	"github.com/minosfleet/minosd/internal/talostest"
)

const cp, w1, w2 = "10.0.0.2", "10.0.0.3", "10.0.0.4"

// cluster is three machines that answer from memory.
type cluster struct{ configs map[string][]byte }

func newCluster(t *testing.T) *cluster {
	t.Helper()
	in, err := talostest.NewInput("faults", "https://10.255.0.1:6443", talostest.Kubernetes, talostest.Newest)
	if err != nil {
		t.Fatal(err)
	}
	c := &cluster{configs: map[string][]byte{}}
	for addr, mt := range map[string]machine.Type{cp: machine.TypeControlPlane, w1: machine.TypeWorker, w2: machine.TypeWorker} {
		p, err := in.Config(mt)
		if err != nil {
			t.Fatal(err)
		}
		if c.configs[addr], err = p.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled)); err != nil {
			t.Fatal(err)
		}
	}
	return c
}

func (c *cluster) Close() error { return nil }
func (c *cluster) Members(context.Context) ([]observe.Member, error) {
	var out []observe.Member
	for _, a := range []string{cp, w1, w2} {
		out = append(out, observe.Member{ID: "node-" + a, Hostname: "host-" + a, MachineType: "worker",
			Addresses: []netip.Addr{netip.MustParseAddr(a)}, ControlPlane: a == cp})
	}
	return out, nil
}
func (c *cluster) Version(context.Context, string) (observe.Version, error) {
	return observe.Version{Tag: "v1.14.5", OS: "Talos", Arch: "amd64"}, nil
}
func (c *cluster) MachineStatus(context.Context, string) (observe.MachineStatus, error) {
	return observe.MachineStatus{Stage: "running", Ready: true}, nil
}
func (c *cluster) Services(context.Context, string) ([]observe.Service, error) {
	return []observe.Service{{ID: "apid", State: "Running", Healthy: true}}, nil
}
func (c *cluster) EtcdMembers(context.Context, string) ([]observe.EtcdMember, error) {
	return []observe.EtcdMember{{ID: 7, Hostname: "host-" + cp}}, nil
}

func (*cluster) StaticPodStatuses(context.Context, string) ([]observe.StaticPodStatus, error) {
	return []observe.StaticPodStatus{{ID: "kube-system/kube-apiserver-node-" + cp, Ready: true, Images: []string{"registry.k8s.io/kube-apiserver:v1.35.0"}}}, nil
}
func (*cluster) KubeletImage(context.Context, string) (string, error) {
	return "ghcr.io/siderolabs/kubelet:v1.35.0", nil
}
func (*cluster) EtcdStatus(context.Context, string) (observe.EtcdStatus, error) {
	return observe.EtcdStatus{Version: "3.6.5", MemberID: 1, HasLeader: true}, nil
}
func (*cluster) NodeIP(_ context.Context, node string) ([]netip.Addr, error) {
	return []netip.Addr{netip.MustParseAddr(node)}, nil
}

func (c *cluster) rawConfig(_ context.Context, node string) ([]byte, error) {
	return c.configs[node], nil
}

// MachineConfig is the fake's configuration, split as the agent's reader splits it.
func (c *cluster) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	return splitRead(c.rawConfig(ctx, node))
}

// The parts of a machine a pass reads, by the name a Problem gives them.
func parts(addr string) []string {
	p := []string{observe.KindVersion, observe.KindMachineStatus, observe.KindService, observe.WhatConfig, observe.KindKubeletStatus}
	if addr == cp {
		p = append(p, observe.KindEtcdMember, observe.KindStaticPod, observe.KindEtcdStatus)
	}
	return p
}

var partOf = map[string]string{
	faults.Version: observe.KindVersion, faults.MachineStatus: observe.KindMachineStatus,
	faults.Services: observe.KindService, faults.EtcdMembers: observe.KindEtcdMember, faults.MachineConfig: observe.WhatConfig,
	faults.StaticPodStatuses: observe.KindStaticPod, faults.KubeletImage: observe.KindKubeletStatus, faults.EtcdStatus: observe.KindEtcdStatus,
}

// onControlPlanes are the methods only a control plane machine is read with.
var onControlPlanes = map[string]bool{faults.EtcdMembers: true, faults.StaticPodStatuses: true, faults.EtcdStatus: true}

// accounted returns the parts of the machines that the snapshot neither
// holds nor names in a problem: what a pass dropped without a word.
func accounted(s observe.Snapshot, addrs ...string) []string {
	have := map[string]bool{}
	for _, o := range s.Objects {
		kind := o.Kind
		if !strings.HasPrefix(kind, "talos/") {
			kind = observe.WhatConfig
		}
		have[o.Machine+" "+kind] = true
	}
	for _, p := range s.Problems {
		have[p.Machine+" "+p.What] = true
	}
	var missing []string
	for _, a := range addrs {
		for _, part := range parts(a) {
			if !have[a+" "+part] {
				missing = append(missing, a+" "+part)
			}
		}
	}
	return missing
}

func problemOf(s observe.Snapshot, addr, what string) (observe.Problem, bool) {
	for _, p := range s.Problems {
		if p.Machine == addr && p.What == what {
			return p, true
		}
	}
	return observe.Problem{}, false
}

func collect(t *testing.T, r observe.TalosReader, nodes ...string) (observe.Snapshot, error) {
	t.Helper()
	key, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	c := &observe.Collector{Open: func(context.Context) (observe.TalosReader, error) { return r, nil },
		Keys: observe.StaticKey{K: key}, Nodes: nodes, MachineTimeout: 100 * time.Millisecond}
	return c.Collect(context.Background())
}

// objectsOf counts the objects of a machine by kind.
func objectsOf(s observe.Snapshot, machine string) map[string]int {
	out := map[string]int{}
	for _, o := range s.Objects {
		if o.Machine == machine {
			out[o.Kind]++
		}
	}
	return out
}

func jsonOf(t *testing.T, s observe.Snapshot) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// Every call of one machine of three failing, in every way: the snapshot
// holds the other machines whole and names the failed part of that one
// with its class; nothing is dropped without a problem, and the error's
// text is not in it.
func TestAFailingMachineIsNamedNotDropped(t *testing.T) {
	c := newCluster(t)
	for _, method := range faults.TalosMethods {
		for _, tc := range []struct {
			name  string
			fault faults.TalosFault
			code  string
		}{
			{"unreachable", faults.TalosFault{Err: faults.Unreachable}, observe.ProblemRead},
			{"denied", faults.TalosFault{Err: faults.Denied}, observe.ProblemDenied},
			{"no answer", faults.TalosFault{Hang: true}, observe.ProblemRead},
		} {
			t.Run(method+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				addr := w1
				if onControlPlanes[method] {
					addr = cp
				}
				r := &faults.Talos{Inner: c}
				r.Fail(method, addr, tc.fault)
				s, err := collect(t, r)
				if err != nil {
					t.Fatalf("one machine failing cost the whole snapshot: %v", err)
				}
				if m := accounted(s, cp, w1, w2); len(m) != 0 {
					t.Fatalf("parts neither in the snapshot nor named as problems: %v", m)
				}
				if method == faults.NodeIP {
					// Nothing of the machine is missing, also when the read
					// hangs: it has a quarter of the machine's deadline.
					if len(s.Problems) != 0 {
						t.Fatalf("a failed node IP read left problems: %+v", s.Problems)
					}
					if kinds := objectsOf(s, addr); kinds[observe.KindVersion] == 0 || kinds[observe.KindMember] == 0 {
						t.Fatalf("the machine is not in the snapshot under %s: %v", addr, kinds)
					}
					return
				}
				p, ok := problemOf(s, addr, partOf[method])
				if !ok || p.Code != tc.code {
					t.Fatalf("the failed part is named %+v, %v; want code %s", p, ok, tc.code)
				}
				// A machine whose version is unknown sends its configuration
				// as digests only, and says so.
				want := 1
				if method == faults.Version {
					if _, ok := problemOf(s, addr, observe.WhatConfig); !ok {
						t.Fatal("a configuration of an unknown version is not named")
					}
					want = 2
				}
				// The settings, made from the configuration, are named not
				// read whenever the configuration was not read or its line
				// is unknown.
				if method == faults.Version || partOf[method] == observe.WhatConfig {
					if _, ok := problemOf(s, addr, observe.WhatSettings); !ok {
						t.Fatal("settings that were not made are not named")
					}
					want++
				}
				if len(s.Problems) != want {
					t.Fatalf("problems beyond the failed part: %+v", s.Problems)
				}
				if strings.Contains(jsonOf(t, s), faults.Canary) {
					t.Fatal("the snapshot quotes the error of the Talos API")
				}
			})
		}
	}
}

// Every machine failing every call: a snapshot that is all problems, one
// for every part of every machine, never one that reads as a quiet
// cluster.
func TestAllMachinesFailing(t *testing.T) {
	r := &faults.Talos{Inner: newCluster(t)}
	for _, m := range faults.TalosMethods {
		r.Fail(m, "", faults.TalosFault{Err: faults.Unreachable})
	}
	s, err := collect(t, r)
	if err != nil {
		t.Fatal(err)
	}
	if m := accounted(s, cp, w1, w2); len(m) != 0 {
		t.Fatalf("parts dropped without a problem: %v", m)
	}
	for _, o := range s.Objects {
		if o.Kind != observe.KindMember {
			t.Fatalf("an object of a machine that answered nothing: %+v", o)
		}
	}
}

// The member list failing: with nodes named the pass reads them and says
// that the list failed; without, there is no snapshot at all. Without the
// list a named node is not known as a control plane machine, so its etcd
// members, its static pods and etcd's version are not read: the problem of
// the list stands for that.
func TestTheMemberListFailing(t *testing.T) {
	for _, f := range []faults.TalosFault{{Err: faults.Unreachable}, {Hang: true}} {
		r := &faults.Talos{Inner: newCluster(t)}
		r.Fail(faults.Members, "", f)
		if _, err := collect(t, r); err == nil {
			t.Fatal("a snapshot without the member list and without a node to read")
		}
		s, err := collect(t, r, cp)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := problemOf(s, "", observe.KindMember); !ok {
			t.Fatalf("the failed member list is not named: %+v", s.Problems)
		}
		want := []string{cp + " " + observe.KindEtcdMember, cp + " " + observe.KindStaticPod, cp + " " + observe.KindEtcdStatus}
		if m := accounted(s, cp); strings.Join(m, ",") != strings.Join(want, ",") {
			t.Fatalf("parts dropped without a problem: %v", m)
		}
	}
}

// windows returns runs of sixteen characters of a text that a leak of any
// part of it would carry: its start, its middle and its end, line by line.
func windows(text string) []string {
	var out []string
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 16 || strings.HasPrefix(line, "-----") {
			continue
		}
		out = append(out, line[:16], line[len(line)/2-8:len(line)/2+8], line[len(line)-16:])
	}
	return out
}

// leaves records every text of a loaded configuration by its path: the
// strings, and the byte slices as the bytes they hold (a key as PEM text).
func leaves(v reflect.Value, path string, out map[string]string) {
	switch v.Kind() {
	case reflect.Pointer, reflect.Interface:
		if !v.IsNil() {
			leaves(v.Elem(), path, out)
		}
	case reflect.Struct:
		for i := range v.NumField() {
			if v.Type().Field(i).IsExported() {
				leaves(v.Field(i), path+"."+v.Type().Field(i).Name, out)
			}
		}
	case reflect.Slice, reflect.Array:
		if v.Type().Elem().Kind() == reflect.Uint8 {
			b := make([]byte, v.Len())
			for i := range b {
				b[i] = byte(v.Index(i).Uint())
			}
			out[path] = string(b)
			return
		}
		for i := range v.Len() {
			leaves(v.Index(i), fmt.Sprintf("%s[%d]", path, i), out)
		}
	case reflect.Map:
		for _, k := range v.MapKeys() {
			leaves(v.MapIndex(k), fmt.Sprintf("%s[%v]", path, k), out)
		}
	case reflect.String:
		out[path] = v.String()
	}
}

// secretsOf returns runs of the secret values of a configuration in every
// form the pipeline may hold or send them: as the YAML writes them, and as
// the loaded configuration holds them, which is where the Talos machinery's
// redaction changes or removes a field (a private key as PEM text, whose
// lines are another base64).
func secretsOf(t *testing.T, raw []byte) []string {
	t.Helper()
	var out []string
	for _, line := range strings.Split(string(raw), "\n") {
		k, v, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok {
			continue
		}
		switch strings.TrimPrefix(k, "- ") {
		case "key", "token", "secret", "clusterSecret", "privateKey", "aescbcEncryptionSecret", "secretboxEncryptionSecret":
			if v = strings.Trim(v, `"' `); len(v) >= 16 {
				out = append(out, windows(v)...)
			}
		}
	}
	loaded, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	before, after := map[string]string{}, map[string]string{}
	for i, d := range loaded.Documents() {
		leaves(reflect.ValueOf(d), strconv.Itoa(i), before)
	}
	for i, d := range loaded.RedactSecrets("REDACTED").Documents() {
		leaves(reflect.ValueOf(d), strconv.Itoa(i), after)
	}
	values, keys := 0, 0
	for path, v := range before {
		if w, ok := after[path]; (ok && w == v) || len(v) < 16 {
			continue
		}
		values++
		if strings.Contains(v, "PRIVATE KEY") {
			keys++
		}
		out = append(out, windows(v)...)
	}
	if values < 5 || keys < 3 {
		t.Fatalf("the redaction changed only %d values, %d of them private keys, of a generated configuration", values, keys)
	}
	return out
}

// The configuration of the control plane machine arriving cut short at
// every point, or with a byte damaged at every point: no part of a secret
// value, encoded or decoded, is in the snapshot, the configuration is either in it or named as
// a problem, and the other machines are whole.
func TestADamagedConfigurationLetsNoSecretOut(t *testing.T) {
	c := newCluster(t)
	raw := c.configs[cp]
	secrets := secretsOf(t, raw)
	var damages []func([]byte) []byte
	// About forty points each way, spread over the whole text; the
	// strides are prime so that the points fall at every place of a line.
	for i := 0; i < len(raw); i += len(raw)/40 | 1 {
		damages = append(damages, faults.Truncate(i))
	}
	for i := 7; i < len(raw); i += len(raw)/43 | 1 {
		damages = append(damages, faults.Flip(i))
	}
	understood, refused := 0, 0
	for _, d := range damages {
		r := &faults.Talos{Inner: c}
		r.Fail(faults.MachineConfig, cp, faults.TalosFault{Garble: d})
		s, err := collect(t, r)
		if err != nil {
			t.Fatal(err)
		}
		if m := accounted(s, cp, w1, w2); len(m) != 0 {
			t.Fatalf("parts dropped without a problem: %v", m)
		}
		if _, ok := problemOf(s, cp, observe.WhatConfig); ok {
			refused++
		} else {
			understood++
		}
		text := jsonOf(t, s)
		for _, sec := range secrets {
			if strings.Contains(text, sec) {
				t.Fatalf("a damaged configuration let part of a secret out (%d damages in)", understood+refused)
			}
		}
	}
	t.Logf("%d runs of secret values; %d damaged configurations: %d read, %d named as a problem", len(secrets), len(damages), understood, refused)
	if understood == 0 || refused == 0 {
		t.Fatal("the damages never reached one of the two ends: the test proves less than it says")
	}
}

func (*cluster) KernelRelease(_ context.Context, node string) (string, error) {
	return "6.18.5-talos", nil
}

func (*cluster) BootTime(context.Context, string) (time.Time, error) {
	return time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC), nil
}

// A read a machine is shown without (its kernel release, its boot time)
// failing in every way, hanging included: its field is left out, nothing
// else of the machine is missing, and no problem is named. A hang costs an
// eighth of the machine's deadline, so the configuration is still read.
func TestAnOptionalReadFailingLeavesOnlyItsField(t *testing.T) {
	c := newCluster(t)
	field := map[string][2]string{faults.KernelRelease: {observe.KindVersion, "kernel"}, faults.BootTime: {observe.KindMachineStatus, "bootTime"}}
	for _, method := range faults.TalosOptional {
		for _, tc := range []struct {
			name  string
			fault faults.TalosFault
		}{
			{"unreachable", faults.TalosFault{Err: faults.Unreachable}},
			{"denied", faults.TalosFault{Err: faults.Denied}},
			{"no answer", faults.TalosFault{Hang: true}},
		} {
			t.Run(method+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				r := &faults.Talos{Inner: c}
				r.Fail(method, w1, tc.fault)
				s, err := collect(t, r)
				if err != nil {
					t.Fatal(err)
				}
				if len(s.Problems) != 0 {
					t.Fatalf("a failed optional read left problems: %+v", s.Problems)
				}
				if m := accounted(s, cp, w1, w2); len(m) != 0 {
					t.Fatalf("parts missing: %v", m)
				}
				kind, path := field[method][0], field[method][1]
				for _, o := range s.Objects {
					if o.Kind != kind {
						continue
					}
					has := false
					for _, f := range o.Fields {
						has = has || f.Path == path
					}
					if o.Machine == w1 && has {
						t.Errorf("the failed %s is sent", path)
					}
					if o.Machine != w1 && !has {
						t.Errorf("%s of %s went missing with another machine's read", path, o.Machine)
					}
				}
				if strings.Contains(jsonOf(t, s), faults.Canary) {
					t.Fatal("the snapshot quotes the error of the Talos API")
				}
			})
		}
	}
}
