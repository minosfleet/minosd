// The tests that take the agent's own digest key are of an external
// package: the agent's packages import agentdocs, never the reverse.
package agentdocs_test

import (
	"crypto/sha256"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/encoder"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

const (
	machineV1 = "version: v1alpha1\nmachine:\n  type: controlplane\n"
	container = "apiVersion: v1alpha1\nkind: ContainerConfig\nname: minosd-agent\n" +
		"image: ghcr.io/minosfleet/minosd-agent@sha256:0000000000000000000000000000000000000000000000000000000000000001\n"
	volume = "apiVersion: v1alpha1\nkind: UserVolumeConfig\nname: minosd-agent\nvolumeType: directory\n"
)

func parse(t *testing.T, docs ...string) agentdocs.Machine {
	t.Helper()
	m, err := agentdocs.Parse([]byte(strings.Join(docs, "---\n")))
	if err != nil {
		t.Fatalf("Parse: %v", err)
	}
	return m
}

// keyOf is the agent's own digest key, through the form Ours takes.
func keyOf(t *testing.T) agentdocs.Keyed {
	t.Helper()
	k, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	return func(kind, place string, canonical []byte) (string, [sha256.Size]byte) {
		v := k.Digest(kind, place, canonical)
		return v.KeyGen, v.Digest
	}
}

// The summary that leaves the agent carries digests keyed with the
// cluster's key: equal for the same document under one key, different
// under another, never the plain digest of the document, and none at all
// without a key.
func TestTheSummaryIsKeyed(t *testing.T) {
	m := parse(t, machineV1, container, volume)
	k1, k2 := keyOf(t), keyOf(t)
	a, err := m.Ours(k1)
	if err != nil {
		t.Fatal(err)
	}
	again, err := parse(t, volume, machineV1, container).Ours(k1)
	if err != nil {
		t.Fatal(err)
	}
	b, err := m.Ours(k2)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := agentdocs.PlainOf(m)
	if err != nil {
		t.Fatal(err)
	}
	if len(a.Docs) != 2 || !slices.Equal(a.Docs, again.Docs) {
		t.Fatalf("one key, the same documents: %v and %v", a.Docs, again.Docs)
	}
	gen1, _ := k1("", "", nil)
	for i := range a.Docs {
		if a.Docs[i].KeyGen != gen1 || a.Docs[i].KeyGen == "" {
			t.Errorf("%v: key generation %q, want %q", a.Docs[i].ID, a.Docs[i].KeyGen, gen1)
		}
		if a.Docs[i].Digest == b.Docs[i].Digest {
			t.Errorf("%v: two keys give one digest", a.Docs[i].ID)
		}
		if a.Docs[i].Digest == plain.Docs[i].Digest {
			t.Errorf("%v: the keyed digest is the plain one", a.Docs[i].ID)
		}
	}
	if a.Docs[0].Digest == a.Docs[1].Digest {
		t.Error("two documents give one digest")
	}
	if _, err := m.Ours(nil); !errors.Is(err, agentdocs.ErrNoKey) {
		t.Errorf("Ours(nil) = %v, want ErrNoKey", err)
	}
}

// Each document's digest is made at its own place, its kind and name, of
// a kind of digest of its own: the same text under another name, or a
// digest of another kind made with the same key, never gives it. The place
// names no machine, so that the digests of one document on two control
// planes are equal under the cluster's one key.
func TestTheDigestHasItsKindAndPlace(t *testing.T) {
	type call struct{ kind, place string }
	var calls []call
	rec := agentdocs.Keyed(func(kind, place string, _ []byte) (string, [sha256.Size]byte) {
		calls = append(calls, call{kind, place})
		return "0123456789abcdef", sha256.Sum256([]byte(kind + "\x00" + place))
	})
	if _, err := parse(t, machineV1, volume, container).Ours(rec); err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(calls, func(a, b call) int { return strings.Compare(a.place, b.place) })
	want := []call{{"AgentDocument", "ContainerConfig/minosd-agent"}, {"AgentDocument", "UserVolumeConfig/minosd-agent"}}
	if !slices.Equal(calls, want) {
		t.Errorf("digests made at %v, want %v", calls, want)
	}
}

// What a caller does with the owner's part never changes the Machine: a
// later Owner gives the part as it was read.
func TestTheOwnersPartIsACopy(t *testing.T) {
	m := parse(t, machineV1, container)
	first, err := m.Owner()
	if err != nil {
		t.Fatal(err)
	}
	before, err := first.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	first.RawV1Alpha1().MachineConfig.MachineType = "worker"
	second, err := m.Owner()
	if err != nil {
		t.Fatal(err)
	}
	after, err := second.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Errorf("a change of the part given out changed the Machine:\n%s\nthen\n%s", before, after)
	}
}
