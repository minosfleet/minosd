package content

import (
	"errors"
	"fmt"
	"maps"
	"runtime"
	"slices"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/agent/allowlist"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

func clear(s string) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Clear{Clear: s}}
}

func digest(n int) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: make([]byte, n)}}
}

func withheld(w linkv1alpha1.Withheld) *linkv1alpha1.ObservedValue {
	return &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Withheld{Withheld: w}}
}

// namedConfig is a configuration document of a kind with a name, and its
// fields.
func namedConfig(kind string, name *linkv1alpha1.ObservedValue, fields ...any) *linkv1alpha1.ObservedObject {
	o := object(ConfigKindPrefix+kind, fields...)
	o.Name = name
	return o
}

func object(kind string, fields ...any) *linkv1alpha1.ObservedObject {
	o := &linkv1alpha1.ObservedObject{Machine: "10.0.0.1", Kind: kind}
	for i := 0; i < len(fields); i += 2 {
		o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fields[i].(string), Value: fields[i+1].(*linkv1alpha1.ObservedValue)})
	}
	return o
}

const marker = "MarkerOfAnOwnersTextQzX"

// What a chunk may carry, case by case: each object below is taken.
func TestWhatAChunkMayCarry(t *testing.T) {
	const legacy = ConfigKindPrefix + "v1alpha1"
	key := "{#" + strings.Repeat("0a", 16) + "}"
	service := object(KindService, "health.healthy", clear("true"), "health.lastMessage", digest(32), "state", clear("Running"))
	service.Name = clear("kubelet")
	etcd := object(KindEtcdMember, "hostname", digest(32), "learner", clear("false"))
	etcd.Name = clear("8e9e05c52164694d")
	for name, o := range map[string]*linkv1alpha1.ObservedObject{
		"a member": object(KindMember, "addresses[0]", clear("10.0.0.1"), "addresses[1]", digest(32), "controlPlane", clear("true"),
			"hostname", digest(32), "id", digest(32), "machineType", clear("controlplane")),
		"a version":                        object(KindVersion, "arch", clear("arm64"), "os", clear("linux"), "tag", clear("v1.14.5")),
		"a version that is no version":     object(KindVersion, "tag", digest(32)),
		"a kernel release":                 object(KindVersion, "kernel", clear("6.18.5-talos")),
		"a boot time":                      object(KindMachineStatus, "bootTime", clear("1796112000")),
		"a kernel release of another form": object(KindVersion, "kernel", digest(32)),
		"a status":                         object(KindMachineStatus, "ready", clear("false"), "stage", clear("running"), "unmetConditions[0].name", clear("nodeReady"), "unmetConditions[0].reason", digest(32)),
		"a service":                        service,
		"an etcd member":                   etcd,
		"a member's host name in clear, in the form of a DNS name": object(KindMember, "hostname", clear("cp-1.example.com")),
		"an etcd member's host name in clear":                      object(KindEtcdMember, "hostname", clear("cp-1")),
		"an etcd status":                                           object(KindEtcdStatus, "errors", clear("0"), "hasLeader", clear("true"), "memberId", clear("8e9e05c52164694d"), "version", clear("3.6.5")),
		"clear values of a configuration": object(legacy, "cluster.network.podSubnets[0]", clear("10.244.0.0/16"),
			"machine.kubelet.image", clear("ghcr.io/siderolabs/kubelet:v1.34.1"), "machine.type", clear("worker")),
		"digests and withheld values of a configuration": object(legacy, "cluster.clusterName", digest(32), "machine.kubelet.image", digest(32),
			"machine.nodeLabels"+key, digest(32), "machine.token", withheld(linkv1alpha1.Withheld_WITHHELD_SECRET),
			"machine.type", withheld(linkv1alpha1.Withheld_WITHHELD_UNREADABLE)),
		"the one clear entry of the lists that is named like a secret": object(legacy, "machine.network.interfaces[0].bond.adUserPortKey", clear("65535")),
		"the same entry in its own document":                           object(ConfigKindPrefix+"BondConfig", "adUserPortKey", clear("7")),
		"kernel parameter names in clear, their values digests": object(legacy, "machine.sysctls{=net.core.somaxconn}", digest(32),
			"machine.sysfs{=devices.system.cpu.cpu0.cpufreq.scaling_governor}", digest(32)),
		"a kernel parameter name in its own document":      object(ConfigKindPrefix+"SysctlConfig", "params{=net.ipv4.conf.eth0/100.rp_filter}", digest(32)),
		"a registry host as the key of the legacy mirrors": object(legacy, "machine.registries.mirrors{=registry:5000}.endpoints[0]", digest(32)),
		"a registry mirror's name in clear":                namedConfig("RegistryMirrorConfig", clear("docker.io"), "name", clear("docker.io")),
		"every registry's mirror":                          namedConfig("RegistryMirrorConfig", clear("*"), "name", clear("*")),
	} {
		if err := Check([]*linkv1alpha1.ObservedObject{o}, nil); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := Check(nil, []*linkv1alpha1.Problem{{What: KindMember, Code: "no-usable-address"}, {Machine: "10.0.0.1", What: WhatConfig, Code: "too-large"}}); err != nil {
		t.Errorf("problems: %v", err)
	}
}

// What a chunk may not carry, case by case, with the words of each refusal.
// No refusal repeats a value or the text of a path.
func TestWhatAChunkMayNotCarry(t *testing.T) {
	const legacy = ConfigKindPrefix + "v1alpha1"
	const notAllowed = "object 0, field 0: a value in clear where no list allows one, or not in the form the list names there"
	const unknownPath = "object 0, field 0: a path that an object of its kind does not have in any list of the hub"
	named := func(kind string, name *linkv1alpha1.ObservedValue) *linkv1alpha1.ObservedObject {
		o := object(kind)
		o.Name = name
		return o
	}
	elsewhere := func(machine string) *linkv1alpha1.ObservedObject {
		o := object(KindVersion)
		o.Machine = machine
		return o
	}
	for name, c := range map[string]struct {
		o    *linkv1alpha1.ObservedObject
		want string
	}{
		"a host name in clear out of form":                            {object(KindMember, "hostname", clear(marker)), notAllowed},
		"a host name with an underscore":                              {object(KindMember, "hostname", clear("cp_1")), notAllowed},
		"a host name with a space":                                    {object(KindMember, "hostname", clear("cp 1")), notAllowed},
		"a host name with a trailing dot":                             {object(KindMember, "hostname", clear("cp-1.")), notAllowed},
		"a host name in the form of an address":                       {object(KindMember, "hostname", clear("10.0.0.2")), notAllowed},
		"a host name of 254 characters":                               {object(KindMember, "hostname", clear(strings.Repeat(strings.Repeat("h", 63)+".", 3)+strings.Repeat("h", 62))), notAllowed},
		"a host name with a label of 64 characters":                   {object(KindMember, "hostname", clear(strings.Repeat("h", 64))), notAllowed},
		"an etcd member's host name in clear out of form":             {object(KindEtcdMember, "hostname", clear(marker)), notAllowed},
		"a member's id in clear, even in the form of a host name":     {object(KindMember, "id", clear("cp-1")), notAllowed},
		"an etcd member id that is no number":                         {object(KindEtcdStatus, "memberId", clear(marker)), notAllowed},
		"an etcd member id longer than 64 bits":                       {object(KindEtcdStatus, "memberId", clear("18e9e05c52164694d")), notAllowed},
		"an etcd member id of zero":                                   {object(KindEtcdStatus, "memberId", clear("0")), notAllowed},
		"etcd's errors as text":                                       {object(KindEtcdStatus, "errors", clear("alarm:NOSPACE")), notAllowed},
		"a kernel release with a sentence":                            {object(KindVersion, "kernel", clear("6.18.5-talos "+marker)), notAllowed},
		"a boot time as a date":                                       {object(KindMachineStatus, "bootTime", clear("2026-12-01T08:00:00Z")), notAllowed},
		"a boot time before 2001":                                     {object(KindMachineStatus, "bootTime", clear("12")), notAllowed},
		"a sentence where a word stands":                              {object(KindService, "state", clear("Running "+marker)), notAllowed},
		"an address with a zone":                                      {object(KindMember, "addresses[0]", clear("fe80::1%eth0")), notAllowed},
		"a path Talos does not report":                                {object(KindMember, "hostname2", digest(32)), unknownPath},
		"the owner's text as a path":                                  {object(legacy, "machine."+marker, digest(32)), unknownPath},
		"a path of another kind's list":                               {object(legacy, "adUserPortKey", digest(32)), unknownPath},
		"a cluster name in clear":                                     {object(legacy, "cluster.clusterName", clear(marker)), notAllowed},
		"a word outside the closed list":                              {object(legacy, "machine.type", clear(marker)), notAllowed},
		"an image that is not one":                                    {object(legacy, "machine.kubelet.image", clear(marker)), notAllowed},
		"a subnet that is not in its printed form":                    {object(legacy, "cluster.network.podSubnets[0]", clear("10.244.0.1/16 ")), notAllowed},
		"a number of five digits at another path named like a secret": {object(legacy, "machine.token", clear("12345")), "object 0, field 0: a value in clear at a path that names a secret"},
		"a number of six digits at another path named like a secret":  {object(legacy, "cluster.secret", clear("123456")), "object 0, field 0: a value in clear at a path that names a secret"},
		"a boolean at a path named like a secret":                     {object(legacy, "cluster.token", clear("true")), "object 0, field 0: a value in clear at a path that names a secret"},
		"a token in clear":                                            {object(legacy, "machine.token", clear("abcdef.0123456789abcdef")), "object 0, field 0: a value in clear at a path that names a secret"},
		"a key of a map in clear":                                     {object(legacy, "machine.nodeLabels{="+marker+"}", digest(32)), unknownPath},
		"a label's key in the form of a kernel parameter":             {object(legacy, "machine.nodeLabels{=zone}", digest(32)), unknownPath},
		"an environment variable's name in clear":                     {object(legacy, "machine.env{=no_proxy}", digest(32)), unknownPath},
		"an argument's name in clear":                                 {object(legacy, "machine.kubelet.extraArgs{=max-pods}", digest(32)), unknownPath},
		"a registry credential's key in clear":                        {object(legacy, "machine.registries.config{=docker.io}.auth.password", withheld(linkv1alpha1.Withheld_WITHHELD_SECRET)), unknownPath},
		"a kernel parameter name out of form":                         {object(legacy, "machine.sysctls{="+marker+"}", digest(32)), unknownPath},
		"a kernel parameter name with an empty part":                  {object(legacy, "machine.sysctls{=net..core}", digest(32)), unknownPath},
		"a kernel parameter name of 254 characters":                   {object(legacy, "machine.sysctls{="+strings.Repeat("a", 254)+"}", digest(32)), unknownPath},
		"a kernel parameter's value in clear":                         {object(legacy, "machine.sysctls{=net.core.somaxconn}", clear("8192")), notAllowed},
		"a registry host as a kernel parameter's key, with a scheme":  {object(legacy, "machine.registries.mirrors{=https://docker.io}.endpoints[0]", digest(32)), unknownPath},
		"a registry mirror's name out of form":                        {namedConfig("RegistryMirrorConfig", nil, "name", clear("user:pass@docker.io")), notAllowed},
		"a registry mirror's name as an address":                      {namedConfig("RegistryMirrorConfig", nil, "name", clear("10.0.0.1:5000")), notAllowed},
		"the name of a registry's credentials in clear":               {namedConfig("RegistryAuthConfig", nil, "name", clear("docker.io")), notAllowed},
		"the name of a registry's TLS settings in clear":              {namedConfig("RegistryTLSConfig", nil, "name", clear("docker.io")), notAllowed},
		"a key of a map that is no digest":                            {object(legacy, "machine.nodeLabels{#"+marker+"}", digest(32)), unknownPath},
		"a list position that is no number":                           {object(legacy, "cluster.network.podSubnets["+marker+"]", digest(32)), unknownPath},
		"key material in clear":                                       {object(KindService, "state", clear("-----BEGIN")), "object 0, field 0: a value in clear that has the form of key material"},
		"a long value in clear":                                       {object(KindService, "state", clear(strings.Repeat("a", 513))), "object 0, field 0: a value in clear of more than 512 bytes"},
		"a digest of another length":                                  {object(KindMember, "hostname", digest(20)), "object 0, field 0: a digest that is not 32 bytes"},
		"a value withheld for no known reason":                        {object(KindMember, "hostname", withheld(0)), "object 0, field 0: a withheld value without a known reason"},
		"a value of no form":                                          {object(KindMember, "hostname", &linkv1alpha1.ObservedValue{}), "object 0, field 0: a value that is neither clear, a digest nor withheld"},
		"a field without a value":                                     {&linkv1alpha1.ObservedObject{Machine: "10.0.0.1", Kind: KindMember, Fields: []*linkv1alpha1.ObservedField{{Path: "hostname"}}}, "object 0, field 0: a value that is neither clear, a digest nor withheld"},
		"a path twice":                                                {object(KindMember, "hostname", digest(32), "hostname", digest(32)), "object 0, field 1: the fields of an object are not sorted by path, or a path stands twice"},
		"an empty path":                                               {object(KindMember, "", digest(32)), "object 0, field 0: a path that is empty or longer than 512 bytes"},
		"a kind the hub does not know":                                {object("talos/" + marker), "object 0: a kind the hub does not know"},
		"a document kind the hub does not know":                       {object(ConfigKindPrefix + marker), "object 0: a kind the hub does not know"},
		"a machine that is not named by an address":                   {elsewhere(marker), "object 0: its machine is not named by an address"},
		"a machine named by an address with a zone":                   {elsewhere("fe80::1%eth0"), "object 0: its machine is not named by an address"},
		"a machine named by an address not as printed":                {elsewhere("010.0.0.1"), "object 0: its machine is not named by an address"},
		"a name on a kind that has none":                              {named(KindVersion, clear("x")), "object 0: a name on a kind that has none"},
		"a service's name that is no name":                            {named(KindService, clear(marker+" x")), "object 0, name: a value in clear where no list allows one, or not in the form the list names there"},
		"an etcd member's name that is no number":                     {named(KindEtcdMember, clear(marker)), "object 0, name: a value in clear where no list allows one, or not in the form the list names there"},
	} {
		err := Check([]*linkv1alpha1.ObservedObject{c.o}, nil)
		want := "the chunk carries what a snapshot may not: " + c.want
		switch {
		case err == nil:
			t.Errorf("%s was taken", name)
		case !errors.Is(err, ErrRefused) || err.Error() != want:
			t.Errorf("%s:\n got  %v\n want %s", name, err, want)
		}
		if err != nil && strings.Contains(err.Error(), marker) {
			t.Errorf("%s: the refusal repeats the text it refuses: %v", name, err)
		}
	}
	for name, c := range map[string]struct {
		p    *linkv1alpha1.Problem
		want string
	}{
		"a problem of something unknown":   {&linkv1alpha1.Problem{What: marker, Code: "too-many"}, "problem 0: it names something the hub does not know"},
		"a problem with a code of its own": {&linkv1alpha1.Problem{What: WhatConfig, Code: marker}, "problem 0: a code the hub does not know"},
		"a problem of a machine by name":   {&linkv1alpha1.Problem{Machine: marker, What: WhatConfig, Code: "too-many"}, "problem 0: its machine is not named by an address"},
	} {
		if err := Check(nil, []*linkv1alpha1.Problem{c.p}); err == nil || err.Error() != "the chunk carries what a snapshot may not: "+c.want {
			t.Errorf("%s: %v", name, err)
		}
	}
	// The member list made while Talos holds no API server's address, and
	// the one that misses machines.
	for _, code := range []string{"no-api-server-addresses", "members-partial"} {
		if err := Check(nil, []*linkv1alpha1.Problem{{What: KindMember, Code: code}}); err != nil {
			t.Errorf("the member list's %s was refused: %v", code, err)
		}
	}
}

// A chunk is counted on the wire before it is decoded, and what this build
// does not know of it is dropped.
func TestAChunkIsCountedBeforeItIsDecoded(t *testing.T) {
	encode := func(m *linkv1alpha1.SnapshotChunkRequest) []byte {
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	many := &linkv1alpha1.SnapshotChunkRequest{}
	for range MaxChunkObjects + 1 {
		many.Objects = append(many.Objects, &linkv1alpha1.ObservedObject{})
	}
	wide := &linkv1alpha1.SnapshotChunkRequest{Objects: []*linkv1alpha1.ObservedObject{{}, {}}}
	for range MaxChunkFields/2 + 1 {
		wide.Objects[0].Fields = append(wide.Objects[0].Fields, &linkv1alpha1.ObservedField{})
		wide.Objects[1].Fields = append(wide.Objects[1].Fields, &linkv1alpha1.ObservedField{})
	}
	troubled := &linkv1alpha1.SnapshotChunkRequest{}
	for range MaxChunkProblems + 1 {
		troubled.Problems = append(troubled.Problems, &linkv1alpha1.Problem{})
	}
	for name, b := range map[string][]byte{
		"more objects than a chunk holds":  encode(many),
		"more fields than a chunk holds":   encode(wide),
		"more problems than a chunk holds": encode(troubled),
		"more bytes than a chunk holds":    make([]byte, MaxChunkBytes+1),
		"bytes that are no message":        {0x4a, 0x7f, 0x01},
	} {
		var m linkv1alpha1.SnapshotChunkRequest
		if err := Decode(b, &m); !errors.Is(err, ErrRefused) {
			t.Errorf("%s: %v, want a refusal", name, err)
		}
		if len(m.GetObjects())+len(m.GetProblems()) != 0 {
			t.Errorf("%s was decoded all the same", name)
		}
	}
	at := &linkv1alpha1.SnapshotChunkRequest{Epoch: 3, Objects: []*linkv1alpha1.ObservedObject{{Machine: "10.0.0.1"}}}
	b := encode(at)
	// A field no build knows, with the owner's text in it.
	b = append(b, 0xfa, 0x01, byte(len(marker)))
	b = append(b, marker...)
	var m linkv1alpha1.SnapshotChunkRequest
	if err := Decode(b, &m); err != nil || m.GetEpoch() != 3 || len(m.GetObjects()) != 1 {
		t.Fatalf("a chunk with a field this build does not know: %v, %v", &m, err)
	}
	if again := encode(&m); strings.Contains(string(again), marker) {
		t.Error("a field this build does not know was kept with the chunk")
	}
}

// The entries exempt from the rule of secret names are exactly the entries
// of the lists that are in clear and are named like a secret: a new one
// fails here until it is read and written down.
func TestTheSecretNamedEntriesAreTheListsOwn(t *testing.T) {
	found := map[[2]string]bool{}
	for _, l := range supported() {
		for _, e := range l.Entries() {
			if e.Class == allowlist.Clear && e.Shape != allowlist.ShapeMapKey && namesSecret(e.Path) {
				found[[2]string{e.Kind, e.Path}] = true
			}
		}
	}
	if len(found) == 0 {
		t.Fatal("the lists hold no clear entry named like a secret: the lists were not read")
	}
	if !maps.Equal(found, secretNamed) {
		t.Errorf("clear entries of the lists named like a secret: %v\nexempt from the rule: %v", found, secretNamed)
	}
}

// What the hub counts for a decoded chunk is no less than what decoding it
// allocates, for a chunk of many small fields and for one of few large
// ones.
func TestHeldBytesCoverWhatDecodingAllocates(t *testing.T) {
	small := &linkv1alpha1.SnapshotChunkRequest{Stream: "s1", Snapshot: "snap", KeyGeneration: "k1"}
	for i := range 1000 {
		o := &linkv1alpha1.ObservedObject{Machine: fmt.Sprintf("10.0.%d.%d", i/250, i%250), Kind: ConfigKindPrefix + "VRFConfig"}
		for j := range 16 {
			o.Fields = append(o.Fields, &linkv1alpha1.ObservedField{Path: fmt.Sprintf("routes[%05d].mtu", i*16+j), Value: clear("1")})
		}
		small.Objects = append(small.Objects, o)
	}
	large := &linkv1alpha1.SnapshotChunkRequest{}
	for i := range 1500 {
		large.Objects = append(large.Objects, object(KindService, "state", clear(strings.Repeat("a", 500))))
		large.Problems = append(large.Problems, &linkv1alpha1.Problem{Machine: fmt.Sprintf("10.0.%d.%d", i/250, i%250), What: KindService, Code: "read-failed"})
	}
	for name, m := range map[string]*linkv1alpha1.SnapshotChunkRequest{"many small fields": small, "few large values": large} {
		b, err := proto.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		var before, after runtime.MemStats
		var decoded linkv1alpha1.SnapshotChunkRequest
		runtime.GC()
		runtime.ReadMemStats(&before)
		if err := Decode(b, &decoded); err != nil {
			t.Fatal(err)
		}
		runtime.ReadMemStats(&after)
		allocated, counted := int64(after.TotalAlloc-before.TotalAlloc), HeldBytes(&decoded)
		t.Logf("%s: %d bytes on the wire, %d allocated by decoding, %d counted", name, len(b), allocated, counted)
		if counted < allocated {
			t.Errorf("%s: %d bytes are counted for a chunk whose decoding allocates %d", name, counted, allocated)
		}
		if counted > 4*allocated {
			t.Errorf("%s: %d bytes are counted for a chunk whose decoding allocates %d: the estimate is far off", name, counted, allocated)
		}
	}
}

// No object stands in a snapshot twice: of one machine, of one kind, with
// one name. The same kind on another machine, or with another name, is
// another object.
func TestNoObjectTwiceInASnapshot(t *testing.T) {
	named := func(machine, kind string, name *linkv1alpha1.ObservedValue) *linkv1alpha1.ObservedObject {
		return &linkv1alpha1.ObservedObject{Machine: machine, Kind: kind, Name: name}
	}
	legacy := ConfigKindPrefix + "v1alpha1"
	distinct := []*linkv1alpha1.ObservedObject{
		named("10.0.0.1", legacy, nil), named("10.0.0.2", legacy, nil), named("10.0.0.1", KindVersion, nil),
		named("10.0.0.1", KindService, clear("kubelet")), named("10.0.0.1", KindService, clear("etcd")),
		named("10.0.0.1", KindService, digest(32)), named("10.0.0.1", KindService, &linkv1alpha1.ObservedValue{Form: &linkv1alpha1.ObservedValue_Digest{Digest: []byte(strings.Repeat("x", 32))}}),
		// A clear name and a digest of the same bytes are two names.
		named("10.0.0.1", KindService, clear(strings.Repeat("\x00", 32))),
	}
	if err := CheckWhole(distinct); err != nil {
		t.Errorf("objects that differ in machine, kind or name: %v", err)
	}
	for i, twice := range []*linkv1alpha1.ObservedObject{named("10.0.0.1", legacy, nil), named("10.0.0.1", KindService, clear("etcd")), named("10.0.0.1", KindService, digest(32))} {
		err := CheckWhole(append(slices.Clone(distinct), twice))
		want := "the chunk carries what a snapshot may not: object 8 of the snapshot: the same object of the same machine stands in the snapshot twice"
		if !errors.Is(err, ErrRefused) || err.Error() != want {
			t.Errorf("case %d: %v; want %q", i, err, want)
		}
	}
}

// The values the components no longer send are refused by their paths: a
// static pod's restarts, a workload's up-to-date and available counts.
func TestTheComponentsSendOnlyWhatIsShown(t *testing.T) {
	const unknownPath = "object 0, field 0: a path that an object of its kind does not have in any list of the hub"
	workload := func(path string) *linkv1alpha1.ObservedObject {
		o := object(KindDeployment, path, clear("2"))
		o.Machine, o.Name = "", clear("coredns")
		return o
	}
	pod := object(KindStaticPod, "restarts", clear("2"))
	pod.Name = clear("kube-apiserver")
	for name, o := range map[string]*linkv1alpha1.ObservedObject{
		"restarts":  pod,
		"upToDate":  workload("upToDate"),
		"available": workload("available"),
	} {
		err := Check([]*linkv1alpha1.ObservedObject{o}, nil)
		if err == nil || !strings.Contains(err.Error(), unknownPath) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// What is shown is taken.
	ok := object(KindDeployment, "desired", clear("2"), "imagesCut", clear("true"), "ready", clear("1"))
	ok.Machine, ok.Name = "", clear("coredns")
	if err := Check([]*linkv1alpha1.ObservedObject{ok}, nil); err != nil {
		t.Errorf("a workload as the agent sends it: %v", err)
	}
}
