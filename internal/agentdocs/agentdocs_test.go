package agentdocs

import (
	"bytes"
	"errors"
	"slices"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
)

// The rule, as the design states it: a document of any kind whose name
// starts with "minosd-agent", compared without regard to case, is reserved;
// exactly four are ours.
func TestReservedIsThePrefixInAnyKindWithoutCase(t *testing.T) {
	for _, c := range []struct {
		kind, name string
		reserved   bool
	}{
		{"ContainerConfig", "minosd-agent", true},
		{"UserVolumeConfig", "minosd-agent-manage", true},
		{"ContainerConfig", "minosd-agent-other", true},
		{"ExistingVolumeConfig", "minosd-agent", true},
		{"ExternalVolumeConfig", "minosd-agent-manage", true},
		{"InlineDataVolumeConfig", "minosd-agent", true},
		{"ExtensionServiceConfig", "minosd-agentx", true},
		{"ContainerConfig", "MINOSD-AGENT", true},
		{"UserVolumeConfig", "Minosd-Agent-Manage", true},
		// U+017F, the long s, folds to s.
		{"ContainerConfig", "mino\u017fd-agent", true},
		{"ContainerConfig", "minosd-agen", false},
		{"ContainerConfig", "minosd", false},
		{"ContainerConfig", "my-minosd-agent", false},
		{"ContainerConfig", " minosd-agent", false},
		{"ContainerConfig", "", false},
		{"v1alpha1", "", false},
		{"UserVolumeConfig", "data", false},
	} {
		if got := Reserved(c.kind, c.name); got != c.reserved {
			t.Errorf("Reserved(%q, %q) = %v, want %v", c.kind, c.name, got, c.reserved)
		}
	}
}

func TestOursIsTheClosedListExactly(t *testing.T) {
	want := []ID{
		{"ContainerConfig", "minosd-agent"}, {"UserVolumeConfig", "minosd-agent"},
		{"ContainerConfig", "minosd-agent-manage"}, {"UserVolumeConfig", "minosd-agent-manage"},
	}
	if got := Names(); !slices.Equal(got, want) {
		t.Fatalf("Names() = %v, want %v", got, want)
	}
	for _, id := range want {
		if !Ours(id.Kind, id.Name) {
			t.Errorf("Ours(%q, %q) = false", id.Kind, id.Name)
		}
	}
	for _, id := range []ID{
		{"ContainerConfig", "MINOSD-AGENT"}, {"ExistingVolumeConfig", "minosd-agent"},
		{"ContainerConfig", "minosd-agent-other"}, {"ExtensionServiceConfig", "minosd-agent"},
	} {
		if Ours(id.Kind, id.Name) {
			t.Errorf("Ours(%q, %q) = true", id.Kind, id.Name)
		}
	}
}

const machineV1 = `version: v1alpha1
machine:
  type: controlplane
  network:
    hostname: cp-1
`

const ourContainer = `apiVersion: v1alpha1
kind: ContainerConfig
name: minosd-agent
image: ghcr.io/minosfleet/minosd-agent@sha256:0000000000000000000000000000000000000000000000000000000000000001
`

const ourVolume = `apiVersion: v1alpha1
kind: UserVolumeConfig
name: minosd-agent
volumeType: directory
`

const foreignVolume = `apiVersion: v1alpha1
kind: ExistingVolumeConfig
name: Minosd-Agent-Old
discovery:
  volumeSelector:
    match: volume.partition_label == "OLD"
`

const ownerVolume = `apiVersion: v1alpha1
kind: UserVolumeConfig
name: data
volumeType: directory
`

const ownerService = `apiVersion: v1alpha1
kind: ExtensionServiceConfig
name: nut-client
environment:
  - UPS=ups1
`

func stream(docs ...string) []byte {
	var b bytes.Buffer
	for i, d := range docs {
		if i > 0 {
			b.WriteString("---\n")
		}
		b.WriteString(d)
	}
	return b.Bytes()
}

func parse(t *testing.T, docs ...string) Machine {
	t.Helper()
	m, err := Parse(stream(docs...))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return m
}

func idsOf(t *testing.T, m Machine) (owner []ID) {
	t.Helper()
	p, err := m.Owner()
	if err != nil {
		t.Fatalf("Owner: %v", err)
	}
	for _, d := range p.Documents() {
		owner = append(owner, idOf(d))
	}
	return owner
}

