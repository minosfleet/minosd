package intentview

import (
	"cmp"
	"context"
	core "github.com/minosfleet/minosd/internal/intent"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/validate"
	"github.com/minosfleet/minosd/internal/talosbase"
)

// The validation of a text, as the hub and the in-memory server answer it:
// for which machines and lines, bounded in time and in how many run at
// once. Nothing of the text or of the answer is kept.

// ValidationTimeout bounds one validation (a variable for a test).
var ValidationTimeout = 10 * time.Second

// validationSlots bounds the validations that run at once in a process; a
// call waits for a slot within its time.
var validationSlots = make(chan struct{}, 4)

// maxValidationText is the contract's bound on a text.
const maxValidationText = 262144

// Validate answers a validation of a text that package intent accepts, for
// a cluster's machines. documents are the kinds of the documents each
// machine's configuration holds, by machine id, as far as the hub knows
// them (nil: none known): a conflict of Talos that a machine the text
// reaches is proven to refuse is an error, not a warning. detail is the
// detail of a 422 when the request cannot be answered as sent; err is the
// context's error when the validation did not end in time.
func Validate(ctx context.Context, req server.IntentValidationRequest, machines []server.Machine, documents map[string][]string) (out server.IntentValidation, detail string, err error) {
	if len(req.Patches) > maxValidationText {
		return out, "a text holds at most " + strconv.Itoa(maxValidationText) + " bytes", nil
	}
	advice, leavesOf := validate.TextOn, core.Leaves
	switch FormOf(req.Form) {
	case server.IntentFormSettings:
		advice, leavesOf = validate.SettingsOn, settingsLeaves
	case server.IntentFormWhole:
		return out, "a text of the whole form is not validated: its save checks it", nil
	}
	reached, roles, bad := reach(req.Target, machines)
	if bad != "" {
		return out, bad, nil
	}

	var lines []string
	if req.TalosLines != nil {
		lines = append(lines, *req.TalosLines...)
	} else {
		if len(reached) == 0 {
			reached = machines
		}
		for _, m := range reached {
			if l, ok := validate.LineOf(m.Versions.Talos); ok {
				lines = append(lines, l)
			}
		}
		if len(lines) == 0 {
			return out, "the cluster has no machines whose Talos line the hub knows: name the lines in talosLines", nil
		}
	}
	slices.SortFunc(lines, compareLines)
	lines = slices.Compact(lines)

	ctx, cancel := context.WithTimeout(ctx, ValidationTimeout)
	defer cancel()
	select {
	case validationSlots <- struct{}{}:
		defer func() { <-validationSlots }()
	case <-ctx.Done():
		return out, "", ctx.Err()
	}
	out.Lines = make([]server.IntentValidationLine, 0, len(lines))
	for _, l := range lines {
		entry := server.IntentValidationLine{Line: l, Problems: []server.IntentValidationProblem{}}
		if validate.Supported(l) {
			var held []validate.Held
			for _, m := range reached {
				if ml, ok := validate.LineOf(m.Versions.Talos); ok && ml == l && documents[m.Id] != nil {
					held = append(held, validate.Held{Role: roleType(m.Role), Kinds: documents[m.Id]})
				}
			}
			ps, err := advice(ctx, req.Patches, l, roles, held)
			if err != nil {
				if ctx.Err() != nil {
					return server.IntentValidation{}, "", ctx.Err()
				}
				return server.IntentValidation{}, "", err
			}
			entry.Validated = true
			for _, p := range ps {
				entry.Problems = append(entry.Problems, problemView(p))
			}
			if leaves, err := leavesOf(req.Patches); err == nil {
				w := ApplyWarnings(leaves, l)
				entry.Apply = &w
			}
		}
		out.Lines = append(out.Lines, entry)
	}
	return out, "", nil
}

// FormOf is the form a request names, patches when it names none.
func FormOf(f *server.IntentForm) server.IntentForm {
	if f == nil {
		return server.IntentFormPatches
	}
	return *f
}

