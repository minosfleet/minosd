package agentdocs

import (
	"crypto/sha256"
	"errors"
	"slices"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
)

// A Machine that Split did not make is refused by everything that would act
// on it: its zero value never reads as "no documents of ours".
func TestAMachineNotSplitIsRefused(t *testing.T) {
	var zero Machine
	m := parse(t, machineV1, ourContainer, ownerVolume)
	key := Keyed(func(string, string, []byte) (string, [sha256.Size]byte) {
		return "0000000000000000", [sha256.Size]byte{}
	})
	if _, err := zero.Owner(); !errors.Is(err, ErrNotSplit) {
		t.Errorf("Owner = %v, want ErrNotSplit", err)
	}
	if _, err := zero.Ours(key); !errors.Is(err, ErrNotSplit) {
		t.Errorf("Ours = %v, want ErrNotSplit", err)
	}
	if _, err := zero.plain(); !errors.Is(err, ErrNotSplit) {
		t.Errorf("plain = %v, want ErrNotSplit", err)
	}
	owner, err := m.Owner()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Join(owner, zero); !errors.Is(err, ErrNotSplit) {
		t.Errorf("Join = %v, want ErrNotSplit", err)
	}
	for name, pair := range map[string][2]Machine{"both": {zero, zero}, "before": {zero, m}, "after": {m, zero}} {
		if OwnerOnly(pair[0], pair[1]) {
			t.Errorf("OwnerOnly, %s not split: true", name)
		}
		if OursOnly(pair[0], pair[1]) {
			t.Errorf("OursOnly, %s not split: true", name)
		}
	}
}

// A changed foreign reserved document is a change of the reserved part:
// the agent never writes it, so OwnerOnly is not true over it.
func TestOwnerOnlySeesAChangedForeignDocument(t *testing.T) {
	before := parse(t, machineV1, ourContainer, foreignVolume)
	changed := `apiVersion: v1alpha1
kind: ExistingVolumeConfig
name: Minosd-Agent-Old
discovery:
  volumeSelector:
    match: volume.partition_label == "NEW"
`
	if OwnerOnly(before, parse(t, machineV1, ourContainer, changed)) {
		t.Error("a changed foreign document was called the owner's change only")
	}
}

// The reserved part is the same whatever order the configuration holds it
// in: its summary is sorted by kind then name.
func TestTheSummaryIsInOneOrder(t *testing.T) {
	a := parse(t, machineV1, ourVolume, foreignVolume, ourContainer)
	b := parse(t, ourContainer, machineV1, foreignVolume, ourVolume)
	sa, err := a.plain()
	if err != nil {
		t.Fatal(err)
	}
	sb, err := b.plain()
	if err != nil {
		t.Fatal(err)
	}
	want := []ID{{"ContainerConfig", "minosd-agent"}, {"ExistingVolumeConfig", "Minosd-Agent-Old"}, {"UserVolumeConfig", "minosd-agent"}}
	var got []ID
	for _, d := range sa.Docs {
		got = append(got, d.ID)
	}
	if !slices.Equal(got, want) || !slices.Equal(sa.Docs, sb.Docs) {
		t.Errorf("summaries %v and %v, want both in the order %v", sa.Docs, sb.Docs, want)
	}
	if !OwnerOnly(a, b) {
		t.Error("the same reserved documents in another order were called changed")
	}
}

// A configuration that holds a patch's deletion is refused by Split: no
// machine's configuration holds one, and a deletion is no document to keep.
func TestSplitRefusesADeletion(t *testing.T) {
	del := "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\n$patch: delete\n"
	p, err := configloader.NewFromBytes(stream(machineV1, del), configloader.WithAllowPatchDelete(), configloader.WithNoValidation())
	if err != nil {
		t.Fatalf("Talos's loader: %v", err)
	}
	if _, err := Split(p); !errors.Is(err, ErrPatch) {
		t.Errorf("Split = %v, want ErrPatch", err)
	}
}
