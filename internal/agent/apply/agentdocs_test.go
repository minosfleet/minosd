package apply

import (
	"bytes"
	"slices"
	"testing"
)

// The agent's documents on Talos 1.15, and an owner's own volume of a name
// under the agent's prefix, which a machine of 1.13 or 1.14 may hold.
const (
	agentPair = `---
apiVersion: v1alpha1
kind: ContainerConfig
name: minosd-agent
image: ghcr.io/minosfleet/minosd-agent@sha256:0000000000000000000000000000000000000000000000000000000000000001
---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: minosd-agent
volumeType: directory
`
	ownersReserved = `---
apiVersion: v1alpha1
kind: UserVolumeConfig
name: Minosd-Agent-Backup
volumeType: directory
`
)

// A machine that holds a document of a name kept for the agent, the
// agent's own or an owner's, in what it runs or in what it keeps, is
// refused before anything is sent to it: the engine builds from the
// owner's part and sends a whole configuration, which would remove those
// documents. As with every machine refused, the rollout stops before its
// first send; afterwards the machine runs and keeps what it did.
func TestAMachineWithDocumentsOfTheAgentsNamesIsNotWritten(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		for name, tc := range map[string]struct {
			docs   string
			active bool
		}{
			"the agent's own, run":       {agentPair, true},
			"an owner's, run":            {ownersReserved, true},
			"an owner's, only kept":      {ownersReserved, false},
			"the agent's own, only kept": {agentPair, false},
		} {
			t.Run(line+", "+name, func(t *testing.T) {
				c := newCluster(t, line, "cp", "worker")
				w := c.byHost("worker-b")
				with := append(slices.Clone(w.active), tc.docs...)
				if tc.active {
					w.active, w.stored = with, with
				} else {
					w.stored = with
				}
				w.keptRes = true
				active, stored := slices.Clone(w.active), slices.Clone(w.stored)
				r, _ := run(t, c, line)
				wantOutcome(t, c, r, "cp-a skipped halted", "worker-b refused documentNotShown")
				wantApplies(t, c)
				if !bytes.Equal(w.active, active) || !bytes.Equal(w.stored, stored) {
					t.Error("the refused machine's configuration changed")
				}
			})
		}
	}
}
