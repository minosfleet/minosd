package intentview

import (
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
)

// DescribedTarget is the intent's target of a rendered layer.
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
	return t, t.FromIntentLayerMatchTarget(server.IntentLayerMatchTarget{Kind: server.IntentLayerTargetMatch, Match: m})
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
