package intentview

import (
	"cmp"
	"slices"
	"strconv"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/server"
)

// The import of a cluster's configuration as the intent's first version: a
// proposal made from what the hub already holds, the agent's last report of
// the cluster's settings, by machine. Only values the agent sent in clear
// are proposed; a value held only as a digest is listed as left out, never
// guessed. The hub and the in-memory server both answer with Proposal.

// ImportFacts are what a proposal is made from, kept with the cluster's
// settings: by setting, which machine has which value. Machines are named by
// their position in Machines.
type ImportFacts struct {
	// Machines are the ids of the machines whose settings the report
	// carried whole, sorted.
	Machines []string `json:"machines"`
	// NotRead are the ids of the machines whose settings the report says
	// were not read, or not all of them.
	NotRead []string `json:"notRead"`
	// MembersRead says that the agent read the cluster's member list
	// whole: no machine is missing from the report.
	MembersRead bool `json:"membersRead"`
	// TooMany says that the hub kept no more settings than its bound.
	TooMany  bool            `json:"tooMany,omitempty"`
	Settings []ImportSetting `json:"settings"`
}

// ImportSetting is one setting across the machines.
type ImportSetting struct {
	Document string `json:"document"`
	Path     string `json:"path"`
	// Names are the field names and map keys of the path; nil when a map
	// key on it is held only as a digest.
	Names  []string      `json:"names,omitempty"`
	Values []ImportValue `json:"values"`
}

// ImportValue is one value of a setting and the machines that have it.
type ImportValue struct {
	// Kind is what the value is by type, as the settings say.
	Kind string `json:"kind"`
	// Clear is the value in clear; nil for one held only as a digest, or
	// withheld.
	Clear *string `json:"clear,omitempty"`
	// Machines are positions in ImportFacts.Machines.
	Machines []int `json:"machines"`
}

// The documents a proposal writes, and the header of each.
var importDocuments = map[string]string{
	"v1alpha1":       "",
	"KubeNodeConfig": "apiVersion: v1alpha1\nkind: KubeNodeConfig\n",
}

// importDocumentOrder is the order of the documents in a text.
var importDocumentOrder = []string{"v1alpha1", "KubeNodeConfig"}

// importImages are the image fields among the settings the agent reports:
// upgrades own them. Only the field itself, never a map key of that name.
var importImages = map[string]bool{"v1alpha1 machine.kubelet.image": true}

// importLeftOutReason says why a setting is never proposed whatever its
// value, or "" when it may be.
func importLeftOutReason(document, path string) server.IntentImportLeftOutReason {
	if importImages[document+" "+path] {
		return server.IntentImportLeftOutReasonImage
	}
	return ""
}

// importLeaf is one value a part sets.
type importLeaf struct {
	document string
	names    []string
	kind     string
	value    string
}

// importPart gathers a part while it is made.
type importPart struct {
	target   *server.IntentLayerTarget
	machines int
	leaves   []importLeaf
}

// ImportProblem is why no proposal is made: the conflict and the detail
// of a 409.
type ImportProblem struct {
	Conflict server.IntentImportConflict
	Detail   string
}

// MaxImportLayers is the most layers an intent holds, and so a proposal.
const MaxImportLayers = 100

func importProblem(c server.IntentImportConflict, detail string) *ImportProblem {
	return &ImportProblem{Conflict: c, Detail: detail}
}