// settingsLeaves are what a text of the settings form changes on a machine,
// for the warnings of its apply: its values and what it removes, without
// the values the machine keeps.
func settingsLeaves(text string) ([]core.Leaf, error) {
	r, err := settingsmerge.Merge([]settingsmerge.Part{{Text: text}})
	if err != nil {
		return nil, err
	}
	out := make([]core.Leaf, 0, len(r.Leaves))
	for _, l := range r.Leaves {
		kind, name, _ := strings.Cut(l.Document, "/")
		if kind == "v1alpha1" {
			kind = ""
		}
		leaf := core.Leaf{Path: core.Path{Document: l.Document}, Kind: kind, Name: name}
		if len(l.Names) == 1 && l.Names[0] == "$patch" {
			leaf.Remove = true
			out = append(out, leaf)
			continue
		}
		if n := l.Node(); n != nil {
			if n.Tag == talosbase.KeptTag {
				continue
			}
			leaf.Remove = n.Tag == talosbase.RemoveTag
		}
		leaf.Names, leaf.Path.Path = l.Names, core.RenderNames(l.Names)
		out = append(out, leaf)
	}
	return out, nil
}

// reach is what a text saved with target reaches of a cluster's machines,
// and the roles it is validated for (both when roles is nil); all the
// machines for the intent's own text and for a labels target. bad is the
// detail of a 422 when the target cannot be read or names no machine of the
// cluster.
func reach(target *server.IntentLayerTarget, machines []server.Machine) (reached []server.Machine, roles []machine.Type, bad string) {
	reached = machines
	if target == nil {
		return reached, nil, ""
	}
	if _, bad := ReadTarget(*target); bad != "" {
		return nil, nil, bad
	}
	kind, _ := target.Discriminator()
	switch kind {
	case string(server.IntentLayerTargetRole):
		r, _ := target.AsIntentLayerRoleTarget()
		roles = []machine.Type{roleType(r.Role)}
		reached = nil
		for _, m := range machines {
			if m.Role == r.Role {
				reached = append(reached, m)
			}
		}
	case string(server.IntentLayerTargetMachine):
		t, _ := target.AsIntentLayerMachineTarget()
		i := slices.IndexFunc(machines, func(m server.Machine) bool { return m.Id == t.MachineId })
		if i < 0 {
			return nil, nil, "a machine target names no machine of the cluster"
		}
		reached, roles = machines[i:i+1], []machine.Type{roleType(machines[i].Role)}
	}
	return reached, roles, ""
}

func roleType(r server.MachineRole) machine.Type {
	if r == server.Controlplane {
		return machine.TypeControlPlane
	}
	return machine.TypeWorker
}

// compareLines orders lines as versions: 1.9 before 1.13.
func compareLines(a, b string) int {
	am, an, _ := strings.Cut(a, ".")
	bm, bn, _ := strings.Cut(b, ".")
	num := func(s string) int { n, _ := strconv.Atoi(s); return n }
	return cmp.Or(cmp.Compare(num(am), num(bm)), cmp.Compare(num(an), num(bn)), strings.Compare(a, b))
}

// The contract's bounds of a problem's strings.
const (
	maxProblemDocument = 256
	maxProblemPath     = 1024
	maxProblemMessage  = 4096
	maxProblemHint     = 512
)

func problemView(p validate.Problem) server.IntentValidationProblem {
	v := server.IntentValidationProblem{
		Severity: server.IntentValidationSeverity(p.Severity),
		Kind:     server.IntentValidationKind(p.Kind),
		Message:  cut(p.Message, maxProblemMessage),
	}
	if p.Document != "" {
		v.Document = ptrTo(cut(p.Document, maxProblemDocument))
	}
	if p.Path != "" && len(p.Path) <= maxProblemPath {
		v.Path = ptrTo(p.Path)
	}
	if p.Line > 0 {
		v.Line = ptrTo(int32(min(p.Line, 1<<31-1)))
	}
	if p.Hint != "" {
		v.Hint = ptrTo(cut(p.Hint, maxProblemHint))
	}
	return v
}

// cut shortens a string to at most n bytes, on a character boundary.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n-3]
	for !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s + "..."
}

func ptrTo[T any](v T) *T { return &v }

// WarmValidation generates the configurations validations are tried on;
// a hub starts it in its own goroutine.
func WarmValidation() { validate.Warm() }