func TestSplitGivesTheOwnersPartAndASummaryOfOurs(t *testing.T) {
	m := parse(t, machineV1, ourContainer, ownerVolume, foreignVolume, ourVolume, ownerService)
	wantOwner := []ID{{"v1alpha1", ""}, {"UserVolumeConfig", "data"}, {"ExtensionServiceConfig", "nut-client"}}
	if got := idsOf(t, m); !slices.Equal(got, wantOwner) {
		t.Fatalf("the owner's part = %v, want %v", got, wantOwner)
	}
	s, err := m.plain()
	if err != nil {
		t.Fatal(err)
	}
	if got, want := s.Present(), []ID{{"ContainerConfig", "minosd-agent"}, {"UserVolumeConfig", "minosd-agent"}}; !slices.Equal(got, want) {
		t.Errorf("present = %v, want %v", got, want)
	}
	if got, want := s.Foreign(), []ID{{"ExistingVolumeConfig", "Minosd-Agent-Old"}}; !slices.Equal(got, want) {
		t.Errorf("foreign = %v, want %v", got, want)
	}
}

func TestSplitOfAConfigurationWithoutOurs(t *testing.T) {
	m := parse(t, machineV1, ownerVolume)
	s, err := m.plain()
	if err != nil {
		t.Fatal(err)
	}
	if len(s.Docs) != 0 {
		t.Fatalf("ours = %v, want none", s.Docs)
	}
	if got := idsOf(t, m); len(got) != 2 {
		t.Fatalf("the owner's part = %v", got)
	}
}

func TestSplitRefusesWhatItCannotRead(t *testing.T) {
	if _, err := Split(nil); !errors.Is(err, ErrUnreadable) {
		t.Errorf("Split(nil) = %v", err)
	}
	if _, err := Parse([]byte("apiVersion: v1alpha1\nkind: NoSuchKind\nname: x\n")); !errors.Is(err, ErrUnreadable) {
		t.Errorf("an unknown kind = %v", err)
	}
	del := "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\n$patch: delete\n"
	if _, err := Parse(stream(machineV1, del)); err == nil {
		t.Errorf("a deletion was split")
	}
}

func encoded(t *testing.T, docs ...string) map[ID][]byte {
	t.Helper()
	m := parse(t, docs...)
	out := map[ID][]byte{}
	for _, d := range append(slices.Clone(m.owner), m.reserved...) {
		b, err := encode(d)
		if err != nil {
			t.Fatal(err)
		}
		out[idOf(d)] = b
	}
	return out
}

func TestJoinPutsOursBackDocumentForDocument(t *testing.T) {
	read := parse(t, machineV1, ourContainer, ourVolume, foreignVolume)
	owner := parse(t, machineV1, ownerVolume)
	ownerPart, err := owner.Owner()
	if err != nil {
		t.Fatal(err)
	}
	joined, err := Join(ownerPart, read)
	if err != nil {
		t.Fatalf("Join: %v", err)
	}
	got := map[ID][]byte{}
	for _, d := range joined.Documents() {
		b, err := encode(d)
		if err != nil {
			t.Fatal(err)
		}
		got[idOf(d)] = b
	}
	want := encoded(t, machineV1, ownerVolume)
	// Ours, as Talos's encoder writes them without comments: four spaces
	// of indentation, the fields in the order of Talos's types, nothing
	// that was not set.
	want[ID{"ContainerConfig", "minosd-agent"}] = []byte("apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\nimage: ghcr.io/minosfleet/minosd-agent@sha256:0000000000000000000000000000000000000000000000000000000000000001\n")
	want[ID{"UserVolumeConfig", "minosd-agent"}] = []byte("apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: minosd-agent\nvolumeType: directory\n")
	want[ID{"ExistingVolumeConfig", "Minosd-Agent-Old"}] = []byte("apiVersion: v1alpha1\nkind: ExistingVolumeConfig\nname: Minosd-Agent-Old\ndiscovery:\n    volumeSelector:\n        match: volume.partition_label == \"OLD\"\n")
	if len(got) != len(want) {
		t.Fatalf("joined %d documents, want %d", len(got), len(want))
	}
	for id, w := range want {
		if !bytes.Equal(got[id], w) {
			t.Errorf("%v joined as\n%s\nwant\n%s", id, got[id], w)
		}
	}
	// The whole, written once, reads back to the same two parts.
	whole, err := joined.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(whole)
	if err != nil {
		t.Fatal(err)
	}
	if !OwnerOnly(read, back) || !OursOnly(owner, back) {
		t.Error("the joined configuration does not split back into the two parts")
	}
}

func TestJoinRefusesAnOwnersPartWithAReservedDocument(t *testing.T) {
	read := parse(t, machineV1, ourContainer)
	for name, doc := range map[string]string{
		"ours":      ourContainer,
		"foreign":   foreignVolume,
		"same name": "apiVersion: v1alpha1\nkind: ExistingVolumeConfig\nname: minosd-agent\ndiscovery:\n  volumeSelector:\n    match: volume.partition_label == \"X\"\n",
	} {
		p, err := Parse(stream(machineV1, doc))
		if err != nil {
			t.Fatal(err)
		}
		// The owner's part is made by hand here, as a caller could.
		whole, err := provider(append(slices.Clone(p.owner), p.reserved...))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := Join(whole, read); !errors.Is(err, ErrReserved) {
			t.Errorf("%s: Join = %v, want ErrReserved", name, err)
		}
	}
}

