package apiserver

import (
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/link"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

func wireClear(s string) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
}

func wireDigest(s string) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: []byte(fmt.Sprintf("%032s", s))}}
}

func addr(i int) string { return fmt.Sprintf("10.%d.%d.%d", i/62500, i/250%250, i%250) }

// wide is a snapshot within what one chunk holds that is as wide as it can
// be: machines machines, each with one document of perMachine fields, and
// no path twice in the whole snapshot.
func wide(machines, perMachine int) View {
	var v View
	for i := range machines {
		o := &linkv1alpha1.ObservedObject{Machine: addr(i), Kind: content.ConfigKindPrefix + "VRFConfig"}
		for j := range perMachine {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fmt.Sprintf("routes[%05d].mtu", i*perMachine+j), Value: wireClear("1")})
		}
		v.Objects = append(v.Objects, o)
	}
	return v
}

// The work of deriving a view is the size of the snapshot, not the product
// of its machines and its paths. A snapshot as wide as a view can be (256
// machines, 9984 paths, none twice) is derived and checked within a second
// and 32 MiB; when the work was the product, a snapshot of 1000 machines
// and 16000 paths took 2.7 s and 958 MiB, inside the store's one write
// transaction.
func TestAWideSnapshotIsDerivedInItsOwnSize(t *testing.T) {
	v := wide(MaxViewMachines, 39)
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	start := time.Now()
	o, notes, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err == nil {
		err = CheckObservation(o)
	}
	took := time.Since(start)
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	allocated := (after.TotalAlloc - before.TotalAlloc) >> 20
	t.Logf("derived and checked in %s, %d MiB allocated; notes %q", took, allocated, notes)
	if took > time.Second || (allocated > 32 && !raceDetector) {
		t.Errorf("a snapshot of 9984 fields took %s and %d MiB to derive and check; the bounds are 1 s and 32 MiB", took, allocated)
	}
}

// What a view holds is held before anything is derived, and the derivation
// ends when its context does.
func TestAViewHasBounds(t *testing.T) {
	ctx := context.Background()
	shared := wide(1, 200).Objects[0].Fields
	var deep View
	for i := range MaxViewMachines {
		deep.Objects = append(deep.Objects, &linkv1alpha1.ObservedObject{Machine: addr(i), Kind: content.ConfigKindPrefix + "VRFConfig", Fields: shared})
	}
	for name, c := range map[string]struct {
		v    View
		want string
	}{
		"more machines than a view":       {wide(MaxViewMachines+1, 1), "report refused: larger than a view: more than 256 machines"},
		"more distinct paths than a view": {wide(MaxViewMachines, 40), "report refused: larger than a view: more than 10000 distinct paths of configuration"},
		"more fields than a view":         {deep, "report refused: larger than a view: more than 50000 fields of configuration"},
	} {
		start := time.Now()
		_, _, err := ObservationOf(ctx, "cl-1", c.v, time.Now())
		if !errors.Is(err, ErrViewTooLarge) || !errors.Is(err, ErrReportRefused) || err.Error() != c.want {
			t.Errorf("%s: %v; want %q", name, err, c.want)
		}
		if took := time.Since(start); took > time.Second {
			t.Errorf("%s was refused after %s: the bound is held before the work", name, took)
		}
	}
	if _, _, err := ObservationOf(ctx, "cl-1", wide(MaxViewMachines, 39), time.Now()); err != nil {
		t.Errorf("a snapshot at the bounds: %v", err)
	}
	ended, cancel := context.WithCancel(ctx)
	cancel()
	if _, _, err := ObservationOf(ended, "cl-1", wide(100, 16), time.Now()); !errors.Is(err, context.Canceled) {
		t.Errorf("a derivation whose context ended: %v", err)
	}
	// A report that is too large in bytes says so, and not that it carries
	// something it may not.
	var o Observation
	for i := range 40000 {
		o.Health.Conditions = append(o.Health.Conditions, server.HealthCondition{Type: strings.Repeat("a", 500) + fmt.Sprint(i)})
	}
	o.Health.Conditions = o.Health.Conditions[:maxReportConditions]
	for i := range o.Health.Conditions {
		o.Health.Conditions[i].Message = ptr(strings.Repeat("b", 1000))
	}
	if err := CheckObservation(o); !errors.Is(err, ErrViewTooLarge) {
		t.Errorf("a report of more bytes than a view: %v; want a refusal for its size", err)
	}
}

