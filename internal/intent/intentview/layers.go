package intentview

import (
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/minosfleet/minosd/internal/api/server"
)

// Targeted layers of a cluster's intent, as the hub and the in-memory
// server read them: the target a write sends is checked and kept as JSON in
// one form, and layers are listed in the order they take effect.

// Ranks of the targets: a narrower target takes effect after a broader one,
// so it wins on the same field. The intent's own text, which reaches every
// machine, comes before all of them.
const (
	RankRole    = 1
	RankLabels  = 2
	RankMachine = 3
)

// LayerTarget is a layer's target as it is kept.
type LayerTarget struct {
	// JSON is the target in the form it is kept and served in.
	JSON string
	Rank int
	// MachineID is the machine of a machine target.
	MachineID string
}

var (
	// layerLabelKey and layerLabelValue are the contract's rules for labels.
	layerLabelKey   = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._/-]{0,251}[A-Za-z0-9])?$`)
	layerLabelValue = regexp.MustCompile(`^[A-Za-z0-9._-]{0,63}$`)
)

// maxLayerLabels and maxLayerMachineID are the contract's bounds.
const (
	maxLayerLabels    = 64
	maxLayerMachineID = 128
)

// ReadTarget checks the target a client sent. A target the contract
// refuses gets the detail of a 422, and nothing else.
func ReadTarget(t server.IntentLayerTarget) (LayerTarget, string) {
	kind, err := t.Discriminator()
	if err != nil {
		return LayerTarget{}, "a layer's target is an object with a kind: role, labels or machine"
	}
	var (
		out  LayerTarget
		kept any
	)
	switch kind {
	case string(server.IntentLayerTargetRole):
		r, err := t.AsIntentLayerRoleTarget()
		if err != nil || (r.Role != server.Controlplane && r.Role != server.Worker) {
			return LayerTarget{}, "a role target names the role controlplane or worker"
		}
		out.Rank, kept = RankRole, server.IntentLayerRoleTarget{Kind: server.IntentLayerTargetRole, Role: r.Role}
	case string(server.IntentLayerTargetLabels):
		l, err := t.AsIntentLayerLabelsTarget()
		if err != nil || len(l.Labels) == 0 || len(l.Labels) > maxLayerLabels {
			return LayerTarget{}, fmt.Sprintf("a labels target names 1 to %d labels", maxLayerLabels)
		}
		for k, v := range l.Labels {
			if !layerLabelKey.MatchString(k) || !layerLabelValue.MatchString(v) {
				return LayerTarget{}, "a label key must be 1 to 253 letters, digits, dots, dashes, underscores and slashes, and start and end with a letter or a digit; a value up to 63 letters, digits, dots, dashes and underscores"
			}
		}
		out.Rank, kept = RankLabels, server.IntentLayerLabelsTarget{Kind: server.IntentLayerTargetLabels, Labels: l.Labels}
	case string(server.IntentLayerTargetMachine):
		m, err := t.AsIntentLayerMachineTarget()
		if err != nil || m.MachineId == "" || len(m.MachineId) > maxLayerMachineID {
			return LayerTarget{}, "a machine target names a machine id"
		}
		out.Rank, out.MachineID = RankMachine, m.MachineId
		kept = server.IntentLayerMachineTarget{Kind: server.IntentLayerTargetMachine, MachineId: m.MachineId}
	default:
		return LayerTarget{}, "a layer's target has the kind role, labels or machine"
	}
	// Map keys are written in order, so one target has one form.
	b, err := json.Marshal(kept)
	if err != nil {
		return LayerTarget{}, "a layer's target could not be read"
	}
	out.JSON = string(b)
	return out, ""
}

// StoredTarget reads a kept target back, with its rank.
func StoredTarget(js string) (server.IntentLayerTarget, int, error) {
	var t server.IntentLayerTarget
	if err := t.UnmarshalJSON([]byte(js)); err != nil {
		return t, 0, fmt.Errorf("a kept layer target: %w", err)
	}
	read, problem := ReadTarget(t)
	if problem != "" {
		return t, 0, fmt.Errorf("a kept layer target: %s", problem)
	}
	return t, read.Rank, nil
}

// LayerOrderKey orders layers as they take effect: by rank, then position;
// the id breaks a tie.
func LayerOrderKey(rank int, position int32) string {
	return fmt.Sprintf("%d/%010d", rank, int64(position)-(-1<<31))
}