// Proposal makes the proposal for a cluster from its facts and its
// machines. A problem says why none is made. observedAt is when
// the report was received.
func Proposal(clusterID string, facts *ImportFacts, machines []server.Machine, observedAt time.Time) (server.IntentImportProposal, *ImportProblem) {
	switch {
	case facts == nil:
		return server.IntentImportProposal{}, importProblem(server.IntentImportConflictNotReported, "the agent has not reported the cluster's settings to this hub since it began keeping what an import needs; the import is made from that report")
	case len(facts.Machines) == 0 && len(facts.NotRead) > 0:
		return server.IntentImportProposal{}, importProblem(server.IntentImportConflictNoMachineRead, "the agent's last report could read the settings of none of the "+strconv.Itoa(len(facts.NotRead))+" machines: a Talos line without a list of settings, or a configuration that could not be read")
	case len(facts.Machines) == 0:
		return server.IntentImportProposal{}, importProblem(server.IntentImportConflictNoMachineRead, "the agent's last report holds no machine's settings: an agent older than the hub sends none")
	case len(facts.NotRead) > 0:
		return server.IntentImportProposal{}, importProblem(server.IntentImportConflictMachinesNotRead, "the agent's last report did not read the settings of "+strconv.Itoa(len(facts.NotRead))+" machine(s); the import needs every machine")
	case !facts.MembersRead:
		return server.IntentImportProposal{}, importProblem(server.IntentImportConflictMembersNotRead, "the agent's last report did not read the cluster's member list whole; the import needs every machine")
	case facts.TooMany:
		return server.IntentImportProposal{}, importProblem(server.IntentImportConflictTooMany, "the cluster has more settings than the hub keeps; the import needs all of them")
	}
	role := map[string]server.MachineRole{}
	for _, m := range machines {
		role[m.Id] = m.Role
	}
	if len(machines) != len(facts.Machines) {
		return server.IntentImportProposal{}, importProblem(server.IntentImportConflictMachinesChanged, "the machines of the cluster are not those of the agent's last report of its settings; the import waits for the next one")
	}
	roleOf := make([]server.MachineRole, len(facts.Machines))
	byRole := map[server.MachineRole]int{}
	for i, id := range facts.Machines {
		r, ok := role[id]
		if !ok {
			return server.IntentImportProposal{}, importProblem(server.IntentImportConflictMachinesChanged, "the machines of the cluster are not those of the agent's last report of its settings; the import waits for the next one")
		}
		roleOf[i] = r
		byRole[r]++
	}

	out := server.IntentImportProposal{
		ClusterId: clusterID, ObservedAt: observedAt, Machines: int32(len(facts.Machines)),
		ControlPlanes: int32(byRole[server.Controlplane]), Workers: int32(byRole[server.Worker]),
		Parts: []server.IntentImportPart{}, RefusedParts: []server.IntentImportRefusedPart{}, LeftOut: []server.IntentImportLeftOut{},
	}
	base := &importPart{machines: len(facts.Machines)}
	roles := map[server.MachineRole]*importPart{}
	for _, r := range []server.MachineRole{server.Controlplane, server.Worker} {
		if byRole[r] == 0 {
			continue
		}
		var t server.IntentLayerTarget
		if t.FromIntentLayerRoleTarget(server.IntentLayerRoleTarget{Kind: server.IntentLayerTargetRole, Role: r}) != nil {
			continue
		}
		roles[r] = &importPart{target: &t, machines: byRole[r]}
	}
	single := make([]*importPart, len(facts.Machines))

	settings := slices.Clone(facts.Settings)
	slices.SortFunc(settings, func(a, b ImportSetting) int {
		return cmp.Or(cmp.Compare(a.Document, b.Document), cmp.Compare(a.Path, b.Path))
	})
	for _, s := range settings {
		// Who has which value in clear, and who has one the hub cannot
		// read.
		clear := make([]*ImportValue, len(facts.Machines))
		opaque := 0
		for vi := range s.Values {
			v := &s.Values[vi]
			for _, m := range v.Machines {
				if m < 0 || m >= len(clear) {
					continue
				}
				if v.Clear == nil {
					opaque++
					continue
				}
				clear[m] = v
			}
		}
		set := opaque
		for _, v := range clear {
			if v != nil {
				set++
			}
		}
		if set == 0 {
			continue
		}
		_, known := importDocuments[s.Document]
		reason := importLeftOutReason(s.Document, s.Path)
		switch {
		case !known || s.Names == nil:
			out.LeftOut = append(out.LeftOut, server.IntentImportLeftOut{Document: s.Document, Path: s.Path, Reason: server.IntentImportLeftOutReasonDigest, Machines: int32(set)})
			continue
		case reason != "":
			out.LeftOut = append(out.LeftOut, server.IntentImportLeftOut{Document: s.Document, Path: s.Path, Reason: reason, Machines: int32(set)})
			continue
		case opaque > 0:
			out.LeftOut = append(out.LeftOut, server.IntentImportLeftOut{Document: s.Document, Path: s.Path, Reason: server.IntentImportLeftOutReasonDigest, Machines: int32(opaque)})
		}
		leaf := func(v *ImportValue) importLeaf {
			return importLeaf{document: s.Document, names: s.Names, kind: v.Kind, value: *v.Clear}
		}
		// Equal on every machine: the text.
		if v, ok := sameOn(clear, func(int) bool { return true }); ok {
			base.leaves = append(base.leaves, leaf(v))
			continue
		}
		// Equal on every machine of a role: that role's layer; the rest,
		// each machine's own.
		for r, p := range roles {
			if v, ok := sameOn(clear, func(i int) bool { return roleOf[i] == r }); ok {
				p.leaves = append(p.leaves, leaf(v))
				for i := range clear {
					if roleOf[i] == r {
						clear[i] = nil
					}
				}
			}
		}
		for i, v := range clear {
			if v == nil {
				continue
			}
			if single[i] == nil {
				var t server.IntentLayerTarget
				if t.FromIntentLayerMachineTarget(server.IntentLayerMachineTarget{Kind: server.IntentLayerTargetMachine, MachineId: facts.Machines[i]}) != nil {
					continue
				}
				single[i] = &importPart{target: &t, machines: 1}
			}
			single[i].leaves = append(single[i].leaves, leaf(v))
		}
	}

	parts := []*importPart{base}
	for _, r := range []server.MachineRole{server.Controlplane, server.Worker} {
		if p := roles[r]; p != nil {
			parts = append(parts, p)
		}
	}
	// Machines are in the order of their ids.
	parts = append(parts, single...)
	// An intent holds at most MaxImportLayers layers: a layer past the
	// bound, proposed or refused, is not made, and is counted.
	layers := 0
	for _, p := range parts {
		if p == nil || len(p.leaves) == 0 {
			continue
		}
		if p.target != nil {
			if layers == MaxImportLayers {
				out.LayersNotProposed++
				continue
			}
			layers++
		}
		text, ok := importText(p.leaves)
		if !ok {
			out.RefusedParts = append(out.RefusedParts, server.IntentImportRefusedPart{Target: p.target, Reason: server.IntentImportPartNotWritten, Refused: []server.IntentRefusedPart{}})
			continue
		}
		paths, refused := Check(text)
		if refused != nil {
			out.RefusedParts = append(out.RefusedParts, server.IntentImportRefusedPart{Target: p.target, Reason: server.IntentImportPartRefused, Refused: refused})
			continue
		}
		out.Parts = append(out.Parts, server.IntentImportPart{Target: p.target, Patches: text, Paths: int32(len(paths)), Machines: int32(p.machines)})
	}
	slices.SortStableFunc(out.LeftOut, func(a, b server.IntentImportLeftOut) int {
		return cmp.Or(cmp.Compare(a.Document, b.Document), cmp.Compare(a.Path, b.Path))
	})
	if len(out.LeftOut) > maxImportLeftOut {
		out.LeftOut = out.LeftOut[:maxImportLeftOut]
	}
	return out, nil
}

