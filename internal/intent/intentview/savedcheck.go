package intentview

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/validate"
)

// Config is the configuration a validated text is one part of.
type Config struct {
	// Contract is the line whose defaults it stands over, "" when the
	// cluster has none yet.
	Contract string
	// Kept says that Text and Layers are what the cluster keeps, in the
	// order they take effect, each layer that names its machine by keys
	// held to the machine it is matched to.
	Kept   bool
	Text   string
	Layers []SetLayer
	// Alone says that the texts of the other parts are not for the caller, who
	// may not read them, or are ones this hub refuses and shows nobody. Talos's
	// messages quote values, so its text is judged on its own.
	Alone bool
}

// noSuchLayer is the detail of a 422.
const noSuchLayer = "layerId names no layer of the cluster's configuration"

// newLayer names, among the parts, a layer that is not kept yet. It sorts
// before every id.
const newLayer = "\x00new"

// with is the configuration once the request's text is saved: the text in
// the place of the part it is for, or a new layer at position 0, as a save
// makes it that names none. part names it among the parts. bad is the detail of a 422 when the
// request names a layer the configuration does not have.
func (c Config) with(req server.IntentValidationRequest) (after Config, part, bad string) {
	after = c
	after.Layers = slices.Clone(c.Layers)
	if req.LayerId != nil {
		i := slices.IndexFunc(after.Layers, func(l SetLayer) bool { return l.ID == *req.LayerId })
		if i < 0 {
			return c, "", noSuchLayer
		}
		l := &after.Layers[i]
		l.Patches = req.Patches
		if req.Target != nil {
			t, bad := ReadTarget(*req.Target)
			if bad != "" {
				return c, "", bad
			}
			if t.JSON != l.Target {
				l.Target, l.Rank, l.Keyed, l.Machine = t.JSON, t.Rank, t.Match != nil, ""
			}
		}
		OrderLayers(after.Layers)
		return after, *req.LayerId, ""
	}
	if req.Target == nil {
		after.Text = req.Patches
		return after, "", ""
	}
	t, bad := ReadTarget(*req.Target)
	if bad != "" {
		return c, "", bad
	}
	l := SetLayer{ID: newLayer, Target: t.JSON, Rank: t.Rank, Patches: req.Patches, Keyed: t.Match != nil}
	after.Layers = append(after.Layers, l)
	OrderLayers(after.Layers)
	return after, newLayer, ""
}

// behindTied is parts with a new layer behind the others of its rank and
// position instead of before them: the id a save gives decides between them,
// and nobody knows it yet. nil when no such layer is among the parts.
func (c Config) behindTied(parts []settingsmerge.Part) []settingsmerge.Part {
	i := slices.IndexFunc(c.Layers, func(l SetLayer) bool { return l.ID == newLayer })
	at := slices.IndexFunc(parts, func(p settingsmerge.Part) bool { return p.Layer == newLayer })
	if i < 0 || at < 0 {
		return nil
	}
	last := at
	for j := at + 1; j < len(parts); j++ {
		if slices.ContainsFunc(c.Layers, func(l SetLayer) bool {
			return l.ID == parts[j].Layer && l.Rank == c.Layers[i].Rank && l.Position == c.Layers[i].Position
		}) {
			last = j
		}
	}
	if last == at {
		return nil
	}
	out := slices.Delete(slices.Clone(parts), at, at+1)
	return slices.Insert(out, last, parts[at])
}

// whole says whether the hub knows which parts reach which machine: a layer
// for node labels reaches those only the agent knows.
func (c Config) whole(machines []server.Machine) bool {
	reach := NewSetReach(c.Layers, machines)
	return !slices.ContainsFunc(c.Layers, func(l SetLayer) bool { return reach.ByLabels(l.ID) })
}

// partsOn are the parts that reach a machine, broader first.
func (c Config) partsOn(reach SetReach, m server.Machine) []settingsmerge.Part {
	out := []settingsmerge.Part{{Text: c.Text}}
	for _, l := range c.Layers {
		if reach.Reaches(l.ID, m) {
			out = append(out, settingsmerge.Part{Layer: l.ID, Text: l.Patches})
		}
	}
	return out
}

