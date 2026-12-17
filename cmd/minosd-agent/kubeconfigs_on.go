//go:build manage

package main

import (
	"context"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/upgrade"
)

// configs is a Kubernetes upgrade's way to a machine's configuration: the
// apply engine's Talos client, with its one ApplyConfiguration call, made
// from the credential the cluster mounts.
type configs struct{ t apply.Talos }

func openConfigs(ctx context.Context) (upgrade.Configs, error) {
	t, err := apply.OpenTalos(ctx, observe.MountedTalosConfig, "", talosEndpoints, mountedNodes())
	if err != nil {
		return nil, err
	}
	return configs{t}, nil
}

func (c configs) Active(ctx context.Context, node string) ([]byte, error) {
	return c.t.MachineConfig(ctx, node)
}

func (c configs) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	return c.t.StoredConfig(ctx, node)
}

func (c configs) ActiveVersion(ctx context.Context, node string) (uint64, error) {
	return c.t.ActiveVersion(ctx, node)
}

// Apply tries a configuration, or keeps it without a reboot: the apply
// engine's two modes, and no other.
func (c configs) Apply(ctx context.Context, node string, cfg []byte, try bool, window time.Duration) error {
	mode := apply.ModeNoReboot
	if try {
		mode = apply.ModeTry
	}
	err := c.t.Apply(ctx, node, cfg, mode, window)
	if errors.Is(err, apply.ErrLocked) {
		return upgrade.ErrConfigLocked
	}
	return err
}

func (c configs) Close() error { return c.t.Close() }

// images moves the image fields with the apply engine's builder.
type images struct{}

func (images) Image(raw []byte, field string) (string, error) { return apply.ImageOf(raw, field) }

func (images) Build(raw []byte, field, image string) ([]byte, error) {
	return apply.BuildImage(raw, field, image)
}

func (images) Same(a, b []byte) bool { return apply.SameConfig(a, b) }

func (images) ProxyOn(raw []byte) (bool, error) { return apply.ProxyOn(raw) }
