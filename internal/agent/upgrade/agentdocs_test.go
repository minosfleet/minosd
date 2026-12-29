package upgrade

import (
	"context"
	"testing"
)

// leftOutConfigs is a Talos API whose reads of node's configuration, the
// one it runs or the one it keeps, say that the machine holds documents of
// the agent's names (ErrLeftOut), counting the reads.
type leftOutConfigs struct {
	fc
	node   string
	stored bool
	reads  *int
}

func (l leftOutConfigs) Active(ctx context.Context, node string) ([]byte, error) {
	if node == l.node && !l.stored {
		*l.reads++
		return nil, ErrLeftOut
	}
	return l.fc.Active(ctx, node)
}

func (l leftOutConfigs) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	if node == l.node && l.stored {
		*l.reads++
		return nil, false, ErrLeftOut
	}
	return l.fc.Stored(ctx, node)
}

// A Kubernetes upgrade refuses a machine that holds documents of the
// agent's names, in what it runs or in what it keeps: a change built on
// the owner's part and sent whole would remove them, so it would change
// more than the one image field (imageNotBuilt). Nothing is tried, pulled
// or kept, and the read is not waited on again.
func TestAKubernetesUpgradeRefusesAMachineWithTheAgentsDocuments(t *testing.T) {
	for name, stored := range map[string]bool{"run": false, "kept": true} {
		t.Run(name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			reads := 0
			e := kubeEngine(t, c, "10.0.1.10", func(cfg *Config) {
				cfg.OpenConfigs = func(context.Context) (Configs, error) {
					return leftOutConfigs{fc{c}, "10.0.1.10", stored, &reads}, nil
				}
			})
			began := c.now()
			rep := e.Run(context.Background(), kreq(k8sTo), Control{})
			if rep.End != EndRefused || rep.Refused != ReasonImageNotBuilt {
				t.Fatalf("end %q refused %q, want %q %q; %v", rep.End, rep.Refused, EndRefused, ReasonImageNotBuilt, states(rep))
			}
			if len(c.tries()) != 0 || len(c.written("pull")) != 0 || len(c.written("pullcri")) != 0 || len(c.written("keep")) != 0 {
				t.Errorf("a machine changed: %v", c.writes)
			}
			if reads == 0 {
				t.Error("the machine's configuration was not read: the test proves nothing")
			}
			if waited := c.now().Sub(began); waited >= DefaultReadRetry/2 {
				t.Errorf("the refusal waited %s: a machine with the agent's documents was read again as a failed read", waited)
			}
		})
	}
}