// A machine of which only its line in the member list was read keeps the
// time it was last seen unset.
func TestWhatAViewShows(t *testing.T) {
	var v View
	for i := range 100 {
		v.Objects = append(v.Objects,
			&linkv1alpha1.ObservedObject{Machine: addr(i), Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: wireClear("v1.14.5")}}},
			&linkv1alpha1.ObservedObject{Machine: addr(i), Kind: content.ConfigKindPrefix + "v1alpha1", Fields: []*linkv1alpha1.ObservedField{
				{Path: "machine.network.hostname", Value: wireDigest(fmt.Sprint(i))},
				{Path: "machine.type", Value: wireClear("worker")},
			}})
	}
	unread := addr(100)
	v.Objects = append(v.Objects, &linkv1alpha1.ObservedObject{Machine: unread, Kind: content.KindMember, Fields: []*linkv1alpha1.ObservedField{{Path: "controlPlane", Value: wireClear("false")}}})
	now := time.Now()
	o, _, err := ObservationOf(context.Background(), "cl-1", v, now)
	if err != nil {
		t.Fatal(err)
	}
	if err := CheckObservation(o); err != nil {
		t.Errorf("the derived view is refused by the hub's own net: %v", err)
	}
	for _, m := range o.Machines {
		switch {
		case m.UID == unread && (!m.Machine.LastSeenAt.IsZero() || m.Machine.Versions.Talos != ""):
			t.Errorf("a machine of which nothing was read was seen at %s with the version %q", m.Machine.LastSeenAt, m.Machine.Versions.Talos)
		case m.UID != unread && !m.Machine.LastSeenAt.Equal(now):
			t.Errorf("a machine that was read was seen at %s, want %s", m.Machine.LastSeenAt, now)
		}
	}
}

// A machine is shown by the address it was read at, and that address comes
// first among its addresses, which otherwise keep the member's order: on a
// machine with two networks the agent reads it at its node IP, which Talos
// does not list first.
func TestAMachinesOwnAddressComesFirst(t *testing.T) {
	member := func(at string, addrs ...string) *linkv1alpha1.ObservedObject {
		o := &linkv1alpha1.ObservedObject{Machine: at, Kind: content.KindMember}
		for i, a := range addrs {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fmt.Sprintf("addresses[%d]", i), Value: wireClear(a)})
		}
		return o
	}
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		member("10.8.0.2", "10.7.0.2", "10.8.0.2", "10.9.0.2"),
		member("10.7.0.3", "10.7.0.3", "10.8.0.3"),
		member("10.7.0.4"),
		// Named by an address its member did not list: it is put first.
		member("10.8.0.5", "10.7.0.5"),
	}}
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string][]string{
		"10.8.0.2": {"10.8.0.2", "10.7.0.2", "10.9.0.2"},
		"10.7.0.3": {"10.7.0.3", "10.8.0.3"},
		"10.7.0.4": {"10.7.0.4"},
		"10.8.0.5": {"10.8.0.5", "10.7.0.5"},
	}
	if len(o.Machines) != len(want) {
		t.Fatalf("%d machines, want %d", len(o.Machines), len(want))
	}
	for _, m := range o.Machines {
		if m.Machine.Hostname != m.UID {
			t.Errorf("machine %s is shown as %q", m.UID, m.Machine.Hostname)
		}
		if !reflect.DeepEqual(m.Machine.Addresses, want[m.UID]) {
			t.Errorf("machine %s has the addresses %v, want %v", m.UID, m.Machine.Addresses, want[m.UID])
		}
	}
}

