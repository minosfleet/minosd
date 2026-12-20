package intentview

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/machinekeys"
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
	// Match are the keys of a match target, in the form
	// machinekeys.Check gives; nil for any other target.
	Match *machinekeys.Keys
}

// KeysDigest is the digest an outcome of the agent's match is kept with:
// of the target's kept JSON, so that an outcome is of those keys only.
func KeysDigest(targetJSON string) string {
	sum := sha256.Sum256([]byte(targetJSON))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// matchKeys reads a match target's keys strictly: a key the contract does
// not name is refused, never dropped, and the SMBIOS UUID is refused by
// name.
func matchKeys(t server.IntentLayerTarget) (machinekeys.Keys, string) {
	raw, err := t.MarshalJSON()
	if err != nil {
		return machinekeys.Keys{}, "a match target names its keys in match"
	}
	var whole struct {
		Kind  string          `json:"kind"`
		Match json.RawMessage `json:"match"`
		Role  *string         `json:"role"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&whole); err != nil || len(whole.Match) == 0 {
		return machinekeys.Keys{}, "a match target has the fields kind, match and role only"
	}
	role := ""
	if whole.Role != nil {
		if *whole.Role != string(server.Controlplane) && *whole.Role != string(server.Worker) {
			return machinekeys.Keys{}, "a match target's role is controlplane or worker"
		}
		role = *whole.Role
	}
	var names map[string]json.RawMessage
	if err := json.Unmarshal(whole.Match, &names); err != nil {
		return machinekeys.Keys{}, "a match target's match is an object of keys"
	}
	if _, ok := names["uuid"]; ok {
		return machinekeys.Keys{}, "a machine's SMBIOS UUID is not taken as a key: Talos derives the key of a disk encrypted with nodeID from it, so this hub never holds it; name the machine by hostname, address, mac or serial"
	}
	var k struct {
		Hostname string `json:"hostname"`
		Address  string `json:"address"`
		MAC      string `json:"mac"`
		Serial   string `json:"serial"`
	}
	dec = json.NewDecoder(bytes.NewReader(whole.Match))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&k); err != nil {
		return machinekeys.Keys{}, "a match names its machine by hostname, address, mac or serial, each a text"
	}
	return machinekeys.Check(machinekeys.Keys{Hostname: k.Hostname, Address: k.Address, MAC: k.MAC, Serial: k.Serial, Role: role})
}

// MatchOf is the keys of a kept match target; ok is false for any other
// target, or one that cannot be read.
func MatchOf(targetJSON string) (machinekeys.Keys, bool) {
	t, _, err := StoredTarget(targetJSON)
	if err != nil {
		return machinekeys.Keys{}, false
	}
	read, problem := ReadTarget(t)
	if problem != "" || read.Match == nil {
		return machinekeys.Keys{}, false
	}
	return *read.Match, true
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

// MatchView is keys as the API gives them; the role is not a key.
func MatchView(k machinekeys.Keys) server.IntentLayerMatch {
	m := server.IntentLayerMatch{}
	for _, f := range []struct {
		v  string
		to **string
	}{{k.Hostname, &m.Hostname}, {k.Address, &m.Address}, {k.MAC, &m.Mac}, {k.Serial, &m.Serial}} {
		if f.v != "" {
			v := f.v
			*f.to = &v
		}
	}
	return m
}

// ReadTarget checks the target a client sent. A target the contract
// refuses gets the detail of a 422, and nothing else.
func ReadTarget(t server.IntentLayerTarget) (LayerTarget, string) {
	kind, err := t.Discriminator()
	if err != nil {
		return LayerTarget{}, "a layer's target is an object with a kind: role, labels, machine or match"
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
	case string(server.IntentLayerTargetMatch):
		k, problem := matchKeys(t)
		if problem != "" {
			return LayerTarget{}, problem
		}
		out.Rank, out.Match = RankMachine, &k
		mt := server.IntentLayerMatchTarget{Kind: server.IntentLayerTargetMatch, Match: MatchView(k)}
		if k.Role != "" {
			r := server.MachineRole(k.Role)
			mt.Role = &r
		}
		kept = mt
	default:
		return LayerTarget{}, "a layer's target has the kind role, labels, machine or match"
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
