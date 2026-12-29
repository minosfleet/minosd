package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"net/netip"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"
)

// reserved are documents of the names kept for the agent: the observing
// pair of the agent on Talos 1.15, and an owner's own volume of a name
// under the prefix, which a machine of 1.13 or 1.14 may hold.
const reserved = `---
apiVersion: v1alpha1
kind: ContainerConfig
name: minosd-agent
image: ghcr.io/minosfleet/minosd-agent@sha256:0000000000000000000000000000000000000000000000000000000000000001
---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: minosd-agent
volumeType: directory
---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: Minosd-Agent-Backup
volumeType: directory
`

// The snapshot of a machine that holds documents of the agent's names is
// the snapshot of the same machine without them: no object, setting,
// digest or problem of the configuration comes of them, and nothing of
// their text is in it.
func TestTheSnapshotIsOfTheOwnersPart(t *testing.T) {
	cp := "10.0.0.2"
	key := testKey(t)
	with := func(raw []byte) Snapshot {
		t.Helper()
		f := &fakeTalos{
			members:  []Member{{ID: "cp-1", Hostname: "cp-1", MachineType: "controlplane", ControlPlane: true, Addresses: []netip.Addr{netip.MustParseAddr(cp)}}},
			versions: map[string]Version{cp: {Tag: "v1.14.5"}},
			configs:  map[string][]byte{cp: raw},
		}
		s, err := collector(f, key).Collect(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	plain := generatedConfig(t, machine.TypeControlPlane)
	a, b := with(plain), with(append(append([]byte{}, plain...), reserved...))
	ja, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	jb, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	if kinds(a, cp)["config/"] == 0 {
		t.Fatal("the plain machine gave no configuration object: the test proves nothing")
	}
	if !bytes.Equal(ja, jb) {
		t.Errorf("the documents of the agent's names changed the snapshot:\n%s\nthen\n%s", ja, jb)
	}
	for _, s := range []string{"ContainerConfig", "minosd-agent", "Minosd-Agent"} {
		if bytes.Contains(jb, []byte(s)) {
			t.Errorf("the snapshot names %q", s)
		}
	}
}
