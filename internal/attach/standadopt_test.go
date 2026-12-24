//go:build stand

package attach

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The cluster's configuration taken into the hub, as its owner does it
// first: a config import of every machine, saved. The walks write their own
// changes over that text (overAdopted): the settings are whole, so a text of
// the change alone would take every machine back to Talos's defaults.

// readImport makes a config import of the cluster and waits until it is
// read.
func (h *e2eHub) readImport(t *testing.T, clusterID string) client.ConfigImport {
	t.Helper()
	base := "/api/v1alpha1/clusters/" + clusterID + "/config-imports"
	var ci client.ConfigImport
	if code := h.call(http.MethodPost, base, nil, client.ConfigImportCreate{}, &ci); code != http.StatusCreated {
		t.Fatalf("making a config import: %d", code)
	}
	for deadline := time.Now().Add(4 * time.Minute); ci.State == client.ConfigImportStatePending || ci.State == client.ConfigImportStateReading; time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("the config import is still %s", ci.State)
		}
		if code := h.call(http.MethodGet, base+"/"+ci.Id, nil, nil, &ci); code != http.StatusOK {
			t.Fatalf("reading the config import: %d", code)
		}
	}
	if ci.State != client.ConfigImportStateReady {
		t.Fatalf("the config import ended %s", ci.State)
	}
	return ci
}

// adopt saves a config import of every machine as the cluster's
// configuration, over the one it has, and keeps its text for overAdopted.
func (h *e2eHub) adopt(t *testing.T, clusterID string) client.ClusterIntent {
	t.Helper()
	base := "/api/v1alpha1/clusters/" + clusterID
	var save client.ConfigImportSave
	var cur client.ClusterIntent
	switch code := h.call(http.MethodGet, base+"/intent", nil, nil, &cur); code {
	case http.StatusOK:
		save.IntentVersion = &cur.Version
	case http.StatusNotFound:
	default:
		t.Fatalf("reading the intent: %d", code)
	}
	ci := h.readImport(t, clusterID)
	var raw json.RawMessage
	if code := h.call(http.MethodPost, base+"/config-imports/"+ci.Id+"/save", nil, save, &raw); code != http.StatusCreated {
		t.Fatalf("saving the config import: %d %s", code, e2eProblem(raw))
	}
	h.scanAnswer(t, "the saved import", raw)
	var in client.ClusterIntent
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	if in.MachineIds == nil || len(*in.MachineIds) != len(ci.Machines) {
		t.Fatalf("the saved import covers %v; want the %d machines read", in.MachineIds, len(ci.Machines))
	}
	h.adopted = ""
	if in.Patches != nil {
		h.adopted = *in.Patches
	}
	return in
}

// overAdopted is the adopted text with a change written into it, in the
// form an owner types it: a mapping goes into the mapping there, a list's
// items after the ones there, any other value in place of it.
func (h *e2eHub) overAdopted(t *testing.T, change string) string {
	t.Helper()
	out, err := e2eWritten(h.adopted, change)
	if err != nil {
		t.Fatalf("writing a change into the settings: %v", err)
	}
	return out
}

func e2eWritten(text, change string) (string, error) {
	return mxEditWhole(text, func(docs *[]*yaml.Node) error {
		_, err := mxEditWhole(change, func(add *[]*yaml.Node) error {
			for _, d := range *add {
				if len(d.Content) == 0 || d.Content[0].Kind != yaml.MappingNode {
					return errors.New("a document that is no mapping")
				}
				kind, name := mxKind(d.Content[0])
				if m := mxDoc(*docs, kind, name); m != nil {
					mxWrite(m, d.Content[0])
				} else {
					mxRemovals(d.Content[0])
					*docs = append(*docs, d)
				}
			}
			return nil
		})
		return err
	})
}

// mxWrite writes the values of a mapping into another.
func mxWrite(into, from *yaml.Node) {
	mxRemovals(from)
	for i := 0; i+1 < len(from.Content); i += 2 {
		k, v := from.Content[i], from.Content[i+1]
		j := slices.IndexFunc(into.Content, func(n *yaml.Node) bool { return n.Value == k.Value })
		for j >= 0 && j%2 == 1 { // a value that reads as the key
			next := slices.IndexFunc(into.Content[j+1:], func(n *yaml.Node) bool { return n.Value == k.Value })
			if next < 0 {
				j = -1
				break
			}
			j += 1 + next
		}
		switch {
		case j < 0:
			into.Content = append(into.Content, k, v)
		case into.Content[j+1].Kind == yaml.MappingNode && v.Kind == yaml.MappingNode:
			mxWrite(into.Content[j+1], v)
		case into.Content[j+1].Kind == yaml.SequenceNode && v.Kind == yaml.SequenceNode:
			into.Content[j+1].Content = append(into.Content[j+1].Content, v.Content...)
		default:
			into.Content[j+1] = v
		}
	}
}

// mxRemovals writes a field that a patch deletes as settings do: !remove.
func mxRemovals(m *yaml.Node) {
	for i := 1; i < len(m.Content); i += 2 {
		v := m.Content[i]
		if v.Kind != yaml.MappingNode {
			continue
		}
		if len(v.Content) == 2 && v.Content[0].Value == "$patch" && v.Content[1].Value == "delete" {
			m.Content[i] = &yaml.Node{Kind: yaml.ScalarNode, Tag: "!remove", Style: yaml.TaggedStyle}
			continue
		}
		mxRemovals(v)
	}
}

// mxKind is a document's kind ("v1alpha1" for the machine configuration)
// and name.
func mxKind(m *yaml.Node) (kind, name string) {
	kind = "v1alpha1"
	for i := 0; i+1 < len(m.Content); i += 2 {
		switch m.Content[i].Value {
		case "kind":
			kind = m.Content[i+1].Value
		case "name":
			name = m.Content[i+1].Value
		}
	}
	return kind, name
}

// TestAChangeIsWrittenIntoTheSettings holds the walks' own editing.
func TestAChangeIsWrittenIntoTheSettings(t *testing.T) {
	text := "machine:\n  sysctls: !replace\n    a: \"1\"\n  certSANs:\n    - one\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: \"1\"\n"
	got, err := e2eWritten(text, "machine:\n  sysctls:\n    b: \"2\"\n  certSANs:\n    - two\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a: \"2\"\n  b:\n    $patch: delete\n---\napiVersion: v1alpha1\nkind: StaticHostConfig\nname: x\n")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"sysctls: !replace\n        a: \"1\"\n        b: \"2\"\n", "- one\n        - two\n", "a: \"2\"\n    b: !remove", "kind: StaticHostConfig\nname: x\n"} {
		if !strings.Contains(got, want) {
			t.Errorf("not written: %q in\n%s", want, got)
		}
	}
	if strings.Count(got, "KubeNodeConfig") != 1 {
		t.Errorf("a document written twice:\n%s", got)
	}
}
