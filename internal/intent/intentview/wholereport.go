package intentview

import (
	"fmt"

	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
)

// A report of the whole form names only what does not match. The hub holds
// it to the configuration it renders for the machine from the texts it
// keeps, with the role and label layers the agent says reached the machine
// (the hub cannot see a machine's labels) and the layer for that machine
// (the hub's own to tell), and stores it whole: each path of that
// rendering, matches where the agent named nothing, then the extra paths.

// WholePart is a part of a set of the whole form: the text (ID "") or a
// layer, in the order they take effect. Machine is the machine id a layer
// for one machine reaches.
type WholePart struct {
	ID         string
	Text       string
	Machine    string
	ForMachine bool
}

// CheckWholeReport holds an agent's report of the whole form for one
// machine against the parts of the set, and returns it whole, in the order
// of the rendering. reached are the ids of the role and label layers the
// agent says reached the machine; namesExtra says that the cluster allows
// config imports, without which an extra path may not be named.
func CheckWholeReport(parts []WholePart, machineID string, reached []string, entries []server.IntentPathResult, namesExtra bool) ([]server.IntentPathResult, error) {
	layers, err := ReachedLayers(parts, machineID, reached)
	if err != nil {
		return nil, err
	}
	r, err := wholeimport.Render(layers)
	if err != nil {
		return nil, fmt.Errorf("%w: the parts that reach the machine cannot be rendered", ErrReport)
	}
	if len(r.Sources) > MaxPaths {
		return nil, fmt.Errorf("%w: the rendering has more paths than a report holds", ErrReport)
	}
	type source struct {
		layer string
		kept  bool
	}
	at := make(map[Path]source, len(r.Sources))
	for _, s := range r.Sources {
		at[s.Path] = source{layer: s.Layer, kept: s.Kept}
	}
	rendered := map[string]bool{}
	for _, id := range r.Documents {
		rendered[id] = true
	}
	got := map[Path]server.IntentPathResult{}
	var extra, documents []server.IntentPathResult
	for _, e := range entries {
		p := Path{Document: e.Document, Path: e.Path}
		if _, twice := got[p]; twice || e.Document == "" || e.Message != nil {
			return nil, fmt.Errorf("%w: a path reported twice, unnamed, or with a message", ErrReport)
		}
		got[p] = e
		if e.Path == "" {
			// The document on one side only: absent, one the rendering
			// holds; extra, one it does not, named only where config
			// imports are allowed. Under no layer: the document is the
			// rendering's, not a part's.
			switch {
			case e.LayerId != nil:
				return nil, fmt.Errorf("%w: a document named under a layer", ErrReport)
			case e.State == server.IntentAbsent && rendered[e.Document]:
			case e.State == server.IntentExtra && !rendered[e.Document] && namesExtra:
			default:
				return nil, fmt.Errorf("%w: a document named on the side it is not, or where the cluster does not allow config imports", ErrReport)
			}
			documents = append(documents, e)
			continue
		}
		s, ok := at[p]
		switch e.State {
		case server.IntentDiffers, server.IntentAbsent:
			if !ok || s.kept {
				return nil, fmt.Errorf("%w: a difference at a path the rendering does not set", ErrReport)
			}
			if deref(e.LayerId) != s.layer || (e.LayerId != nil && *e.LayerId == "") {
				return nil, fmt.Errorf("%w: a path named under a part whose value does not take effect", ErrReport)
			}
		case server.IntentExtra:
			if !namesExtra {
				return nil, fmt.Errorf("%w: an extra path named where the cluster does not allow config imports", ErrReport)
			}
			if ok || e.LayerId != nil {
				return nil, fmt.Errorf("%w: an extra path the rendering sets, or under a layer", ErrReport)
			}
			extra = append(extra, e)
		default:
			return nil, fmt.Errorf("%w: a state a report of the whole form does not hold", ErrReport)
		}
	}
	if len(r.Sources)+len(extra)+len(documents) > MaxPaths {
		return nil, fmt.Errorf("%w: more paths than a report holds", ErrReport)
	}
	out := make([]server.IntentPathResult, 0, len(r.Sources)+len(extra)+len(documents))
	out = append(out, documents...)
	for _, s := range r.Sources {
		e, ok := got[s.Path]
		if !ok {
			e = server.IntentPathResult{Document: s.Path.Document, Path: s.Path.Path, State: server.IntentMatches}
			if s.Layer != "" {
				e.LayerId = ptrTo(s.Layer)
			}
		}
		out = append(out, e)
	}
	return append(out, extra...), nil
}

