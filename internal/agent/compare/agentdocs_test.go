package compare

import (
	"context"
	"io"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// agentDocs are the agent's two documents on Talos 1.15 and an owner's
// own volume of a name under the agent's prefix, which a machine of 1.13
// or 1.14 may hold: two of the agent's, one foreign.
const agentDocs = `---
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

func withAgentDocs(raw []byte) []byte { return append(append([]byte{}, raw...), agentDocs...) }

// The comparison of a machine that holds the agent's documents is the
// comparison of the same machine without them: no difference, no value
// and no digest comes of them.
func TestTheAgentsDocumentsAreNoDifference(t *testing.T) {
	line := "1.14"
	machines := lineCluster(t, line, "", "machine:\n  nodeLabels:\n    minosd.io/probe: MARKER-DOCS-41\n")
	key, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	in := settingsIntent(line, "machine:\n  nodeLabels:\n    minosd.io/probe: other\n", nil)
	compareOf := func(cps, w []byte) []linkclient.IntentReport {
		t.Helper()
		p := settingsPass([][]byte{cps, w}, "v1.14.5")
		p.Key = func(context.Context) (*observe.Key, error) { return key, nil }
		return p.Compare(context.Background(), in, settingsAddrs[:2])
	}
	plain := compareOf(machines[0], machines[1])
	docs := compareOf(withAgentDocs(machines[0]), withAgentDocs(machines[1]))
	if len(plain) != 2 || plain[1].NotCompared || len(plain[1].Paths) == 0 {
		t.Fatalf("the plain machines were not compared: %+v", plain)
	}
	if !reflect.DeepEqual(plain, docs) {
		t.Errorf("the agent's documents changed the comparison:\n%+v\nthen\n%+v", plain, docs)
	}
}

// A config import of a machine that holds documents of the agent's names
// gives the owner's part, its digest the plain machine's, and counts what
// it left out. It gives no settings, and says why: an import with settings
// too would read as the whole machine.
func TestAnImportLeavesTheAgentsDocumentsOutAndSaysSo(t *testing.T) {
	cp, w1, _, _ := settingsClusterWith(t, "machine:\n  certSANs: [owner.example]\n", "", "")
	key, err := observe.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	read := func(w []byte) linkclient.ConfigImportMachine {
		t.Helper()
		r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w}}
		p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)),
			Key: func(context.Context) (*observe.Key, error) { return key, nil }}
		got, tooLarge := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2"}, "", nil)
		if tooLarge || len(got) != 2 {
			t.Fatalf("too large %v, %d machines", tooLarge, len(got))
		}
		return got[1]
	}
	plain, docs := read(w1), read(withAgentDocs(w1))
	if plain.Reason != "" || plain.Text == "" || plain.Settings == "" || plain.LeftOut != (linkclient.LeftOut{}) {
		t.Fatalf("the plain machine: %+v", plain)
	}
	if docs.Reason != "" || docs.Text != plain.Text || docs.Read != plain.Read || docs.Role != plain.Role {
		t.Errorf("the machine with the documents is not read as its owner's part:\n%+v\nwant the text and digest of\n%+v", docs, plain)
	}
	if docs.LeftOut != (linkclient.LeftOut{Agent: 2, Foreign: 1}) {
		t.Errorf("left out %+v, want the agent's 2 and 1 foreign", docs.LeftOut)
	}
	if docs.Settings != "" || docs.SettingsReason != linkclient.SettingsAgentDocument || docs.Contract != "" {
		t.Errorf("settings %q, reason %q, contract %q; want none, %q", docs.Settings, docs.SettingsReason, docs.Contract, linkclient.SettingsAgentDocument)
	}
	for _, s := range []string{"ContainerConfig", "minosd-agent", "Minosd-Agent"} {
		if strings.Contains(docs.Text, s) {
			t.Errorf("the import's text names %q", s)
		}
	}
}