func TestOwnerOnlyHoldsOursByteForByte(t *testing.T) {
	before := parse(t, machineV1, ourContainer, ourVolume, ownerVolume)
	ownerChanged := parse(t, machineV1, ourContainer, ourVolume, ownerService)
	if !OwnerOnly(before, ownerChanged) {
		t.Error("a change of the owner's part alone was called more")
	}
	imageChanged := bytes.Replace([]byte(ourContainer), []byte("0001\n"), []byte("0002\n"), 1)
	if !bytes.Contains(imageChanged, []byte("0002")) {
		t.Fatal("the fixture did not change")
	}
	if OwnerOnly(before, parse(t, machineV1, string(imageChanged), ourVolume, ownerVolume)) {
		t.Error("a changed image of ours was called the owner's change only")
	}
	if OwnerOnly(before, parse(t, machineV1, ourContainer, ownerVolume)) {
		t.Error("a removed document of ours was called the owner's change only")
	}
	if OwnerOnly(before, parse(t, machineV1, ourContainer, ourVolume, foreignVolume, ownerVolume)) {
		t.Error("an added reserved document was called the owner's change only")
	}
}

func TestOursOnlyComparesTheOwnersPartParsed(t *testing.T) {
	before := parse(t, machineV1, ownerVolume, ownerService, ourContainer)
	// The same owner's documents in another order and another layout, and
	// our documents changed: only ours changed.
	relaid := "# the owner's service\napiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: nut-client\nenvironment: [UPS=ups1]\n"
	after := parse(t, ourVolume, relaid, machineV1, ownerVolume)
	if !OursOnly(before, after) {
		t.Error("the same owner's part in another order and layout was called changed")
	}
	if OursOnly(before, parse(t, machineV1, ownerVolume, ourContainer)) {
		t.Error("a removed owner's document was not seen")
	}
	changed := "version: v1alpha1\nmachine:\n  type: controlplane\n  network:\n    hostname: cp-2\n"
	if OursOnly(before, parse(t, changed, ownerVolume, ownerService, ourContainer)) {
		t.Error("a changed owner's field was not seen")
	}
}

// Bytes is the owner's part: the text as read, byte for byte, when the
// configuration holds no reserved document; without the reserved ones
// otherwise, every owner's document kept. Left counts what is left out.
func TestBytesIsTheOwnersPartAndLeftCountsTheRest(t *testing.T) {
	plain := stream(machineV1, ownerVolume, ownerService)
	m, err := Parse(plain)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.Bytes(); err != nil || !bytes.Equal(got, plain) {
		t.Errorf("without a reserved document: Bytes = %q, %v; want the text as read", got, err)
	}
	if l, err := m.Left(); err != nil || l != (Left{}) {
		t.Errorf("without a reserved document: Left = %+v, %v", l, err)
	}

	m = parse(t, ourContainer, machineV1, ourVolume, ownerVolume, foreignVolume, ownerService)
	got, err := m.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(got)
	if err != nil {
		t.Fatalf("the owner's part does not read back: %v", err)
	}
	want := []ID{{"v1alpha1", ""}, {"UserVolumeConfig", "data"}, {"ExtensionServiceConfig", "nut-client"}}
	if ids := idsOf(t, back); !slices.Equal(ids, want) {
		t.Errorf("the owner's part holds %v, want %v", ids, want)
	}
	if l, _ := back.Left(); l != (Left{}) {
		t.Errorf("the owner's part leaves out %+v of itself", l)
	}
	if !OursOnly(back, parse(t, machineV1, ownerVolume, ownerService)) {
		t.Error("the owner's part is not the owner's documents as they were")
	}
	for _, s := range []string{"minosd-agent", "Minosd-Agent", "partition_label"} {
		if bytes.Contains(got, []byte(s)) {
			t.Errorf("the owner's part holds %q", s)
		}
	}
	if l, err := m.Left(); err != nil || l != (Left{Agent: 2, Foreign: 1}) || l.Total() != 3 {
		t.Errorf("Left = %+v, %v; want the agent's 2 and 1 foreign", l, err)
	}

	var zero Machine
	if _, err := zero.Bytes(); !errors.Is(err, ErrNotSplit) {
		t.Errorf("Bytes of a machine not split: %v", err)
	}
	if _, err := zero.Left(); !errors.Is(err, ErrNotSplit) {
		t.Errorf("Left of a machine not split: %v", err)
	}
}

// Read keeps the text of the provider it is given: a machine without a
// reserved document reads as Talos gave it.
func TestReadKeepsTheProvidersText(t *testing.T) {
	raw := stream(machineV1, ownerVolume)
	p, err := configloader.NewFromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	m, err := Read(p)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.Bytes(); err != nil || !bytes.Equal(got, raw) {
		t.Errorf("Bytes = %q, %v; want the provider's text", got, err)
	}
}
