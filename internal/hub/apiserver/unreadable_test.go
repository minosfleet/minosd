package apiserver

import (
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/auth"
)

// TestUnreadableProblemNamesAFewAndCountsTheRest: the answer about bindings
// that cannot be read names the first three by id and part and counts the
// rest; an id that does not have the shape of one is quoted and cut, so that
// a damaged row cannot put what it likes into the answer.
func TestUnreadableProblemNamesAFewAndCountsTheRest(t *testing.T) {
	long := strings.Repeat("x", 200)
	found := []*unreadableBinding{
		{id: "rb-a", part: auth.PartClusterIDs},
		{id: "rb\n\"b", part: auth.PartClusterLabels},
		{id: long, part: auth.PartRole, newer: true},
		{id: "rb-d", part: auth.PartScope, newer: true},
		{id: "rb-e", part: auth.PartClusterLabels, newer: true},
	}
	p := unreadableProblem(found, true)
	if p.Status != 500 || p.Detail == nil {
		t.Fatalf("problem: %+v", p)
	}
	d := *p.Detail
	for _, want := range []string{
		"5 role assignments can't be read and grant nothing: ",
		"rb-a (clusterIds)",
		`"rb\n\"b" (clusterLabels)`,
		`"` + strings.Repeat("x", 64) + `"... (role)`,
		"and 2 more, named in the minosd log",
		"the list fails rather than leave any out",
		"; remove each whose role and scope this hub knows with DELETE /api/v1alpha1/role-bindings/{id}",
		"; one whose role or scope this hub does not know may have been written by a newer hub version on the same database: remove it with DELETE /api/v1alpha1/role-bindings/{id} only if no newer hub uses this database, otherwise upgrade this hub",
	} {
		if !strings.Contains(d, want) {
			t.Errorf("the answer does not say %q: %s", want, d)
		}
	}
	for _, not := range []string{"rb-d", "rb-e", strings.Repeat("x", 65), "\n"} {
		if strings.Contains(d, not) {
			t.Errorf("the answer says %q: %s", not, d)
		}
	}

	one := *unreadableProblem(found[:1], false).Detail
	if want := "role assignment rb-a (clusterIds) can't be read and grants nothing; remove it with DELETE /api/v1alpha1/role-bindings/{id}"; one != want {
		t.Errorf("one binding:\n got %s\nwant %s", one, want)
	}
	// A binding a newer hub may have written is not to be removed plainly.
	newer := *unreadableProblem(found[3:4], false).Detail
	if want := "role assignment rb-d (scope) can't be read and grants nothing; its role or scope is not one this hub knows, so it may have been written by a newer hub version on the same database: remove it with DELETE /api/v1alpha1/role-bindings/{id} only if no newer hub uses this database, otherwise upgrade this hub"; newer != want {
		t.Errorf("one binding of a newer hub:\n got %s\nwant %s", newer, want)
	}
	// A row whose labels are named first but whose scope this hub does not
	// know keeps the care: it is decided from the row, not the part.
	if d := *unreadableProblem(found[4:5], false).Detail; !strings.Contains(d, "rb-e (clusterLabels)") || !strings.Contains(d, "only if no newer hub uses this database") || strings.Contains(d, "; remove it with DELETE") {
		t.Errorf("one binding of a newer hub named by its labels: %s", d)
	}
	// Only damaged rows: no word of a newer hub.
	if d := *unreadableProblem(found[:2], true).Detail; strings.Contains(d, "newer") || !strings.Contains(d, "remove each whose role and scope this hub knows") {
		t.Errorf("two damaged bindings: %s", d)
	}
	// Only rows of a newer hub: no plain removal.
	if d := *unreadableProblem(found[3:], true).Detail; strings.Contains(d, "remove each whose") || !strings.Contains(d, "only if no newer hub uses this database") {
		t.Errorf("two bindings of a newer hub: %s", d)
	}
}
