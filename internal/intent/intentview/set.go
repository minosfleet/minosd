package intentview

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"slices"
	"sort"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
)

// An intent as a set: its own text, which reaches every machine, and its
// targeted layers in the order they take effect. A report and an apply
// request name one whole set by the intent's version and the set's digest.

// SetLayer is a kept layer as the set reads it.
type SetLayer struct {
	ID string
	// Target is the kept target, as JSON (LayerTarget.JSON).
	Target   string
	Rank     int
	Position int64
	Patches  string
	// Removals are the fields the layer removes (the revert of an apply).
	Removals []core.Removal
	// Keyed says that the layer names its machine by keys, held to
	// Machine: the machine the agent matched it to, "" for none. A reach
	// reads such a layer as one for that machine alone, or for none. Only
	// the hub's renderings of the settings form set it; a keyed layer
	// without it is read as a labels layer, decided in the cluster.
	Keyed   bool
	Machine string
}

// OrderLayers sorts layers in the order they take effect: by rank, then
// position, then id.
func OrderLayers(ls []SetLayer) {
	sort.SliceStable(ls, func(i, j int) bool {
		a, b := ls[i], ls[j]
		if a.Rank != b.Rank {
			return a.Rank < b.Rank
		}
		if a.Position != b.Position {
			return a.Position < b.Position
		}
		return a.ID < b.ID
	})
}

// SetDigest is the digest that names a set: the text's own digest when
// there is no layer, so that a set without layers is named as before, and
// otherwise "sha256:" and the SHA-256 of the text and of each layer's id,
// target and text, in their order. layers must be ordered (OrderLayers).
// It is never shown as the intent's digest: it hashes the layers too.
//
// A set with removals anywhere (the revert of an apply) is named in a form
// of its own that hashes them too, so that a set without any is named as
// before. So is a set with members (an intent saved
// from a description): it hashes them too, in their order, so that a set
// whose described machines change is another set.
func SetDigest(text string, removals []core.Removal, layers []SetLayer, members []SetMember) string {
	if len(members) > 0 {
		return digestOf(setWithMembers(text, removals, layers, members))
	}
	has := len(removals) > 0
	for _, l := range layers {
		has = has || len(l.Removals) > 0
	}
	if len(layers) == 0 && !has {
		return Digest(text)
	}
	if has {
		return digestOf(setWithRemovals(text, removals, layers))
	}
	type part struct {
		ID      string `json:"id"`
		Target  string `json:"target"`
		Patches string `json:"patches"`
	}
	whole := struct {
		Form    string `json:"form"`
		Patches string `json:"patches"`
		Layers  []part `json:"layers"`
	}{Form: "minosd-intent-set-1", Patches: text}
	for _, l := range layers {
		whole.Layers = append(whole.Layers, part{ID: l.ID, Target: l.Target, Patches: l.Patches})
	}
	return digestOf(whole)
}

func setWithRemovals(text string, removals []core.Removal, layers []SetLayer) any {
	type part struct {
		ID       string         `json:"id"`
		Target   string         `json:"target"`
		Patches  string         `json:"patches"`
		Removals []core.Removal `json:"removals"`
	}
	whole := struct {
		Form     string         `json:"form"`
		Patches  string         `json:"patches"`
		Removals []core.Removal `json:"removals"`
		Layers   []part         `json:"layers"`
	}{Form: "minosd-intent-set-2", Patches: text, Removals: removals, Layers: []part{}}
	for _, l := range layers {
		whole.Layers = append(whole.Layers, part{ID: l.ID, Target: l.Target, Patches: l.Patches, Removals: l.Removals})
	}
	return whole
}

// SetMember is a member of a set: a machine the intent is of, named by
// keys (Target, a kept match target as JSON), with no text.
type SetMember struct {
	ID     string `json:"id"`
	Target string `json:"target"`
}

func setWithMembers(text string, removals []core.Removal, layers []SetLayer, members []SetMember) any {
	type part struct {
		ID       string         `json:"id"`
		Target   string         `json:"target"`
		Patches  string         `json:"patches"`
		Removals []core.Removal `json:"removals"`
	}
	whole := struct {
		Form     string         `json:"form"`
		Patches  string         `json:"patches"`
		Removals []core.Removal `json:"removals"`
		Layers   []part         `json:"layers"`
		Members  []SetMember    `json:"members"`
	}{Form: "minosd-intent-set-3", Patches: text, Removals: removals, Layers: []part{}, Members: members}
	if whole.Removals == nil {
		whole.Removals = []core.Removal{}
	}
	for _, l := range layers {
		rs := l.Removals
		if rs == nil {
			rs = []core.Removal{}
		}
		whole.Layers = append(whole.Layers, part{ID: l.ID, Target: l.Target, Patches: l.Patches, Removals: rs})
	}
	return whole
}

