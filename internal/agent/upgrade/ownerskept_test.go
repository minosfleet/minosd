package upgrade

import (
	"context"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"
)

// One extension is enough: a machine that runs it and names no schematic is
// refused. Talos's own installer would bring the machine up without the
// extension, a driver of its disks or of its network for example.
func TestAMachineWithOneExtensionIsNotStock(t *testing.T) {
	if s, why := ownSchematic(Source{NoSchematic: true, Extensions: 1, Platform: "metal", Arch: "amd64"}); why != ReasonExtensionsNoSchematic {
		t.Errorf("one extension and no schematic: %q, %q; want %q", s, why, ReasonExtensionsNoSchematic)
	}
}

// While a Kubernetes upgrade is at the control plane, the owner gives the
// worker's kubelet an image from another registry, or of a later version.
// The run ends that machine with configChanged and leaves the owner's image:
// written over, the owner's change would be lost without a word.
func TestAnImageTheOwnerChangesDuringTheRunIsKept(t *testing.T) {
	for _, tc := range []struct{ name, image string }{
		{"of another registry", "registry.example/own/kubelet:" + k8sFrom},
		{"past the target", "ghcr.io/siderolabs/kubelet:v1.99.0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newKubeCluster(1, 1, k8sFrom)
			c.onWrite = func(n int) {
				if strings.HasPrefix(c.writes[n-1], "try 10.0.0.10 apiServer") {
					setField(c, "10.0.1.10", "kubelet", tc.image)
				}
			}
			rep := kubeEngine(t, c, "10.0.0.10").Run(context.Background(), kreq(k8sTo), Control{})
			if got := states(rep)["10.0.1.10"]; got != "failed/configChanged" {
				t.Errorf("the worker: %q (end %q)", got, rep.End)
			}
			if slices.Contains(c.tries(), "10.0.1.10 kubelet") || c.m("10.0.1.10").kc.active["kubelet"] != tc.image {
				t.Errorf("the owner's image was overwritten: %v, %q", c.tries(), c.m("10.0.1.10").kc.active["kubelet"])
			}
		})
	}
}

// changedBehind changes node's configuration, active and kept, right after
// the run's confirmation of a change on it.
type changedBehind struct {
	fc
	node string
}

func (n changedBehind) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	err := n.fc.Apply(ctx, node, cfg, try, window)
	if !try && node == n.node {
		n.c.mu.Lock()
		k := n.c.m(node).kc
		k.active["other"] = "by someone else"
		k.stored = maps.Clone(k.active)
		k.version++
		n.c.mu.Unlock()
	}
	return err
}

// A change is done when the machine is read and holds what was sent. Someone
// changes the configuration right after the confirmation: the machine is not
// said to be done, or the owner would take it for upgraded as planned.
func TestAConfirmedImageIsReadBack(t *testing.T) {
	c := newKubeCluster(1, 1, k8sFrom)
	rep := kubeEngine(t, c, "10.0.0.10", func(cfg *Config) {
		cfg.OpenConfigs = func(context.Context) (Configs, error) { return changedBehind{fc{c}, "10.0.1.10"}, nil }
	}).Run(context.Background(), kreq(k8sTo), Control{})
	if got := states(rep)["10.0.1.10"]; got != "failed/configChanged" {
		t.Errorf("the worker: %q (end %q)", got, rep.End)
	}
}