// checkSaved validates what machines get once a text is saved, as their
// agents build it: every part that reaches a machine, over the defaults of
// the contract. changed are the machines the text's part reaches, and those
// it leaves. It says what is wrong with the text, and what the save brings
// elsewhere: a problem that was there before it, and is not the text's too,
// is another part's. Machines with the same parts are judged once.
//
// What is not certain is judged with the text alone (alone, for a role): a
// machine whose other parts do not merge, and a new layer that merges in one
// place among others of its position and not in another. nobody says that the
// part reaches no machine: the text is judged alone besides, for the roles
// given.
func checkSaved(ctx context.Context, was, after Config, part, line string, changed, machines []server.Machine, nobody []machine.Type) ([]validate.Problem, error) {
	if !was.whole(machines) {
		// The part was a layer for labels: what it reached nobody here knows.
		was = after
		was.Layers = slices.DeleteFunc(slices.Clone(after.Layers), func(l SetLayer) bool { return l.ID == part })
	}
	c := savedCheck{ctx: ctx, line: line, contract: strings.TrimPrefix(after.Contract, "v"), after: after, part: part, own: map[machine.Type][]validate.Problem{}}
	reach, wasReach := NewSetReach(after.Layers, machines), NewSetReach(was.Layers, machines)
	var order []string
	groups := map[string]*likeParts{}
	total := 0
	for _, m := range changed {
		if l, ok := validate.LineOf(m.Versions.Talos); !ok || l != line {
			continue
		}
		total++
		g := &likeParts{role: roleType(m.Role), parts: after.partsOn(reach, m), before: was.partsOn(wasReach, m), reached: reach.Reaches(part, m)}
		k := string(m.Role)
		for _, p := range g.parts {
			k += "\x00" + p.Layer
		}
		k += "\x01"
		for _, p := range g.before {
			k += "\x00" + p.Layer
		}
		if groups[k] == nil {
			groups[k], order = g, append(order, k)
		}
		groups[k].n++
	}
	var out []validate.Problem
	on := map[string]int{}
	key := func(p validate.Problem) string {
		return strings.Join([]string{string(p.Severity), p.Document, p.Path, strconv.Itoa(p.Line), p.Message, p.Hint}, "\x00")
	}
	add := func(ps []validate.Problem, n int) {
		seen := map[string]bool{}
		for _, p := range ps {
			k := key(p)
			if seen[k] {
				continue
			}
			seen[k] = true
			if _, said := on[k]; !said {
				out = append(out, p)
			}
			on[k] += n
		}
	}
	for _, k := range order {
		ps, err := c.of(groups[k])
		if err != nil {
			return nil, err
		}
		add(ps, groups[k].n)
	}
	if len(nobody) > 0 {
		ps, err := c.alone(nobody...)
		if err != nil {
			return nil, err
		}
		add(ps, total)
	}
	for i, p := range out {
		if n := on[key(p)]; n < total {
			out[i].Message += fmt.Sprintf(" (on %d of %d machines)", n, total)
		}
	}
	out = adviceApart(out)
	if len(out) > validate.MaxProblems {
		slices.SortStableFunc(out, func(a, b validate.Problem) int { return strings.Compare(string(a.Severity), string(b.Severity)) })
		out = out[:validate.MaxProblems]
	}
	slices.SortStableFunc(out, byLine)
	return out, nil
}

// likeParts are machines of one role with the same parts, before the save
// and after it; reached says that the text's part is among those after it.
type likeParts struct {
	role          machine.Type
	parts, before []settingsmerge.Part
	reached       bool
	n             int
}

// savedCheck is one text's check on one line.
type savedCheck struct {
	ctx            context.Context
	line, contract string
	after          Config
	part           string
	own            map[machine.Type][]validate.Problem
}

func (c savedCheck) judged(parts []settingsmerge.Part, role machine.Type) ([]validate.Problem, []settingsmerge.Leaf, error) {
	return judged(c.ctx, parts, c.line, c.contract, role)
}

// alone is what is said of the text where the other parts are not known.
func (c savedCheck) alone(roles ...machine.Type) ([]validate.Problem, error) {
	if err := c.ctx.Err(); err != nil {
		return nil, err
	}
	return validate.PartUnder(c.ctx, c.after.textOf(c.part), c.line, c.contract, roles)
}

// owns says whether the text has a problem with no other part beside it.
func (c savedCheck) owns(p validate.Problem, role machine.Type) (bool, error) {
	ps, ok := c.own[role]
	if !ok {
		var err error
		if ps, _, err = c.judged([]settingsmerge.Part{{Layer: c.part, Text: c.after.textOf(c.part)}}, role); err != nil && !unmergeable(err) {
			return false, err
		}
		c.own[role] = ps
	}
	return says(ps, p), nil
}

