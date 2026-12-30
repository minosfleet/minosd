package apply

import (
	"bytes"
	"context"
	"slices"
	"testing"

	"github.com/minosfleet/minosd/internal/agentdocs"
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

// Only a machine about to be written is refused for documents of the
// agent's names. A control plane that holds them and is not chosen is only
// read, for its settling time and for the cluster's bundle: an apply to a
// worker goes on, and the control plane runs and keeps what it did, its
// documents included. On Talos 1.15 every control plane holds the agent's.
func TestAControlPlaneLookedAtWithTheAgentsDocumentsLetsAWorkerBeWritten(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			c := newCluster(t, line, "cp", "worker")
			cp := c.byHost("cp-a")
			with := append(slices.Clone(cp.active), agentPair...)
			cp.active, cp.stored, cp.keptRes = with, slices.Clone(with), true
			worker := c.byHost("worker-b")
			e := c.engine(t, &events{}, nil)
			r := e.runChosen(context.Background(), labels[line], []string{worker.addr}, nil)
			wantOutcome(t, c, r, "cp-a notChosen", "worker-b confirmed")
			wantApplies(t, c, "worker-b try", "worker-b no-reboot")
			if !bytes.Equal(cp.active, with) || !bytes.Equal(cp.stored, with) {
				t.Error("the control plane that was only read changed")
			}
			if !bytes.Contains(cp.active, []byte("name: minosd-agent")) {
				t.Error("the control plane lost the agent's documents")
			}
		})
	}
}

// addsDuringTry is a machine's reader that gives it documents of the
// agent's names once its try was sent: someone wrote and kept them
// meanwhile.
type addsDuringTry struct {
	Talos
	c    *cluster
	n    *fnode
	docs string
}

func (a addsDuringTry) MachineConfig(ctx context.Context, node string) (agentdocs.Machine, error) {
	a.c.mu.Lock()
	if node == a.n.addr && len(a.c.tries) > 0 && !bytes.Contains(a.n.active, []byte(a.docs)) {
		// Kept too, as by an apply that keeps: Talos taking the try back
		// leaves them.
		a.n.active = append(slices.Clone(a.n.active), a.docs...)
		a.n.stored = append(slices.Clone(a.n.stored), a.docs...)
	}
	a.c.mu.Unlock()
	return a.Talos.MachineConfig(ctx, node)
}

// A document of the agent's names that comes during a try is not removed
// by the confirmation, which is sent whole: nothing more is sent to the
// machine, its step of keeping says why, and the reads that only watch the
// try go back take the owner's part.
func TestADocumentThatComesDuringATryIsNotConfirmedAway(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			c := newCluster(t, line, "worker")
			w := c.byHost("worker-a")
			e := c.engineWith(t, &events{}, func(cfg *Config) {
				cfg.Open = func(ctx context.Context) (Talos, error) {
					inner, err := c.open(ctx)
					return addsDuringTry{inner, c, w, agentPair}, err
				}
			})
			r := e.run(context.Background(), labels[line])
			wantApplies(t, c, "worker-a try")
			var kept []string
			for _, m := range r.Machines {
				if m.State == Confirmed {
					t.Errorf("%s confirmed", m.Machine)
				}
				for _, s := range m.Steps {
					if s.Kind == StepKept {
						kept = append(kept, string(s.Outcome)+" "+string(s.Reason))
					}
				}
			}
			if want := []string{string(OutcomeFailed) + " " + string(ReasonDocumentNotShown)}; !slices.Equal(kept, want) {
				t.Errorf("the steps of keeping were %v, want %v", kept, want)
			}
			// Talos takes the try back at the end of its window: the owner's
			// part is what it was, and the engine sees that.
			if len(r.Machines) != 1 || r.Machines[0].State != RolledBack {
				t.Errorf("the machine ended %+v, want rolled back", r.Machines)
			}
		})
	}
}