// The versions of the kubelet and of Kubernetes are the tags of the images
// the configuration names: fields of the legacy document on Talos 1.13,
// documents of their own on Talos 1.14, as each line generates them. A
// machine of either line is shown with both.
func TestTheKubernetesVersionsOfBothLines(t *testing.T) {
	object := func(machine, kind string, fields ...string) *linkv1alpha1.ObservedObject {
		o := &linkv1alpha1.ObservedObject{Machine: machine, Kind: kind}
		for i := 0; i < len(fields); i += 2 {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i], Value: wireClear(fields[i+1])})
		}
		return o
	}
	legacy := content.ConfigKindPrefix + "v1alpha1"
	for line, objects := range map[string][]*linkv1alpha1.ObservedObject{
		"1.13": {
			object("10.0.0.2", legacy, "machine.type", "controlplane",
				"machine.kubelet.image", "ghcr.io/siderolabs/kubelet:v1.36.3", "cluster.apiServer.image", "registry.k8s.io/kube-apiserver:v1.36.3"),
		},
		"1.14": {
			object("10.0.0.2", legacy, "machine.type", "controlplane"),
			object("10.0.0.2", content.ConfigKindPrefix+"KubeletConfig", "image", "ghcr.io/siderolabs/kubelet:v1.36.3"),
			object("10.0.0.2", content.ConfigKindPrefix+"KubeAPIServerConfig", "image", "registry.k8s.io/kube-apiserver:v1.36.3"),
		},
	} {
		o, _, err := ObservationOf(context.Background(), "cl-1", View{Objects: objects}, time.Now())
		if err != nil {
			t.Fatalf("Talos %s: %v", line, err)
		}
		if len(o.Machines) != 1 || o.Machines[0].Machine.Versions.Kubelet == nil || *o.Machines[0].Machine.Versions.Kubelet != "v1.36.3" {
			t.Errorf("Talos %s: the machine is not shown with the kubelet v1.36.3", line)
		}
		if o.KubernetesVersion != "v1.36.3" {
			t.Errorf("Talos %s: the cluster's Kubernetes version is %q, want v1.36.3", line, o.KubernetesVersion)
		}
	}
}

// Talos API access is shown off only when control planes were read and none
// of them lets pods reach the Talos API: by the legacy field on Talos 1.13,
// by that field or its own document on Talos 1.14. A worker says nothing,
// and neither does a control plane whose configuration was not read.
func TestTalosAPIAccessOffIsShown(t *testing.T) {
	object := func(machine, kind string, fields ...string) *linkv1alpha1.ObservedObject {
		o := &linkv1alpha1.ObservedObject{Machine: machine, Kind: kind}
		for i := 0; i < len(fields); i += 2 {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i], Value: wireClear(fields[i+1])})
		}
		return o
	}
	legacy, doc := content.ConfigKindPrefix+"v1alpha1", content.ConfigKindPrefix+"KubeTalosAPIAccessConfig"
	const field = "machine.features.kubernetesTalosAPIAccess.enabled"
	for _, c := range []struct {
		name    string
		objects []*linkv1alpha1.ObservedObject
		off     bool
	}{
		{"1.13 on", []*linkv1alpha1.ObservedObject{object("10.0.0.2", legacy, "machine.type", "controlplane", field, "true")}, false},
		{"1.13 off", []*linkv1alpha1.ObservedObject{object("10.0.0.2", legacy, "machine.type", "controlplane", field, "false")}, true},
		{"1.13 field absent", []*linkv1alpha1.ObservedObject{object("10.0.0.2", legacy, "machine.type", "controlplane")}, true},
		{"1.14 document", []*linkv1alpha1.ObservedObject{object("10.0.0.2", legacy, "machine.type", "controlplane"), object("10.0.0.2", doc)}, false},
		{"1.14 document gone", []*linkv1alpha1.ObservedObject{object("10.0.0.2", legacy, "machine.type", "controlplane")}, true},
		{"one control plane of two still on", []*linkv1alpha1.ObservedObject{
			object("10.0.0.2", legacy, "machine.type", "controlplane"),
			object("10.0.0.3", legacy, "machine.type", "controlplane"), object("10.0.0.3", doc),
		}, false},
		{"a worker only", []*linkv1alpha1.ObservedObject{object("10.0.0.4", legacy, "machine.type", "worker")}, false},
		{"no configuration read", []*linkv1alpha1.ObservedObject{object("10.0.0.2", content.KindMachineStatus, "stage", "running")}, false},
	} {
		o, _, err := ObservationOf(context.Background(), "cl-1", View{Objects: c.objects}, time.Now())
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if o.TalosAPIAccessOff != c.off {
			t.Errorf("%s: access shown off %v, want %v", c.name, o.TalosAPIAccessOff, c.off)
		}
	}
}

