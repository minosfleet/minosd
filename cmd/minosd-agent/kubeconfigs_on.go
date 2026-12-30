//go:build manage

package main

import (
	"context"
	"errors"
	"time"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/upgrade"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

// configs is a Kubernetes upgrade's way to a machine's configuration: the
// apply engine's Talos client, with its one ApplyConfiguration call, made
// from the credential the form gives.
type configs struct{ t apply.Talos }

func openConfigs(ctx context.Context) (upgrade.Configs, error) {
	t, err := apply.OpenTalos(ctx, here.Talos(), "", talosEndpoints, mountedNodes())
	if err != nil {
		return nil, err
	}
	return configs{t}, nil
}

func (c configs) Active(ctx context.Context, node string) ([]byte, error) {
	m, err := c.t.MachineConfig(ctx, node)
	if err != nil {
		return nil, err
	}
	return ownerPart(m)
}

func (c configs) Stored(ctx context.Context, node string) ([]byte, bool, error) {
	m, found, err := c.t.StoredConfig(ctx, node)
	if err != nil || !found {
		return nil, found, err
	}
	raw, err := ownerPart(m)
	return raw, err == nil || errors.Is(err, upgrade.ErrLeftOut), err
}

// ownerPart is the owner's part of a read, given with upgrade.ErrLeftOut
// when anything was left out of it (upgrade.Configs).
func ownerPart(m agentdocs.Machine) ([]byte, error) {
	left, err := m.Left()
	if err != nil {
		return nil, err
	}
	raw, err := m.Bytes()
	switch {
	case err != nil:
		return nil, err
	case left.Total() > 0:
		return raw, upgrade.ErrLeftOut
	}
	return raw, nil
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
