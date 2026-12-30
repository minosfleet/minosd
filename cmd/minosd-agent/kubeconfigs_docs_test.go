//go:build manage

package main

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/agent/upgrade"
	"github.com/minosfleet/minosd/internal/agentdocs"
)

// readTalos is an apply.Talos whose reads give fixed texts, split as the
// agent's readers split; any other call panics.
type readTalos struct {
	apply.Talos
	active, stored []byte
}

func (r readTalos) MachineConfig(context.Context, string) (agentdocs.Machine, error) {
	return observe.ReadConfigBytes(r.active)
}

func (r readTalos) StoredConfig(context.Context, string) (agentdocs.Machine, bool, error) {
	if r.stored == nil {
		return agentdocs.Machine{}, false, nil
	}
	m, err := observe.ReadConfigBytes(r.stored)
	return m, err == nil, err
}

// A Kubernetes upgrade reads the owner's part of a machine, and, with it,
// upgrade.ErrLeftOut for one whose configuration, run or kept, holds a
// document of the agent's names.
func TestTheUpgradesReadsLeaveNothingOut(t *testing.T) {
	plain := []byte("version: v1alpha1\nmachine:\n  type: worker\n")
	with := append(append([]byte{}, plain...), "---\napiVersion: v1alpha1\nkind: UserVolumeConfig\nname: minosd-agent\nvolumeType: directory\n"...)
	ctx := context.Background()
	c := configs{readTalos{active: plain, stored: plain}}
	if raw, err := c.Active(ctx, "10.0.0.1"); err != nil || !bytes.Equal(raw, plain) {
		t.Errorf("Active of a plain machine: %q, %v", raw, err)
	}
	if raw, found, err := c.Stored(ctx, "10.0.0.1"); err != nil || !found || !bytes.Equal(raw, plain) {
		t.Errorf("Stored of a plain machine: %q, %v, %v", raw, found, err)
	}
	if _, found, err := (configs{readTalos{active: plain}}).Stored(ctx, "10.0.0.1"); err != nil || found {
		t.Errorf("Stored of a machine that keeps nothing: %v, %v", found, err)
	}
	// The owner's part comes with ErrLeftOut, for a read that only looks.
	ownersOnly := func(raw []byte) bool {
		return bytes.Contains(raw, []byte("type: worker")) && !bytes.Contains(raw, []byte("minosd-agent")) && !bytes.Contains(raw, []byte("UserVolumeConfig"))
	}
	if raw, err := (configs{readTalos{active: with, stored: plain}}).Active(ctx, "10.0.0.1"); !errors.Is(err, upgrade.ErrLeftOut) || !ownersOnly(raw) {
		t.Errorf("Active with the agent's document: %q, %v; want the owner's part and ErrLeftOut", raw, err)
	}
	if raw, found, err := (configs{readTalos{active: plain, stored: with}}).Stored(ctx, "10.0.0.1"); !errors.Is(err, upgrade.ErrLeftOut) || !found || !ownersOnly(raw) {
		t.Errorf("Stored with the agent's document: %q, %v, %v; want the owner's part and ErrLeftOut", raw, found, err)
	}
}