func digestOf(whole any) string {
	b, err := json.Marshal(whole)
	if err != nil {
		// Strings only: Marshal does not fail on them.
		panic(err)
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// SetReach says which machines each source of a set is known to reach,
// for the counts of machines not compared: the text every machine, a role
// layer the machines of its role, a machine layer its machine when it is
// in the cluster, a labels layer every machine (the labels of a machine's
// node decide, in the cluster, so none is ruled out). machines are the
// cluster's machines.
type SetReach struct {
	layers   map[string]setReachLayer
	machines []server.Machine
}

type setReachLayer struct {
	role    server.MachineRole
	machine string
	labels  bool
	// keyed: a layer held to machine by its keys, or to none.
	keyed bool
}

// NewSetReach reads the kept targets of a set's layers; a target that
// cannot be read reaches every machine, as a labels layer does.
func NewSetReach(layers []SetLayer, machines []server.Machine) SetReach {
	r := SetReach{layers: map[string]setReachLayer{}, machines: machines}
	for _, l := range layers {
		if l.Keyed {
			r.layers[l.ID] = setReachLayer{machine: l.Machine, keyed: true}
			continue
		}
		t, _, err := StoredTarget(l.Target)
		if err != nil {
			r.layers[l.ID] = setReachLayer{labels: true}
			continue
		}
		kind, _ := t.Discriminator()
		switch kind {
		case string(server.IntentLayerTargetRole):
			rt, _ := t.AsIntentLayerRoleTarget()
			r.layers[l.ID] = setReachLayer{role: rt.Role}
		case string(server.IntentLayerTargetMachine):
			mt, _ := t.AsIntentLayerMachineTarget()
			r.layers[l.ID] = setReachLayer{machine: mt.MachineId}
		default:
			r.layers[l.ID] = setReachLayer{labels: true}
		}
	}
	return r
}

// Reaches says whether the source (layer id, "" for the text) may reach
// the machine.
func (r SetReach) Reaches(layerID string, m server.Machine) bool {
	l, ok := r.layers[layerID]
	switch {
	case layerID == "" || !ok || l.labels:
		return true
	case l.keyed:
		return l.machine != "" && l.machine == m.Id
	case l.machine != "":
		return l.machine == m.Id
	default:
		return l.role == m.Role
	}
}

// ByLabels says whether a layer is targeted by node labels (or by a
// target the hub cannot read): whether it reaches a machine is decided in
// the cluster.
func (r SetReach) ByLabels(layerID string) bool {
	l, ok := r.layers[layerID]
	return layerID != "" && (!ok || l.labels)
}

// Count is how many of the cluster's machines the source may reach.
func (r SetReach) Count(layerID string) int {
	n := 0
	for _, m := range r.machines {
		if r.Reaches(layerID, m) {
			n++
		}
	}
	return n
}

// ReachesID is Reaches for a machine named by its id; a machine not in
// the cluster is reached by nothing.
func (r SetReach) ReachesID(layerID, machineID string) bool {
	for _, m := range r.machines {
		if m.Id == machineID {
			return r.Reaches(layerID, m)
		}
	}
	return false
}

type sourcedPath struct {
	layer string
	Path
}

// CountSet moves each machine whose report is current from not compared
// into the count of its state, path by path, under the layer the report
// names the path in. A report names only what does not match: a path a
// current report does not name matches on that machine, where the part
// reaches it (counts). Nothing is counted when any part is refused.
func CountSet(sums []server.IntentPathSummary, reports []server.IntentReport, counts func(i int, machineID string) bool) {
	at := map[sourcedPath]int{}
	for i, s := range sums {
		if s.Refused != nil {
			return
		}
		at[sourcedPath{layer: deref(s.LayerId), Path: Path{Document: s.Document, Path: s.Path}}] = i
	}
	for _, r := range reports {
		if r.Comparison != server.Current {
			continue
		}
		named := make([]bool, len(sums))
		// Settings that cannot be given to the machine match nowhere.
		given := !slices.ContainsFunc(r.Paths, func(e server.IntentPathResult) bool { return e.State == server.IntentInvalid })
		for _, e := range r.Paths {
			i, ok := at[sourcedPath{layer: deref(e.LayerId), Path: Path{Document: e.Document, Path: e.Path}}]
			if !ok || sums[i].NotCompared == 0 {
				continue
			}
			switch e.State {
			case server.IntentMatches:
				sums[i].Matches++
			case server.IntentDiffers:
				sums[i].Differs++
			case server.IntentAbsent:
				sums[i].Absent++
			case server.IntentInvalid:
				sums[i].Invalid++
			default:
				continue
			}
			named[i] = true
			sums[i].NotCompared--
		}
		for i := range sums {
			if !named[i] && given && sums[i].NotCompared > 0 && (counts == nil || counts(i, r.MachineId)) {
				sums[i].NotCompared--
				sums[i].Matches++
			}
		}
	}
}

func deref[T any](p *T) (v T) {
	if p != nil {
		v = *p
	}
	return v
}

// RemovalViews are removals as the API reads them.
func RemovalViews(rs []core.Removal) *[]server.IntentRemoval {
	if len(rs) == 0 {
		return nil
	}
	out := make([]server.IntentRemoval, 0, len(rs))
	for _, r := range rs {
		p := r.RemovalPath()
		out = append(out, server.IntentRemoval{Document: p.Document, Path: p.Path})
	}
	return &out
}

// RoleReached are the ids of the role layers that reach a machine, as an
// agent names them in a report beside the label layers
// it finds; for a caller that stands in for the agent.
func RoleReached(layers []SetLayer, machines []server.Machine, m server.Machine) []string {
	r := NewSetReach(layers, machines)
	out := []string{}
	for _, l := range layers {
		if rl := r.layers[l.ID]; !rl.labels && rl.machine == "" && r.Reaches(l.ID, m) {
			out = append(out, l.ID)
		}
	}
	return out
}
