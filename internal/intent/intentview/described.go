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

// RenderProblems are the machines of a description whose key the
// intent's own rule for a layer's target refuses (a serial that many
// machines carry, a MAC that is not one): judged before the save, so
// that a description the hub keeps always renders.
func RenderProblems(d *describe.Description) describe.Problems {
	rendered, ps := d.IntentLayers()
	if ps != nil {
		return ps
	}
	var out describe.Problems
	seen := map[describe.Match]bool{}
	for _, r := range rendered {
		if r.Role != "" || seen[r.Match] {
			continue
		}
		seen[r.Match] = true
		t, err := DescribedTarget(r)
		if err != nil {
			out = append(out, describe.Problem{Where: "spec.machines", What: fmt.Sprintf("a machine named by %s: not a key the hub matches", r.Match.Key)})
			continue
		}
		if _, bad := ReadTarget(t); bad != "" {
			for i, m := range d.Machines {
				if m.Match == r.Match {
					out = append(out, describe.Problem{Where: fmt.Sprintf("spec.machines[%d].match.%s", i, r.Match.Key), What: bad})
				}
			}
		}
	}
	return out
}
