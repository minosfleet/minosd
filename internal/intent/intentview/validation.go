package intentview

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/validate"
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
// a cluster's machines. detail is the detail of a 422 when the request
// cannot be answered as sent; err is the context's error when the
// validation did not end in time.
//
// Where the configuration the text is a part of is known whole, and the
// caller may read it, it is judged whole, with the text in its place, as the
// agents build it (checkSaved), as long as that takes half the time at most.
// Otherwise the text is judged alone, over the defaults of the contract, or,
// for a cluster without a configuration, over what machines of its lines may
// hold: documents are the kinds of the documents each machine's
// configuration holds, by machine id, as far as the hub knows them (nil:
// none known), and a conflict of Talos that a machine is proven to refuse is
// an error there, not a warning.
func Validate(ctx context.Context, req server.IntentValidationRequest, machines []server.Machine, documents map[string][]string, cfg Config) (out server.IntentValidation, detail string, err error) {
	if len(req.Patches) > maxValidationText {
		return out, "a text holds at most " + strconv.Itoa(maxValidationText) + " bytes", nil
	}
	var after Config
	part := ""
	if cfg.Kept {
		if after, part, detail = cfg.with(req); detail != "" {
			return out, detail, nil
		}
		if req.LayerId != nil && req.Target == nil {
			i := slices.IndexFunc(after.Layers, func(l SetLayer) bool { return l.ID == part })
			t, _, err := StoredTarget(after.Layers[i].Target)
			if err != nil {
				return out, "", err
			}
			req.Target = &t
		}
	} else if req.LayerId != nil {
		return out, noSuchLayer, nil
	}
	reached, roles, bad := reach(req.Target, machines)
	if bad != "" {
		return out, bad, nil
	}

	under := strings.TrimPrefix(cfg.Contract, "v")
	if !validate.Supported(under) {
		under = "" // a contract this hub makes no check for
	}
	// changed are the machines the save changes, where the text is judged
	// whole: those its part reaches, and those it leaves.
	var changed []server.Machine
	var nobody []machine.Type
	if cfg.Kept {
		now, before := NewSetReach(after.Layers, machines), NewSetReach(cfg.Layers, machines)
		if part != "" && !now.ByLabels(part) {
			reached = reachedBy(now, part, machines)
		}
		if !cfg.Alone && under != "" && req.TalosLines == nil && after.whole(machines) {
			kept := part == "" || slices.ContainsFunc(cfg.Layers, func(l SetLayer) bool { return l.ID == part }) && !before.ByLabels(part)
			for _, m := range machines {
				if now.Reaches(part, m) || kept && before.Reaches(part, m) {
					changed = append(changed, m)
				}
			}
			if len(reached) == 0 {
				nobody = presentRoles(nil, roles)
			}
		}
	}

	// A part that reaches no machine yet is judged for the roles it names;
	// one that names none, for both: the machine to come may be either.
	judgedFor := presentRoles(reached, roles)
	var lines []string
	if req.TalosLines != nil {
		lines = append(lines, *req.TalosLines...)
	} else {
		if len(reached) == 0 {
			reached = machines
		}
		for _, m := range slices.Concat(reached, changed) {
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
	// The whole configuration is as large as the owner made it. When half of
	// the time left does not do for it, the text is judged alone.
	left := ValidationTimeout
	if d, ok := ctx.Deadline(); ok {
		left = time.Until(d)
	}
	whole, stop := context.WithTimeout(ctx, left/2)
	defer stop()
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
			var ps []validate.Problem
			var err error
			judgedWhole := false
			if len(changed) > 0 {
				ps, err = checkSaved(whole, cfg, after, part, l, changed, machines, nobody)
				judgedWhole = err == nil || whole.Err() == nil
			}
			switch {
			case judgedWhole:
			case cfg.Kept && under != "":
				ps, err = validate.PartUnder(ctx, req.Patches, l, under, judgedFor)
			default:
				ps, err = validate.SettingsUnder(ctx, req.Patches, l, under, roles, judgedFor, held)
			}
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
			if leaves, err := settingsmerge.ChangesOf(req.Patches); err == nil {
				w := ApplyWarnings(leaves, l)
				entry.Apply = &w
			}
		}
		out.Lines = append(out.Lines, entry)
	}
	return out, "", nil
}

// reachedBy are the machines a layer reaches.
func reachedBy(r SetReach, layer string, machines []server.Machine) (out []server.Machine) {
	for _, m := range machines {
		if r.Reaches(layer, m) {
			out = append(out, m)
		}
	}
	return out
}

// presentRoles are the roles of the machines a text reaches; the roles it
// is validated for when no machine is known.
func presentRoles(reached []server.Machine, roles []machine.Type) []machine.Type {
	var out []machine.Type
	for _, r := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
		if slices.ContainsFunc(reached, func(m server.Machine) bool { return roleType(m.Role) == r }) {
			out = append(out, r)
		}
	}
	if len(out) == 0 {
		out = roles
	}
	if len(out) == 0 {
		out = []machine.Type{machine.TypeControlPlane, machine.TypeWorker}
	}
	return out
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