// The net under the agent's list refuses a value in clear at a field named
// like a secret, whatever the value: also a number of five or six digits
// and a boolean. The one entry of the lists that is so named and in clear
// is let through by its path.
func TestTheNetHoldsSecretNamesByPath(t *testing.T) {
	value := func(text string) *server.ObservedValue {
		var v server.ObservedValue
		if err := v.FromClearValue(server.ClearValue{Kind: server.Clear, Text: text}); err != nil {
			t.Fatal(err)
		}
		return &v
	}
	change := func(path, text string) Observation {
		return Observation{Changes: []server.Change{{Path: path, Kind: server.Added, After: value(text)}}}
	}
	for path, text := range map[string]string{
		"machine.network.interfaces[3].bond.adUserPortKey": "65535",
		"BondConfig[bond0].adUserPortKey":                  "7",
		"BondConfig.adUserPortKey":                         "7",
	} {
		if err := CheckObservation(change(path, text)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	for path, text := range map[string]string{
		"machine.token":                         "12345",
		"cluster.secret":                        "123456",
		"cluster.token":                         "true",
		"machine.adUserPortKey":                 "7",
		"BondConfig[bond0].other.adUserPortKey": "7",
		"VRFConfig[x].adUserPortKey":            "7",
	} {
		err := CheckObservation(change(path, text))
		if !errors.Is(err, ErrReportRefused) || errors.Is(err, ErrViewTooLarge) || !strings.HasSuffix(err.Error(), "a value in clear at a field path that names a secret") {
			t.Errorf("%s = %s: %v; want a refusal for the name of the path", path, text, err)
		}
	}
}

// worst is the snapshot inside the bounds of a view that costs the most to
// hold and to derive: as many machines as a view has, as many fields as a
// view has, the same paths on every machine and no value twice. seed makes the
// digests of two such snapshots differ, so that every field is a change.
func worst(seed int) (View, []*linkv1alpha1.SnapshotChunkRequest) {
	var v View
	perMachine := MaxViewFields / MaxViewMachines
	chunk := &linkv1alpha1.SnapshotChunkRequest{}
	chunks := []*linkv1alpha1.SnapshotChunkRequest{chunk}
	for i := range MaxViewMachines {
		o := &linkv1alpha1.ObservedObject{Machine: addr(i), Kind: content.ConfigKindPrefix + "v1alpha1"}
		for j := range perMachine {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fmt.Sprintf("machine.network.interfaces[%03d].addresses[0]", j),
				Value: wireDigest(fmt.Sprintf("%d-%d-%d", seed, i, j))})
		}
		v.Objects = append(v.Objects, o)
		if len(chunk.Objects) == 16 {
			chunk = &linkv1alpha1.SnapshotChunkRequest{}
			chunks = append(chunks, chunk)
		}
		chunk.Objects = append(chunk.Objects, o)
	}
	return v, chunks
}