// maxImportLeftOut is the contract's bound on the fields left out.
const maxImportLeftOut = 4096

// maxUnreadDocuments is the contract's bound on the kinds not read.
const maxUnreadDocuments = 256

// WithUnreadDocuments adds to a proposal the kinds of documents the
// machines hold that the import does not read, with how many of the
// proposal's machines hold each: documents are the kinds of each machine's
// configuration by machine id, as the hub keeps them (RewriteFacts), nil
// when it keeps none. A machine of the proposal with no kinds kept is not
// counted as read: its configuration was not read whole. Kinds only, never
// a name or a value.
func WithUnreadDocuments(p *server.IntentImportProposal, machines []string, documents map[string][]string) {
	if documents == nil {
		return
	}
	read := 0
	by := map[string]int32{}
	for _, id := range machines {
		kinds, ok := documents[id]
		if !ok {
			continue
		}
		read++
		for _, k := range kinds {
			if _, imported := importDocuments[k]; !imported && k != "" && len(k) <= 128 {
				by[k]++
			}
		}
	}
	out := make([]server.IntentImportUnreadDocument, 0, len(by))
	for k, n := range by {
		out = append(out, server.IntentImportUnreadDocument{Kind: k, Machines: n})
	}
	slices.SortFunc(out, func(a, b server.IntentImportUnreadDocument) int { return cmp.Compare(a.Kind, b.Kind) })
	if len(out) > maxUnreadDocuments {
		out = out[:maxUnreadDocuments]
	}
	p.UnreadDocuments = &out
	p.DocumentsRead = new(int32(read))
}

