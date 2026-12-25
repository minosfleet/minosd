package intentview

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/describe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/validate"
)

// DescriptionCheckTimeout bounds the check of one description (a variable
// for a test): a machine with layers of its own is a validation of its own.
var DescriptionCheckTimeout = 25 * time.Second

// maxCheckProblems is the contract's bound.
const maxCheckProblems = 100

// CheckDescribed validates a description the hub would keep, for each
// machine it describes: the layers that reach it merged as the agent merges
// them, over what Talos generates for its role and line, with the documents
// the machine holds. find names the cluster's machine a described one is;
// documents are the kinds of the documents of each, by id. The error is the
// context's when the check did not end in time.
func CheckDescribed(ctx context.Context, file string, d *describe.Description, find func(describe.Machine) (server.Machine, bool), documents map[string][]string) (server.DescriptionCheck, error) {
	out := server.DescriptionCheck{Problems: []server.DescriptionCheckProblem{}, Unseen: []string{}, Unchecked: []string{}}
	ctx, cancel := context.WithTimeout(ctx, DescriptionCheckTimeout)
	defer cancel()
	select {
	case validationSlots <- struct{}{}:
		defer func() { <-validationSlots }()
	case <-ctx.Done():
		return out, ctx.Err()
	}
	// Machines alike in all that counts are checked once.
	type like struct{ role, line, kinds, texts string }
	type group struct {
		m     describe.Machine
		line  string
		held  []validate.Held
		names []string
	}
	var order []like
	groups := map[like]*group{}
	for _, m := range d.Machines {
		line, _ := validate.LineOf(d.Versions.Talos)
		var kinds []string
		if live, ok := find(m); ok && string(live.Role) == m.Role {
			if l, ok := validate.LineOf(live.Versions.Talos); ok {
				line = l
			}
			kinds = documents[live.Id]
		}
		if kinds == nil {
			out.Unseen = append(out.Unseen, m.Name)
		}
		if !validate.Supported(line) {
			out.Unchecked = append(out.Unchecked, m.Name)
			continue
		}
		k := like{role: m.Role, line: line, kinds: strings.Join(kinds, "\x00")}
		for _, p := range d.PartsOf(m) {
			k.texts += p.Layer + "\x00" + p.Text + "\x00"
		}
		g := groups[k]
		if g == nil {
			g = &group{m: m, line: line}
			if kinds != nil {
				g.held = []validate.Held{{Role: described(m), Kinds: kinds}}
			}
			groups[k], order = g, append(order, k)
		}
		g.names = append(g.names, m.Name)
	}
	at := map[string]int{}
	names := map[int][]string{}
	add := func(p server.DescriptionCheckProblem, on []string) {
		k := strings.Join([]string{string(p.Severity), p.File, strconv.Itoa(int(deref(p.Line))), deref(p.Document), deref(p.Path), p.Message, deref(p.Hint)}, "\x00")
		i, ok := at[k]
		if !ok {
			i = len(out.Problems)
			at[k] = i
			out.Problems = append(out.Problems, p)
		}
		names[i] = append(names[i], on...)
	}
	for _, k := range order {
		g := groups[k]
		parts := d.PartsOf(g.m)
		r, err := settingsmerge.Merge(parts)
		if err != nil {
			why := "its layers do not merge: a document has another header in one of them"
			if errors.Is(err, settingsmerge.ErrUnder) {
				why = "a layer sets a value under one a broader layer set, which holds no such value (a scalar, a list, !remove or !kept)"
			}
			add(server.DescriptionCheckProblem{Severity: server.IntentValidationError, File: file, Message: why}, g.names)
			continue
		}
		var ps []validate.Problem
		if len(g.held) == 1 {
			ps, err = validate.SettingsOf(ctx, r.Merged, g.line, g.held[0])
		} else {
			ps, err = validate.SettingsOn(ctx, r.Merged, g.line, []machine.Type{described(g.m)}, nil)
		}
		if err != nil {
			return out, err
		}
		for _, p := range ps {
			// A field an error stands at needs no advice beside it.
			if p.Severity == validate.Warning && slices.ContainsFunc(ps, func(o validate.Problem) bool {
				return o.Severity == validate.Error && o.Document == p.Document && o.Path != "" && (o.Path == p.Path || strings.HasPrefix(p.Path, o.Path+"."))
			}) {
				continue
			}
			v := problemView(p)
			e := server.DescriptionCheckProblem{Severity: v.Severity, File: file, Document: v.Document, Path: v.Path, Message: validate.OfOne(v.Message), Hint: v.Hint}
			places := saidAt(parts, r.Leaves, p)
			if len(places) == 0 {
				add(e, g.names)
			}
			for _, at := range places {
				e.File, e.Line = at.file, ptrTo(int32(at.line))
				add(e, g.names)
			}
		}
	}
	for i := range out.Problems {
		on := names[i]
		out.Problems[i].Machines = make([]string, 0, len(on))
		for _, m := range d.Machines {
			if slices.Contains(on, m.Name) {
				out.Problems[i].Machines = append(out.Problems[i].Machines, m.Name)
			}
		}
	}
	rank := func(f string) int {
		return slices.IndexFunc(d.Layers, func(l describe.Layer) bool { return l.File == f })
	}
	slices.SortStableFunc(out.Problems, func(a, b server.DescriptionCheckProblem) int {
		return cmp.Or(strings.Compare(string(a.Severity), string(b.Severity)), cmp.Compare(rank(a.File), rank(b.File)), cmp.Compare(deref(a.Line), deref(b.Line)))
	})
	if len(out.Problems) > maxCheckProblems {
		out.Problems = out.Problems[:maxCheckProblems]
	}
	return out, nil
}

