package intentview

import (
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
)

// DescribedTarget is the intent's target of a rendered layer; a match
// target carries the role the description gives the machine.
func DescribedTarget(l describe.IntentLayer) (server.IntentLayerTarget, error) {
	var t server.IntentLayerTarget
	if l.Role != "" {
		return t, t.FromIntentLayerRoleTarget(server.IntentLayerRoleTarget{Kind: server.IntentLayerTargetRole, Role: server.MachineRole(l.Role)})
	}
	var m server.IntentLayerMatch
	v := l.Match.Value
	switch l.Match.Key {
	case "hostname":
		m.Hostname = &v
	case "address":
		m.Address = &v
	case "mac":
		m.Mac = &v
	case "serial":
		m.Serial = &v
	default:
		// The upload's check refuses every other key, the UUID included.
		return t, fmt.Errorf("intentview: a description names a machine by %q", l.Match.Key)
	}
	mt := server.IntentLayerMatchTarget{Kind: server.IntentLayerTargetMatch, Match: m}
	if l.MachineRole != "" {
		r := server.MachineRole(l.MachineRole)
		mt.Role = &r
	}
	return t, t.FromIntentLayerMatchTarget(mt)
}

// RenderProblems are what keeps a description from rendering into an
// intent: what IntentLayers refuses, a machine whose key the intent's own
// rule for a layer's target refuses (a serial that many machines carry, a
// MAC that is not one), and two machines whose keys are one key once read
// as the agent compares them (a MAC in either case or separator): their
// layers would reach the same machine. Judged before the save, so that a
// description the hub keeps always renders.
func RenderProblems(d *describe.Description) describe.Problems {
	if _, ps := d.IntentLayers(); ps != nil {
		return ps
	}
	var out describe.Problems
	first := map[string]int{}
	for i, m := range d.Machines {
		where := fmt.Sprintf("spec.machines[%d].match.%s", i, m.Match.Key)
		t, err := DescribedTarget(describe.IntentLayer{Match: m.Match})
		if err != nil {
			out = append(out, describe.Problem{Where: where, What: "not a key the hub matches"})
			continue
		}
		read, bad := ReadTarget(t)
		if bad != "" {
			out = append(out, describe.Problem{Where: where, What: bad})
			continue
		}
		if j, ok := first[read.JSON]; ok {
			out = append(out, describe.Problem{Where: where, What: fmt.Sprintf("names the machine spec.machines[%d] names, as the agent reads keys", j)})
			continue
		}
		first[read.JSON] = i
	}
	return out
}

// DescriptionParts are a description's machines and layers as a read of it
// lists them, in the file's order.
func DescriptionParts(d *describe.Description) ([]server.DescriptionMachine, []server.DescriptionLayer) {
	machines := make([]server.DescriptionMachine, 0, len(d.Machines))
	for _, m := range d.Machines {
		role := server.Worker
		if m.Role == describe.RoleControlPlane {
			role = server.Controlplane
		}
		machines = append(machines, server.DescriptionMachine{Name: m.Name, MatchedBy: m.Match.Key, Value: m.Match.Value, Role: role, Groups: append([]string{}, m.Groups...)})
	}
	layers := make([]server.DescriptionLayer, 0, len(d.Layers))
	for _, l := range d.Layers {
		v := server.DescriptionLayer{File: l.File, Replace: append([]string{}, l.Replace...)}
		switch {
		case l.To.All:
			v.To = server.DescriptionLayerTargetAll
		case l.To.Role != "":
			v.To, v.Name = server.DescriptionLayerTargetRole, &l.To.Role
		case l.To.Group != "":
			v.To, v.Name = server.DescriptionLayerTargetGroup, &l.To.Group
		default:
			v.To, v.Name = server.DescriptionLayerTargetMachine, &l.To.Machine
		}
		layers = append(layers, v)
	}
	return machines, layers
}
