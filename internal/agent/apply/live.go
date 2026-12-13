package apply

import (
	"slices"

	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
)

// The fields the engine may change on a running machine, per Talos line,
// are those of package livelist: the reasons for each are written there.
// The engine keeps its own copy of the lists, in its own types, so that its
// tests can widen them; the copy is made from livelist and nothing else.
const (
	reviewedMachinery = livelist.ReviewedMachinery
	reviewed113Source = livelist.Reviewed113Source
)

// field names a field of a document: its kind ("v1alpha1" for the machine
// configuration) and the field names from the document's root.
type field struct {
	kind string
	path []string
}

// live is livelist's settings list of one line, copied for the engine:
// what an apply may change is decided by livelist.Classify, not by allow and
// refuse. denied are the arguments Talos itself refuses to render for that
// line.
type live struct {
	allow  []field
	refuse []field
	denied []field
	// creatable is livelist's Creatable; an added document is judged by
	// livelist.Classify.
	creatable func(kind string) bool
}

func f(kind string, path ...string) field { return field{kind: kind, path: path} }

const legacy = "v1alpha1"

func fields(in []livelist.Field) []field {
	out := make([]field, len(in))
	for i, x := range in {
		out[i] = field{kind: x.Kind, path: slices.Clone(x.Path)}
	}
	return out
}

// clusterAllowed replaces Talos's whole "cluster" in the engine's lists.
var clusterAllowed = fields(livelist.ClusterAllowed)

// restartedBy says which static pod a change under a field restarts.
var restartedBy = livelist.RestartedBy

// talosDenied are the extra arguments Talos refuses to merge into what it
// renders, per line and component.
var talosDenied = livelist.TalosDenied

// lockOut are the arguments the engine refuses for the cluster's sake.
var lockOut = fields(livelist.LockOut)

var lines = func() map[string]live {
	out := map[string]live{}
	for _, name := range livelist.LineNames {
		l, _ := livelist.Named(name)
		out[name] = live{allow: fields(l.Allow()), refuse: fields(l.Refuse()), denied: fields(l.Denied()), creatable: l.Creatable}
	}
	return out
}()

// deniedBy says whether a change at path of a document of kind is one of
// the arguments Talos denies on the line.
func (l live) deniedBy(kind string, path []string) bool {
	return under(l.denied, kind, path)
}

// locksOut says whether a change at path of a document of kind is one of
// lockOut.
func locksOut(kind string, path []string) bool { return under(lockOut, kind, path) }

func under(fs []field, kind string, path []string) bool {
	for _, x := range fs {
		if x.kind == kind && len(path) >= len(x.path) && slices.Equal(path[:len(x.path)], x.path) {
			return true
		}
	}
	return false
}

// liveFor is the list of the line of a Talos version tag; ok is false for a
// line the engine does not manage.
func liveFor(tag string) (live, bool) {
	major, minor, ok := intent.Line(tag)
	if !ok || major != 1 {
		return live{}, false
	}
	switch minor {
	case 13:
		return lines["1.13"], true
	case 14:
		return lines["1.14"], true
	}
	return live{}, false
}

// allows says whether path is under the line's allowed fields and under no
// refused one; only the tests ask it.
func (l live) allows(kind string, path []string) bool {
	return under(l.allow, kind, path) && !under(l.refuse, kind, path)
}