// place is a line of a layer file.
type place struct {
	file string
	line int
}

// saidAt are the layer files that say what a problem is about, each with
// its line: the part whose value stands at the path, or, for a problem at a
// map, every part that fills it. A problem of documents together, or at a
// field the machine sets itself, is said by the parts with a document its
// words name. None when no part is known to.
func saidAt(parts []settingsmerge.Part, leaves []settingsmerge.Leaf, p validate.Problem) (out []place) {
	src := ""
	if p.Document != "" && p.Path != "" {
		src = settingsmerge.SourceOf(leaves, intent.Path{Document: p.Document, Path: p.Path})
	}
	for _, part := range parts {
		if p.Document == "" || src != "" && part.Layer != src || src == "" && !under(part.Text, p) {
			continue
		}
		if l := validate.LineAt(part.Text, p.Document, p.Path); l > 0 {
			out = append(out, place{part.Layer, l})
		}
	}
	if len(out) > 0 {
		return out
	}
	words := strings.FieldsFunc(p.Message+" "+p.Hint, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
	for _, part := range parts {
		line := 0
		for kind, l := range validate.KindLines(part.Text) {
			if slices.Contains(words, kind) && (line == 0 || l < line) {
				line = l
			}
		}
		if line > 0 {
			out = append(out, place{part.Layer, line})
		}
	}
	return out
}

// under says whether a part sets something at a problem's path or under it:
// a problem at a map is said by the part that fills it.
func under(text string, p validate.Problem) bool {
	if p.Path == "" {
		return true
	}
	r, err := settingsmerge.Merge([]settingsmerge.Part{{Text: text}})
	return err == nil && slices.ContainsFunc(r.Leaves, func(l settingsmerge.Leaf) bool {
		return l.Document == p.Document && strings.HasPrefix(intent.RenderNames(l.Names), p.Path)
	})
}

// FindDescribed names the cluster's machine a described one is: the one
// matched says by its id (nil: none is said), else the one machine with its
// host name or its address.
func FindDescribed(machines []server.Machine, matched func(describe.Machine) string) func(describe.Machine) (server.Machine, bool) {
	return func(m describe.Machine) (server.Machine, bool) {
		if matched != nil {
			if id := matched(m); id != "" {
				if i := slices.IndexFunc(machines, func(x server.Machine) bool { return x.Id == id }); i >= 0 {
					return machines[i], true
				}
			}
		}
		var found []server.Machine
		for _, x := range machines {
			if m.Match.Key == "hostname" && x.Hostname == m.Match.Value || m.Match.Key == "address" && slices.Contains(x.Addresses, m.Match.Value) {
				found = append(found, x)
			}
		}
		if len(found) != 1 {
			return server.Machine{}, false
		}
		return found[0], true
	}
}

// described is the role a description gives a machine.
func described(m describe.Machine) machine.Type { return roleType(server.MachineRole(m.Role)) }