// of is what is said of the text for machines alike.
func (c savedCheck) of(g *likeParts) ([]validate.Problem, error) {
	ps, leaves, err := c.judged(g.parts, g.role)
	if err != nil && !unmergeable(err) {
		return nil, err
	}
	if behind := c.after.behindTied(g.parts); behind != nil {
		then, _, errThen := c.judged(behind, g.role)
		if errThen != nil && !unmergeable(errThen) {
			return nil, errThen
		}
		if (err == nil) != (errThen == nil) {
			return c.alone(g.role)
		}
		// A problem that another order would not have is not certain.
		ps = slices.DeleteFunc(ps, func(p validate.Problem) bool { return !says(then, p) })
	}
	if err != nil {
		fits, errFits := c.merges(g.before, without(g.parts, c.part))
		if errFits != nil {
			return nil, errFits
		}
		if fits {
			return []validate.Problem{{Severity: validate.Error, Kind: validate.Conflict, Message: unmerged(err)}}, nil
		}
		if !g.reached {
			return nil, nil
		}
		return c.alone(g.role)
	}
	var out []validate.Problem
	// What another part has without the text. Read when it is first asked.
	var others map[string]bool
	for _, p := range ps {
		if err := c.ctx.Err(); err != nil {
			return nil, err
		}
		i, at := -1, []place(nil)
		if g.reached {
			at = saidAt(g.parts, leaves, p)
			i = slices.IndexFunc(at, func(at place) bool { return at.file == c.part })
		}
		if i < 0 || p.Path == "" {
			own := false
			if g.reached {
				if own, err = c.owns(p, g.role); err != nil {
					return nil, err
				}
			}
			if !own {
				if others == nil {
					if others, err = c.inBoth(g); err != nil {
						return nil, err
					}
				}
				if others[said(p)] {
					continue
				}
			}
		}
		p.Line = 0
		if i >= 0 {
			p.Line = at[i].line
		}
		out = append(out, p)
	}
	return out, nil
}

// inBoth are the problems of what machines got before the save that they
// have without the text too. Settings from before that do not merge say
// nothing against it; without the text it is then the other parts' alone.
func (c savedCheck) inBoth(g *likeParts) (map[string]bool, error) {
	out := map[string]bool{}
	theirs, _, err := c.judged(without(g.parts, c.part), g.role)
	if unmergeable(err) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	was, _, err := c.judged(g.before, g.role)
	if err != nil && !unmergeable(err) {
		return nil, err
	}
	for _, p := range theirs {
		if err != nil || says(was, p) {
			out[said(p)] = true
		}
	}
	return out, nil
}

// said names a problem among those of other settings.
func said(p validate.Problem) string { return p.Document + "\x00" + p.Path + "\x00" + p.Message }

// says says whether a problem is among others.
func says(ps []validate.Problem, p validate.Problem) bool {
	return slices.ContainsFunc(ps, func(o validate.Problem) bool { return said(o) == said(p) })
}

// without are the parts with nothing said by one of them.
func without(parts []settingsmerge.Part, part string) []settingsmerge.Part {
	out := slices.Clone(parts)
	for i, p := range out {
		if p.Layer == part {
			out[i].Text = ""
		}
	}
	return out
}

// textOf is the text of a part.
func (c Config) textOf(part string) string {
	if i := slices.IndexFunc(c.Layers, func(l SetLayer) bool { return l.ID == part }); i >= 0 {
		return c.Layers[i].Patches
	}
	return c.Text
}

// merges says whether one of the lists of parts merges into one text.
func (c savedCheck) merges(lists ...[]settingsmerge.Part) (bool, error) {
	for _, parts := range lists {
		if _, err := settingsmerge.MergeIn(c.ctx, parts); err == nil || !unmergeable(err) {
			return err == nil, err
		}
	}
	return false, nil
}

// unmergeable says that parts do not merge, and not that a check failed.
func unmergeable(err error) bool {
	return errors.Is(err, settingsmerge.ErrUnder) || errors.Is(err, settingsmerge.ErrUnreadable)
}

// judged validates parts that reach a machine as its agent builds them.
func judged(ctx context.Context, parts []settingsmerge.Part, line, contract string, role machine.Type) ([]validate.Problem, []settingsmerge.Leaf, error) {
	r, err := settingsmerge.MergeIn(ctx, parts)
	if err != nil {
		return nil, nil, err
	}
	ps, err := validate.Merged(ctx, r, parts, line, contract, role)
	return ps, r.Leaves, err
}

// adviceApart leaves out a warning at a field, or under one, that an error
// stands at.
func adviceApart(ps []validate.Problem) []validate.Problem {
	return slices.DeleteFunc(slices.Clone(ps), func(p validate.Problem) bool {
		return p.Severity == validate.Warning && slices.ContainsFunc(ps, func(o validate.Problem) bool {
			return o.Severity == validate.Error && o.Document == p.Document && o.Path != "" && (o.Path == p.Path || strings.HasPrefix(p.Path, o.Path+"."))
		})
	})
}

// unmerged says why parts do not merge.
func unmerged(err error) string {
	if errors.Is(err, settingsmerge.ErrUnder) {
		return "a patch sets a value under one a broader patch set, which holds no such value (a scalar, a list, !remove or !kept)"
	}
	return "the patches do not merge: a document has another header in one of them"
}

// byLine orders problems by their line in the text, those without one last,
// errors before warnings.
func byLine(a, b validate.Problem) int {
	switch {
	case a.Line == b.Line:
		return strings.Compare(string(a.Severity), string(b.Severity))
	case a.Line == 0:
		return 1
	case b.Line == 0:
		return -1
	}
	return a.Line - b.Line
}