// sameOn returns the value every machine in the set has in clear, when
// they all have one and it is the same, with the same kind.
func sameOn(clear []*ImportValue, in func(int) bool) (*ImportValue, bool) {
	var first *ImportValue
	seen := false
	for i, v := range clear {
		if !in(i) {
			continue
		}
		seen = true
		if v == nil {
			return nil, false
		}
		if first == nil {
			first = v
			continue
		}
		if v.Kind != first.Kind || *v.Clear != *first.Clear {
			return nil, false
		}
	}
	return first, seen && first != nil
}

// importText writes the leaves of a part as an intent's text: one document
// of each kind, the machine configuration first, the fields in the order of
// their names. ok is false when a value cannot be written.
func importText(leaves []importLeaf) (string, bool) {
	byDoc := map[string][]importLeaf{}
	for _, l := range leaves {
		byDoc[l.document] = append(byDoc[l.document], l)
	}
	var docs []string
	for _, d := range importDocumentOrder {
		ls := byDoc[d]
		if len(ls) == 0 {
			continue
		}
		slices.SortFunc(ls, func(a, b importLeaf) int { return slices.Compare(a.names, b.names) })
		root := &yaml.Node{Kind: yaml.MappingNode}
		for _, l := range ls {
			at := root
			for i, name := range l.names {
				var next *yaml.Node
				for j := 0; j+1 < len(at.Content); j += 2 {
					if at.Content[j].Value == name {
						next = at.Content[j+1]
						break
					}
				}
				last := i == len(l.names)-1
				if next == nil {
					next = &yaml.Node{Kind: yaml.MappingNode}
					if last {
						next = importScalar(l.kind, l.value)
					}
					at.Content = append(at.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: name}, next)
				} else if last || next.Kind != yaml.MappingNode {
					// A path that is both a value and a map: no text holds
					// both.
					return "", false
				}
				at = next
			}
		}
		var b strings.Builder
		enc := yaml.NewEncoder(&b)
		enc.SetIndent(2)
		if err := enc.Encode(root); err != nil {
			return "", false
		}
		if err := enc.Close(); err != nil {
			return "", false
		}
		docs = append(docs, importDocuments[d]+b.String())
	}
	if len(docs) == 0 {
		return "", false
	}
	return strings.Join(docs, "---\n"), true
}

// importScalar is a value in clear as YAML: a boolean and a number as
// themselves, anything else as a string.
func importScalar(kind, value string) *yaml.Node {
	switch kind {
	case "bool":
		if value == "true" || value == "false" {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: value}
		}
	case "number":
		if _, err := strconv.ParseInt(value, 10, 64); err == nil {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: value}
		}
		if _, err := strconv.ParseFloat(value, 64); err == nil {
			return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!float", Value: value}
		}
	}
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value}
}