// The hub's chart gives it 256 MiB by default. The worst snapshot inside
// the bounds of a view must fit into half of that with everything a
// publication holds at once: all the snapshots being assembled (the room,
// which this snapshot is inside), the view before it, decoded to be held
// against, what the derivation and the check allocate, and the rows the
// snapshot is encoded into. One view is derived at a time in the whole
// hub, so this is the hub's worst case and not one cluster's.
func TestTheWorstViewFitsTheHub(t *testing.T) {
	const (
		// resources.limits.memory of deploy/helm/minosd/values.yaml.
		chartMemory = 256 << 20
		room        = link.DefaultMaxAssemblyBytes
	)
	v, chunks := worst(1)
	previous, _ := worst(2)
	v.Compared, v.Previous = true, previous.Objects
	held, wire := int64(0), int64(0)
	for _, c := range chunks {
		if err := content.Check(c.Objects, nil); err != nil {
			t.Fatalf("the worst snapshot is not one the hub takes: %v", err)
		}
		held += content.HeldBytes(c)
		wire += int64(proto.Size(c))
	}
	if held > room {
		t.Fatalf("the worst snapshot inside the bounds of a view is counted as %d MiB and does not fit the room of %d MiB: it would be refused for its size, and the bounds of a view say it is taken", held>>20, room>>20)
	}
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err == nil {
		err = CheckObservation(o)
	}
	runtime.ReadMemStats(&after)
	if err != nil {
		t.Fatal(err)
	}
	if len(o.Changes) != MaxReportChanges {
		t.Fatalf("%d changes: the snapshot of the test is not the worst case it is meant to be", len(o.Changes))
	}
	// Everything allocated while deriving and checking, garbage included:
	// no less than what the heap grew by at its peak.
	derived := int64(after.TotalAlloc - before.TotalAlloc)
	// The view before is held decoded, which takes no more than it is
	// counted as; the rows are the snapshot's bytes on the wire once more.
	total := room + held + derived + wire
	t.Logf("%d machines, %d fields: %d MiB counted for the snapshot (%d MiB on the wire), %d MiB allocated by deriving and checking; with the room of %d MiB and the view before it, %d MiB of %d",
		MaxViewMachines, MaxViewFields/MaxViewMachines*MaxViewMachines, held>>20, wire>>20, derived>>20, room>>20, total>>20, chartMemory>>20)
	if raceDetector {
		t.Skip("the race detector allocates for itself; the figure is held in the run without it")
	}
	if total > chartMemory/2 {
		t.Errorf("the worst publication inside the bounds takes %d MiB, more than half of the %d MiB the chart gives the hub", total>>20, chartMemory>>20)
	}
}

// The values of a view are written in the form of the API by hand. They
// are the documents the generated types write, member for member.
func TestAValueOfTheViewIsTheAPIsValue(t *testing.T) {
	for _, text := range []string{"v1.14.5", "", `a "quoted" \ text`, "<b>&amp;</b>", "caf\u00e9 \u2028"} {
		var want server.ObservedValue
		if err := want.FromClearValue(server.ClearValue{Kind: server.Clear, Text: text}); err != nil {
			t.Fatal(err)
		}
		got := apiValue(wireClear(text))
		clear, err := got.AsClearValue()
		if got == nil || err != nil || clear.Text != text || clear.Kind != server.Clear {
			t.Errorf("the clear value %q is %+v, %v", text, clear, err)
		}
		a, _ := got.MarshalJSON()
		b, _ := want.MarshalJSON()
		var x, y map[string]any
		if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil || !reflect.DeepEqual(x, y) {
			t.Errorf("the clear value %q is written as %s, the generated type writes %s", text, a, b)
		}
	}
	d := wireDigest("7")
	var want server.ObservedValue
	if err := want.FromDigestValue(server.DigestValue{Kind: server.DigestValueKindDigest, Digest: server.Digest{Algorithm: server.HmacSha256, Hex: hex.EncodeToString(d.GetDigest())}}); err != nil {
		t.Fatal(err)
	}
	a, _ := apiValue(d).MarshalJSON()
	b, _ := want.MarshalJSON()
	var x, y map[string]any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil || !reflect.DeepEqual(x, y) {
		t.Errorf("a digest is written as %s, the generated type writes %s", a, b)
	}
	if err := checkValue("a value", "machine.type", apiValue(d)); err != nil {
		t.Errorf("the hub's own net refuses the digest: %v", err)
	}
	if apiValue(nil) != nil || apiValue(&linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Withheld{Withheld: linkv1alpha1.Withheld_WITHHELD_SECRET}}) != nil {
		t.Error("an absent or a withheld value has a form in the API")
	}
}

