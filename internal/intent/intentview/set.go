package intentview

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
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
// before. So is a set with members (an intent of the settings form saved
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

// Source is a part of a set a report is held to: the text (ID "") or a
// layer, with the paths of its text. Machine is the machine id a layer for
// one machine reaches; empty for every other source.
type Source struct {
	ID      string
	Paths   []Path
	Machine string
	// ForMachine says that the source is a layer for one machine.
	ForMachine bool
}

type sourcedPath struct {
	layer string
	Path
}

// CheckSetReport holds an agent's entries for one machine (machineID)
// against the sources of a set, in their order: the text first (when it
// has paths), then the layers as they take effect. The agent names, for
// each path, the source whose value the machine is held to: of the sources
// that reach the machine and name the path, the last.
//
// The hub cannot tell which role or label layers reach a machine; it holds
// the report to what it can tell. The text reaches every machine, and a
// layer for one machine reaches that machine and no other. Every other
// layer reaches the machine when the report names it. Of the sources that
// reach the machine, every path must be named once, under the last of them
// that names it, and nothing else. A message is held as CheckReportPaths
// holds it. It returns the entries in the order of the sources.
func CheckSetReport(sources []Source, machineID, tag string, entries []server.IntentPathResult) ([]server.IntentPathResult, error) {
	index := map[string]int{}
	for i, s := range sources {
		if _, twice := index[s.ID]; twice {
			return nil, fmt.Errorf("%w: a source is named twice", ErrReport)
		}
		index[s.ID] = i
	}
	reach := make([]bool, len(sources))
	for i, s := range sources {
		if s.ID == "" || (s.ForMachine && s.Machine == machineID) {
			reach[i] = true
		}
	}
	got := make(map[Path]server.IntentPathResult, len(entries))
	for _, e := range entries {
		id := ""
		if e.LayerId != nil {
			id = *e.LayerId
			if id == "" {
				return nil, fmt.Errorf("%w: an empty layer", ErrReport)
			}
		}
		i, ok := index[id]
		if !ok {
			return nil, fmt.Errorf("%w: it names a layer the intent does not hold", ErrReport)
		}
		if sources[i].ForMachine && sources[i].Machine != machineID {
			return nil, fmt.Errorf("%w: it names a layer for another machine", ErrReport)
		}
		reach[i] = true
		p := Path{Document: e.Document, Path: e.Path}
		if _, twice := got[p]; twice {
			return nil, fmt.Errorf("%w: a path is reported twice", ErrReport)
		}
		got[p] = e
	}
	// What the report must hold: each path of a source that reaches the
	// machine, under the last such source that names it.
	last := map[Path]int{}
	var order []sourcedPath
	for i, s := range sources {
		if !reach[i] {
			continue
		}
		for _, p := range s.Paths {
			if _, seen := last[p]; !seen {
				order = append(order, sourcedPath{Path: p})
			}
			last[p] = i
		}
	}
	if len(order) != len(entries) {
		return nil, fmt.Errorf("%w: it does not hold one entry for each path that reaches the machine", ErrReport)
	}
	type keyed struct {
		at int
		e  server.IntentPathResult
	}
	out := make([]keyed, 0, len(order))
	for n, sp := range order {
		e, ok := got[sp.Path]
		if !ok {
			return nil, fmt.Errorf("%w: it leaves out a path that reaches the machine", ErrReport)
		}
		want := sources[last[sp.Path]].ID
		named := ""
		if e.LayerId != nil {
			named = *e.LayerId
		}
		if named != want {
			return nil, fmt.Errorf("%w: a path is named under a layer whose value does not take effect", ErrReport)
		}
		if _, err := CheckReportPaths([]Path{sp.Path}, tag, []server.IntentPathResult{e}); err != nil {
			return nil, err
		}
		// Ordered by the source it is named under, then by its place.
		out = append(out, keyed{at: last[sp.Path]*(MaxPaths+1) + n, e: e})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].at < out[j].at })
	res := make([]server.IntentPathResult, len(out))
	for i, k := range out {
		res[i] = k.e
	}
	return res, nil
}

// SetSummaries are the summaries of a set: the text's paths, then each
// layer's, numbered on, with the layer named. A part this hub refuses is
// shown as its refused parts (StoredSummaries). notCompared gives each
// source's starting count of machines not compared: every machine for the
// text and for a role or label layer, the one machine of a machine layer
// when it is in the cluster.
func SetSummaries(text string, removals []core.Removal, layers []SetLayer, notCompared func(i int) int) []server.IntentPathSummary {
	var out []server.IntentPathSummary
	add := func(sums []server.IntentPathSummary, layer *string, n int) {
		for _, s := range sums {
			s.Position = int32(len(out) + 1)
			s.LayerId = layer
			s.NotCompared = int32(n)
			out = append(out, s)
		}
	}
	if text != "" {
		add(StoredSummaries(text, 0), nil, notCompared(-1))
	}
	add(RemovalSummaries(removals), nil, notCompared(-1))
	for i, l := range layers {
		id := l.ID
		if l.Patches != "" {
			add(StoredSummaries(l.Patches, 0), &id, notCompared(i))
		}
		add(RemovalSummaries(l.Removals), &id, notCompared(i))
	}
	if out == nil {
		out = []server.IntentPathSummary{}
	}
	return out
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

// CountSet is Count for the summaries of a set: a machine whose report is
// current is counted in the state of each path it names, under the layer
// it names it; for every other summary (a path that does not reach it, or
// whose value is another layer's) it is no longer counted as not compared.
// Nothing is counted when any part is refused.
func CountSet(sums []server.IntentPathSummary, reports []server.IntentReport, counts func(i int, machineID string) bool) {
	countSet(sums, reports, counts, false)
}

// CountSettingsSet is CountSet for a set of the settings form, whose
// reports name only what does not match: a path a current report does not
// name matches on that machine, where the part reaches it.
func CountSettingsSet(sums []server.IntentPathSummary, reports []server.IntentReport, counts func(i int, machineID string) bool) {
	countSet(sums, reports, counts, true)
}

func countSet(sums []server.IntentPathSummary, reports []server.IntentReport, counts func(i int, machineID string) bool, unnamedMatch bool) {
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
		given := !unnamedMatch || !slices.ContainsFunc(r.Paths, func(e server.IntentPathResult) bool { return e.State == server.IntentInvalid })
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
				if unnamedMatch {
					sums[i].Matches++
				}
			}
		}
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// SetPaths reads a stored text's paths for a report's check; a text this
// hub refuses gives an error, and nothing is held against it.
func SetPaths(text string) ([]Path, error) {
	if text == "" {
		return nil, nil
	}
	paths, refused := checkDetailed(text)
	if refused != nil {
		return nil, fmt.Errorf("%w: the intent is refused by this hub, so nothing is compared against it", ErrReport)
	}
	return paths, nil
}

// RemovalSummaries are the summaries of a part's removals, after its
// text's: each is a path the machines are compared on.
func RemovalSummaries(rs []core.Removal) []server.IntentPathSummary {
	paths := make([]Path, 0, len(rs))
	for _, r := range rs {
		paths = append(paths, r.RemovalPath())
	}
	return Summaries(paths, 0)
}

// RemovalPaths are the paths of a part's removals.
func RemovalPaths(rs []core.Removal) []Path {
	out := make([]Path, 0, len(rs))
	for _, r := range rs {
		out = append(out, r.RemovalPath())
	}
	return out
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
// agent names them in a report of the whole form beside the label layers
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