// WholeSetSummaries is SetSummaries for a set of the whole form: each part's
// paths as a rendering of that part alone gives them (lists whole, `!kept`
// included, removals none), so that they are the paths a report of the
// whole form names, under the part whose value takes effect.
func WholeSetSummaries(text string, layers []SetLayer, notCompared func(i int) int) []server.IntentPathSummary {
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
		add(wholeSummaries(text, false), nil, notCompared(-1))
	}
	for i, l := range layers {
		id := l.ID
		add(wholeSummaries(l.Patches, true), &id, notCompared(i))
	}
	if out == nil {
		out = []server.IntentPathSummary{}
	}
	return out
}

// wholeSummaries are the summaries of one part of the whole form, or its
// refused parts as StoredSummaries gives them.
func wholeSummaries(text string, layer bool) []server.IntentPathSummary {
	check := core.CheckWholeDetailedWith
	if layer {
		check = core.CheckWholeLayerDetailedWith
	}
	if _, refused := check(text, redaction); refused != nil {
		out := make([]server.IntentPathSummary, 0, len(refused))
		for i, r := range refused {
			reason := server.IntentRefusalReason(r.Part.Reason)
			path := ""
			if r.Part.Path != nil {
				path = *r.Part.Path
			}
			out = append(out, server.IntentPathSummary{Position: int32(i + 1), Document: r.Document, Path: path, Refused: &reason})
		}
		return out
	}
	r, err := wholeimport.Render([]wholeimport.Layer{{Text: text}})
	if err != nil {
		reason := server.NotYaml
		return []server.IntentPathSummary{{Position: 1, Document: "v1alpha1", Refused: &reason}}
	}
	paths := make([]Path, 0, len(r.Sources))
	for _, s := range r.Sources {
		paths = append(paths, s.Path)
	}
	return Summaries(paths, 0)
}

// ServesWhole says whether this hub takes the text and every layer of an
// intent of the whole form, by the checks of that form.
func ServesWhole(text string, layers []string) bool {
	if text != "" {
		if _, refused := CheckWhole(text); refused != nil {
			return false
		}
	}
	for _, l := range layers {
		if _, refused := CheckWholeLayer(l); refused != nil {
			return false
		}
	}
	return true
}

// ReachedLayers are the parts of a set that reach a machine, in the order
// they take effect: the text, the role and label layers reached says
// reached it, and the layer for that machine. A layer said twice, a layer
// for one machine said, one the set does not hold, or no part at all is
// refused.
func ReachedLayers(parts []WholePart, machineID string, reached []string) ([]wholeimport.Layer, error) {
	layers, err := reachedParts(parts, machineID, reached)
	if err != nil {
		return nil, err
	}
	if len(layers) == 0 {
		return nil, fmt.Errorf("%w: no part of the intent reaches the machine", ErrReport)
	}
	return layers, nil
}

// reachedParts is ReachedLayers where no part may reach the machine.
func reachedParts(parts []WholePart, machineID string, reached []string) ([]wholeimport.Layer, error) {
	said := map[string]bool{}
	for _, id := range reached {
		if id == "" || said[id] {
			return nil, fmt.Errorf("%w: a layer said to reach the machine twice, or empty", ErrReport)
		}
		said[id] = true
	}
	var layers []wholeimport.Layer
	for _, p := range parts {
		switch {
		case p.ID == "":
			if p.Text != "" {
				layers = append(layers, wholeimport.Layer{Text: p.Text})
			}
		case p.ForMachine:
			if said[p.ID] {
				return nil, fmt.Errorf("%w: a layer for one machine said to reach it", ErrReport)
			}
			if p.Machine == machineID {
				layers = append(layers, wholeimport.Layer{Name: p.ID, Text: p.Text})
			}
		case said[p.ID]:
			delete(said, p.ID)
			layers = append(layers, wholeimport.Layer{Name: p.ID, Text: p.Text})
		}
	}
	if len(said) > 0 {
		return nil, fmt.Errorf("%w: it names a layer the intent does not hold", ErrReport)
	}
	return layers, nil
}

// WholePaths are the paths of each part of a set of the whole form rendered
// alone, `!kept` values included, as WholeSetSummaries reads them: the
// paths an apply log of the set may name. The rendering for a machine is of
// the parts that reach it, a narrower part replacing a value or a list
// whole, so its paths are among these. An error when a part does not
// render.
func WholePaths(parts []WholePart) ([]Path, error) {
	var out []Path
	for _, p := range parts {
		if p.Text == "" {
			continue
		}
		r, err := wholeimport.Render([]wholeimport.Layer{{Text: p.Text}})
		if err != nil {
			return nil, fmt.Errorf("%w: a part cannot be rendered", ErrReport)
		}
		for _, s := range r.Sources {
			out = append(out, s.Path)
		}
	}
	return out, nil
}