// The agent's version is stored as the API shows it: a version, or none.
// Free text in its place refuses the report, whichever way it came.
func TestAnAgentVersionOfAnotherFormIsRefused(t *testing.T) {
	for _, v := range []string{"Bearer abc", "v0.2.0\n", "(devel)", "v0.0.0-20261126120000-abcdef123456"} {
		if err := checkObservation(Observation{AgentVersion: v}); !errors.Is(err, ErrReportRefused) {
			t.Errorf("the agent's version %q: %v, want a refusal", v, err)
		}
	}
	for _, v := range []string{"", "v0.2.0", "v0.2.0-3-gabc1234-dirty"} {
		if err := checkObservation(Observation{AgentVersion: v, AgentVersionSaid: true}); err != nil {
			t.Errorf("the agent's version %q: %v, want it taken", v, err)
		}
	}
}

// A machine is named by the host name its member sent in clear, and by the
// address it was read at when the host name came as a digest (an older
// agent, or a name out of form). The address stays first in the
// addresses either way. An etcd member is named the same way, by its id
// when its host name is a digest.
func TestAMachineIsNamedByItsHostName(t *testing.T) {
	member := func(at string, hostname *linkv1alpha1.ObservedValue) *linkv1alpha1.ObservedObject {
		return &linkv1alpha1.ObservedObject{Machine: at, Kind: content.KindMember, Fields: []*linkv1alpha1.ObservedField{
			{Path: "addresses[0]", Value: wireClear(at)},
			{Path: "hostname", Value: hostname},
		}}
	}
	etcd := func(at, id string, hostname *linkv1alpha1.ObservedValue) *linkv1alpha1.ObservedObject {
		return &linkv1alpha1.ObservedObject{Machine: at, Kind: content.KindEtcdMember, Name: wireClear(id), Fields: []*linkv1alpha1.ObservedField{
			{Path: "hostname", Value: hostname},
			{Path: "learner", Value: wireClear("false")},
		}}
	}
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		member("10.7.0.2", wireClear("cp-1.example.com")),
		etcd("10.7.0.2", "8e9e05c52164694d", wireClear("cp-1.example.com")),
		member("10.7.0.3", wireDigest("cp-2")),
		etcd("10.7.0.3", "91bc3c398fb3c146", wireDigest("cp-2")),
		// Text out of form never names a machine, even if it got this far.
		member("10.7.0.4", wireClear("Node 4")),
		etcd("10.7.0.4", "fd422379fda50e48", wireClear("Node 4")),
	}}
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"10.7.0.2": "cp-1.example.com", "10.7.0.3": "10.7.0.3", "10.7.0.4": "10.7.0.4"}
	if len(o.Machines) != len(want) {
		t.Fatalf("%d machines, want %d", len(o.Machines), len(want))
	}
	for _, m := range o.Machines {
		if m.Machine.Hostname != want[m.UID] {
			t.Errorf("machine %s is named %q, want %q", m.UID, m.Machine.Hostname, want[m.UID])
		}
		if len(m.Machine.Addresses) == 0 || m.Machine.Addresses[0] != m.UID {
			t.Errorf("machine %s has the addresses %v: its own is not first", m.UID, m.Machine.Addresses)
		}
	}
	names := map[string]string{"8e9e05c52164694d": "cp-1.example.com", "91bc3c398fb3c146": "91bc3c398fb3c146", "fd422379fda50e48": "fd422379fda50e48"}
	if len(o.Health.EtcdMembers) != len(names) {
		t.Fatalf("%d etcd members, want %d", len(o.Health.EtcdMembers), len(names))
	}
	for _, e := range o.Health.EtcdMembers {
		if e.Name != names[e.MemberId] {
			t.Errorf("etcd member %s is named %q, want %q", e.MemberId, e.Name, names[e.MemberId])
		}
	}
}

