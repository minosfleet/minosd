package describe

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/validate"
)

// Line is the Talos line of the description's contract, "1.14".
func (d *Description) Line() string { return strings.TrimPrefix(d.Versions.Contract, "v") }

// Check judges every layer as the hub judges an intent's text: refused
// where a cluster secret lives or key material is (nothing of a refused
// text is validated further), then validated by Talos for the line of the
// version the description names, which knows documents its contract does not
// (validate.LineFor), for the roles of the machines the layer reaches. A layer is
// settings, with their tags (checkSettings). A `replace` path
// must be one the layer sets in the machine configuration. Warnings of
// Talos are not problems; they are returned apart.
func Check(ctx context.Context, d *Description) (problems Problems, warnings []Problem, err error) {
	if !validate.Supported(d.Line()) {
		return Problems{{Where: "spec.versions.contract", What: fmt.Sprintf("%s: this minosctl validates for %s", d.Versions.Contract, strings.Join(validate.Lines(), ", "))}}, nil, nil
	}
	line := validate.LineFor(d.Versions.Talos, d.Line())
	if own, _ := validate.LineOf(d.Versions.Talos); own != line {
		warnings = append(warnings, Problem{Where: "spec.versions.talos", What: fmt.Sprintf("%s is not a version this minosctl validates for (%s): the files are checked for Talos %s", d.Versions.Talos, strings.Join(validate.Lines(), ", "), line)})
	}
	for i, m := range d.Machines {
		if m.Match.Key == "uuid" {
			warnings = append(warnings, Problem{Where: fmt.Sprintf("spec.machines[%d].match.uuid", i),
				What: "stays in this file: a hub refuses a machine's UUID, since Talos derives the key of a disk encrypted with nodeID from it; name the machine by hostname, address, mac or serial before the description goes to a hub"})
		}
	}
	if d.Endpoint == "" {
		warnings = append(warnings, Problem{Where: "spec.endpoint", What: "is not set: a push does not need it, a render does"})
	}
	// A text reached by the same roles is judged once: many layers may
	// name one file, and Talos's validation is the cost of a check.
	type judged struct {
		paths   []intent.Path
		refused []intent.Refusal
		found   []validate.Problem
	}
	seen := map[string]*judged{}
	for i, l := range d.Layers {
		where := fmt.Sprintf("spec.layers[%d] (%s)", i, l.File)
		roles := d.rolesOf(l.To)
		key := fmt.Sprint(roles) + "\x00" + l.Text
		j := seen[key]
		if j == nil {
			j = &judged{}
			j.paths, j.refused = checkSettings(l.Text)
			if len(j.refused) == 0 && len(roles) > 0 {
				found, err := validate.SettingsOn(ctx, l.Text, line, roles, nil)
				if err != nil {
					return nil, nil, err
				}
				j.found = found
			}
			seen[key] = j
		}
		paths, refused := j.paths, j.refused
		if len(refused) > 0 {
			for _, r := range refused {
				p := ""
				if r.Part.Path != nil {
					p = " " + *r.Part.Path
				}
				what := fmt.Sprintf("line %d%s: refused (%s)", r.Part.Line, p, r.Part.Reason)
				if r.Part.Reason == intent.ReasonAgentDocument {
					what += ": " + agentDocumentWords
				}
				problems = append(problems, Problem{Where: where, What: what})
			}
			continue
		}
		if len(roles) == 0 {
			problems = append(problems, Problem{Where: where, What: "reaches no machine"})
			continue
		}
		for _, p := range j.found {
			at := where
			if p.Line > 0 {
				at = fmt.Sprintf("%s, line %d", where, p.Line)
			}
			what := p.Message
			if p.Path != "" {
				what = p.Document + " " + p.Path + ": " + what
			}
			if strings.Contains(what, " first configured on Talos ") {
				what += "; minosctl reads each file alone: the hub checks all of them together, over the contract's defaults, before it takes them"
			}
			if p.Severity == validate.Error {
				problems = append(problems, Problem{Where: at, What: what})
			} else {
				warnings = append(warnings, Problem{Where: at, What: what})
			}
		}
		for _, r := range l.Replace {
			if what := replaceProblem(r, paths); what != "" {
				problems = append(problems, Problem{Where: where + " replace", What: fmt.Sprintf("%q %s", r, what)})
			}
		}
	}
	return problems, warnings, nil
}

// replaceProblem says what is wrong with a `replace` path, given the
// paths the layer sets; empty when nothing is.
func replaceProblem(r string, set []intent.Path) string {
	doc, names, ok := replacePath(r)
	if !ok {
		return "is not a path of field names, as `machine.network.nameservers` or `ResolverConfig:nameservers` (a list element is not replaced alone)"
	}
	for _, p := range set {
		if p.Document != doc {
			continue
		}
		got, ok := intent.PathNames(p.Path)
		if ok && len(got) >= len(names) && slices.Equal(got[:len(names)], names) {
			return ""
		}
	}
	return "is not a path the layer sets"
}

// replacePath reads a `replace` path: names joined by dots (a name quoted
// when it holds a dot), in the machine configuration, or after
// `Kind:` or `Kind/name:` in another document; no list element. doc is
// the document as the intent's paths name it ("v1alpha1" for the machine
// configuration).
func replacePath(r string) (doc string, names []string, ok bool) {
	doc, path := "v1alpha1", r
	if i := strings.IndexByte(r, ':'); i > 0 && !strings.ContainsAny(r[:i], `".`) {
		doc, path = r[:i], r[i+1:]
		kind, name, _ := strings.Cut(doc, "/")
		if !kindForm.MatchString(kind) || (strings.Contains(doc, "/") && name == "") {
			return "", nil, false
		}
	}
	if strings.Contains(path, "[") {
		return "", nil, false
	}
	names, ok = intent.PathNames(path)
	return doc, names, ok && len(names) > 0
}

var kindForm = regexp.MustCompile(`^[A-Z][A-Za-z0-9]{0,63}$`)

// rolesOf are the roles a target's layer is validated for: both for
// `to: all` and the one for `to: role`, whatever machines the file lists,
// since on the hub they reach every machine of the cluster of that role;
// the roles of the listed machines it reaches otherwise.
func (d *Description) rolesOf(t Target) []machine.Type {
	switch {
	case t.All:
		return []machine.Type{machine.TypeControlPlane, machine.TypeWorker}
	case t.Role == RoleControlPlane:
		return []machine.Type{machine.TypeControlPlane}
	case t.Role != "":
		return []machine.Type{machine.TypeWorker}
	}
	var out []machine.Type
	for _, m := range d.Machines {
		if !reaches(t, m) {
			continue
		}
		r := machine.TypeWorker
		if m.Role == RoleControlPlane {
			r = machine.TypeControlPlane
		}
		if !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

func reaches(t Target, m Machine) bool {
	switch {
	case t.All:
		return true
	case t.Role != "":
		return m.Role == t.Role
	case t.Group != "":
		return slices.Contains(m.Groups, t.Group)
	default:
		return m.Name == t.Machine
	}
}