// A machine's kernel release and boot time fill its versions and bootedAt;
// a value out of form is shown as nothing.
func TestTheKernelAndTheBootTimeAreShown(t *testing.T) {
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		{Machine: "10.0.0.1", Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: wireClear("v1.14.5")}, {Path: "kernel", Value: wireClear("6.18.5-talos")}}},
		{Machine: "10.0.0.1", Kind: content.KindMachineStatus, Fields: []*linkv1alpha1.ObservedField{{Path: "ready", Value: wireClear("true")}, {Path: "bootTime", Value: wireClear("1796112000")}}},
		{Machine: "10.0.0.2", Kind: content.KindVersion, Fields: []*linkv1alpha1.ObservedField{{Path: "tag", Value: wireClear("v1.14.5")}, {Path: "kernel", Value: wireDigest("x")}}},
		{Machine: "10.0.0.2", Kind: content.KindMachineStatus, Fields: []*linkv1alpha1.ObservedField{{Path: "ready", Value: wireClear("true")}, {Path: "bootTime", Value: wireClear("not a time")}}},
	}}
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range o.Machines {
		k, b := m.Machine.Versions.Kernel, m.Machine.BootedAt
		switch m.Machine.Addresses[0] {
		case "10.0.0.1":
			if k == nil || *k != "6.18.5-talos" || b == nil || !b.Equal(time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)) {
				t.Errorf("shown: kernel %v, booted %v", k, b)
			}
		default:
			if k != nil || b != nil {
				t.Errorf("out of form, shown: kernel %v, booted %v", k, b)
			}
		}
	}
}

// A cluster stopped half way through a Kubernetes upgrade runs more than
// one version: the observation lists every API server's and kubelet's
// version, once each, in version order (v1.36.10 after v1.36.9), and its
// one version stays the first control plane's API server.
func TestEveryKubernetesVersionIsListed(t *testing.T) {
	legacy := content.ConfigKindPrefix + "v1alpha1"
	object := func(machine string, fields ...string) *linkv1alpha1.ObservedObject {
		o := &linkv1alpha1.ObservedObject{Machine: machine, Kind: legacy}
		for i := 0; i < len(fields); i += 2 {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i], Value: wireClear(fields[i+1])})
		}
		return o
	}
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		object("10.0.0.2", "machine.type", "controlplane",
			"machine.kubelet.image", "ghcr.io/siderolabs/kubelet:v1.36.9", "cluster.apiServer.image", "registry.k8s.io/kube-apiserver:v1.36.10"),
		object("10.0.0.3", "machine.type", "controlplane",
			"machine.kubelet.image", "ghcr.io/siderolabs/kubelet:v1.36.9", "cluster.apiServer.image", "registry.k8s.io/kube-apiserver:v1.36.9"),
		object("10.0.0.4", "machine.type", "worker", "machine.kubelet.image", "ghcr.io/siderolabs/kubelet:v1.36.8"),
	}}
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(o.KubernetesVersions, []string{"v1.36.8", "v1.36.9", "v1.36.10"}) {
		t.Errorf("the cluster's Kubernetes versions are %v, want [v1.36.8 v1.36.9 v1.36.10]", o.KubernetesVersions)
	}
	if o.KubernetesVersion == "" {
		t.Error("the cluster's one Kubernetes version is gone")
	}
}

// A machine of a line newer than the newest supported one, whose
// configuration the agent does not read, is shown with the kubelet it runs:
// the tag of the image the running kubelet reports. A machine whose
// configuration was read keeps the version its configuration names, also
// when the running kubelet reports another one, and a machine of a
// supported line whose configuration was not read stays without one.
func TestTheKubeletOfAMachineWhoseConfigurationIsNotRead(t *testing.T) {
	object := func(machine, kind string, fields ...string) *linkv1alpha1.ObservedObject {
		o := &linkv1alpha1.ObservedObject{Machine: machine, Kind: kind}
		for i := 0; i < len(fields); i += 2 {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i], Value: wireClear(fields[i+1])})
		}
		return o
	}
	legacy := content.ConfigKindPrefix + "v1alpha1"
	v := View{Objects: []*linkv1alpha1.ObservedObject{
		// Talos 1.15: no configuration, the running kubelet's image.
		object("10.0.0.2", content.KindVersion, "tag", "v1.15.0"),
		object("10.0.0.2", content.KindKubeletStatus, "image", "ghcr.io/siderolabs/kubelet:v1.37.1"),
		// Talos 1.14 halfway through a change of the kubelet's image: the
		// configuration names v1.36.3, the kubelet still runs v1.36.2.
		object("10.0.0.3", content.KindVersion, "tag", "v1.14.5"),
		object("10.0.0.3", legacy, "machine.type", "worker"),
		object("10.0.0.3", content.ConfigKindPrefix+"KubeletConfig", "image", "ghcr.io/siderolabs/kubelet:v1.36.3"),
		object("10.0.0.3", content.KindKubeletStatus, "image", "ghcr.io/siderolabs/kubelet:v1.36.2"),
		// Talos 1.13: the legacy document only, no kubelet status.
		object("10.0.0.4", content.KindVersion, "tag", "v1.13.12"),
		object("10.0.0.4", legacy, "machine.type", "worker", "machine.kubelet.image", "ghcr.io/siderolabs/kubelet:v1.36.4"),
		// Neither a configuration nor a status in the form of an image
		// with a version: unknown, as before.
		object("10.0.0.5", content.KindVersion, "tag", "v1.15.0"),
		object("10.0.0.5", content.KindKubeletStatus, "image", "ghcr.io/siderolabs/kubelet:latest"),
		// Talos 1.14 whose configuration was not read: unknown, as
		// before, though the running kubelet is reported.
		object("10.0.0.6", content.KindVersion, "tag", "v1.14.5"),
		object("10.0.0.6", content.KindKubeletStatus, "image", "ghcr.io/siderolabs/kubelet:v1.36.5"),
	}}
	o, _, err := ObservationOf(context.Background(), "cl-1", v, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"10.0.0.2": "v1.37.1", "10.0.0.3": "v1.36.3", "10.0.0.4": "v1.36.4", "10.0.0.5": "", "10.0.0.6": ""}
	if len(o.Machines) != len(want) {
		t.Fatalf("%d machines, want %d", len(o.Machines), len(want))
	}
	for _, m := range o.Machines {
		got := ""
		if m.Machine.Versions.Kubelet != nil {
			got = *m.Machine.Versions.Kubelet
		}
		if got != want[m.UID] {
			t.Errorf("%s is shown with the kubelet %q, want %q", m.UID, got, want[m.UID])
		}
	}
	if !reflect.DeepEqual(o.KubernetesVersions, []string{"v1.36.3", "v1.36.4", "v1.37.1"}) {
		t.Errorf("the cluster's Kubernetes versions are %v, want [v1.36.3 v1.36.4 v1.37.1]", o.KubernetesVersions)
	}
}
