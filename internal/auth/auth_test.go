package auth

import (
	"github.com/minosfleet/minosd/internal/store"
	"os"
	"regexp"
	"slices"
	"testing"
)

// TestEveryOperationHasARule: the permission table and the contract name the
// same operations. An operation without a rule would be refused for
// everyone; a rule without an operation is a rule nobody reads.
func TestEveryOperationHasARule(t *testing.T) {
	contract, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var inContract []string
	for _, m := range regexp.MustCompile(`(?m)^      operationId: (\w+)$`).FindAllSubmatch(contract, -1) {
		inContract = append(inContract, string(m[1]))
	}
	if len(inContract) < 30 {
		t.Fatalf("only %d operations found in the contract: the test does not read it right", len(inContract))
	}
	slices.Sort(inContract)
	known := Operations()
	slices.Sort(known)
	if !slices.Equal(inContract, known) {
		for _, id := range inContract {
			if !slices.Contains(known, id) {
				t.Errorf("operation %s of the contract has no rule: nobody may call it", id)
			}
		}
		for _, id := range known {
			if !slices.Contains(inContract, id) {
				t.Errorf("the rule for %s names no operation of the contract", id)
			}
		}
	}
	// Only who am I is about the caller alone; any other operation that
	// needed no role would be a hole in the table.
	for id, r := range rules {
		if r.where == ofCaller && id != "getMe" {
			t.Errorf("%s needs no role: only getMe may be about the caller alone", id)
		}
	}
	for id, r := range rules {
		// A rule about the caller alone asks for no role; every other one
		// asks for a role on something.
		aboutCaller := r.where == ofCaller && r.role == NoRole && r.param == "" && !r.personOnly && !r.open
		if r.open {
			if r != (rule{open: true}) {
				t.Errorf("the open rule for %s says more than that it is open: %+v", id, r)
			}
			continue
		}
		if !aboutCaller && (r.role < Viewer || r.role > Admin || r.where < onCluster || r.where > anywhere || (r.where == onCluster) != (r.param != "")) {
			t.Errorf("the rule for %s is not one Allowed understands: %+v", id, r)
		}
	}
}

// TestOpenRulesAreTheContractsOpenOperations: an operation is let through
// without a principal only when the contract takes no credential for it, and
// every such operation has an open rule. An open rule on an operation that
// demands a credential would not open it (the credential is still checked
// before), but it would let any credential call it whatever it is granted.
func TestOpenRulesAreTheContractsOpenOperations(t *testing.T) {
	contract, err := os.ReadFile("../../api/openapi.yaml")
	if err != nil {
		t.Fatal(err)
	}
	// An operation's own security comes after its operationId; the
	// document's own is at the top level and names the two schemes.
	var open []string
	for _, m := range regexp.MustCompile(`(?ms)^      operationId: (\w+)$(.*?)(?:^  /|^    [a-z]+:$|\z)`).FindAllSubmatch(contract, -1) {
		if regexp.MustCompile(`(?m)^      security:\n        - \{\}\n|^      security: \[\]`).Match(m[2]) {
			open = append(open, string(m[1]))
		}
	}
	var rulesOpen []string
	for id, r := range rules {
		if r.open {
			rulesOpen = append(rulesOpen, id)
		}
	}
	slices.Sort(open)
	slices.Sort(rulesOpen)
	if len(open) == 0 || !slices.Equal(open, rulesOpen) {
		t.Errorf("the contract leaves %v without a credential, the permission table lets %v through without a principal", open, rulesOpen)
	}
}

// TestAllowedRefusesWhatItCannotDecide: no principal, an operation without a
// rule, a path without the cluster it should name.
func TestAllowedRefusesWhatItCannotDecide(t *testing.T) {
	admin := &Principal{Kind: KindUser, UserID: "us-1", Grants: []Grant{{Role: Admin, Fleet: true}}}
	cluster := func(string) string { return "cl-1" }
	none := func(string) string { return "" }
	for name, c := range map[string]struct {
		p    *Principal
		op   string
		path func(string) string
	}{
		"no principal":                  {nil, "listClusters", cluster},
		"an operation without a rule":   {admin, "applyConfiguration", cluster},
		"an empty operation":            {admin, "", cluster},
		"a path that names no cluster":  {admin, "getCluster", none},
		"the Go name of an operation":   {admin, "ListClusters", cluster},
		"a principal without any grant": {&Principal{Kind: KindUser, UserID: "us-2"}, "listClusters", cluster},
	} {
		if ok, reason := Allowed(c.p, c.op, c.path); ok || reason == "" {
			t.Errorf("%s: allowed %v, reason %q", name, ok, reason)
		}
	}
	if ok, _ := Allowed(admin, "getCluster", cluster); !ok {
		t.Error("a fleet admin may not read a cluster")
	}
	// A token is never a person, whatever it is granted.
	token := &Principal{Kind: KindToken, UserID: "us-1", TokenID: "tk-1", Grants: admin.Grants}
	if ok, _ := Allowed(token, "createToken", cluster); ok {
		t.Error("a token may create a token")
	}
	if ok, _ := Allowed(admin, "createToken", cluster); !ok {
		t.Error("a person may not create a token")
	}
}

// A token limited to a description calls only the description's
// operations of its cluster, whatever its role allows; every other
// operation of the table is refused, and an unknown limit refuses all.
func TestALimitedTokenCallsOnlyTheDescriptionsOperations(t *testing.T) {
	grants := []Grant{{Role: Operator, Clusters: []string{"cl-1"}}}
	limited := &Principal{Kind: KindToken, UserID: "us-1", TokenID: "tk-1", Grants: grants, Limit: store.TokenLimitDescription}
	whole := &Principal{Kind: KindToken, UserID: "us-1", TokenID: "tk-2", Grants: grants}
	on := func(id string) func(string) string { return func(string) string { return id } }
	// The list is written here, not read from the code it checks.
	want := map[string]bool{"getMe": true, "getCluster": true, "getClusterIntent": true, "getClusterDescription": true,
		"getClusterDescriptionExport": true, "checkClusterDescription": true, "createClusterDescription": true, "replaceClusterDescription": true, "getClusterLead": true,
		// Open to anyone, with no credential at all.
		"exchangeLoginCode": true}
	for _, op := range Operations() {
		got, _ := Allowed(limited, op, on("cl-1"))
		if want[op] {
			if !got {
				t.Errorf("%s: refused to a token limited to the description", op)
			}
			continue
		}
		if got {
			t.Errorf("%s: allowed to a token limited to the description", op)
		}
	}
	for _, op := range []string{"createApplyRequest", "deleteClusterDescription", "replaceClusterIntent", "createUpgradeRequest"} {
		if ok, _ := Allowed(whole, op, on("cl-1")); !ok {
			t.Errorf("%s: refused to the same token without a limit", op)
		}
	}
	if ok, _ := Allowed(limited, "replaceClusterDescription", on("cl-2")); ok {
		t.Error("a token limited to one cluster's description wrote another's")
	}
	odd := *limited
	odd.Limit = "everything"
	if ok, _ := Allowed(&odd, "getCluster", on("cl-1")); ok {
		t.Error("a limit the hub does not know allowed a call")
	}
}

func TestParseGrantRefusesWhatItDoesNotKnow(t *testing.T) {
	for name, c := range map[string]struct {
		role, scope string
		clusters    []string
	}{
		"an unknown role":           {"owner", "fleet", nil},
		"an empty role":             {"", "fleet", nil},
		"a role in capitals":        {"Admin", "fleet", nil},
		"an unknown scope":          {"viewer", "world", nil},
		"fleet with clusters":       {"viewer", "fleet", []string{"cl-1"}},
		"clusters without clusters": {"viewer", "clusters", nil},
	} {
		if g, ok := ParseGrant(c.role, c.scope, c.clusters); ok {
			t.Errorf("%s gives the grant %+v", name, g)
		}
	}
	if g, ok := ParseGrant("operator", "clusters", []string{"cl-1"}); !ok || g.Role != Operator || g.Fleet || len(g.Clusters) != 1 {
		t.Errorf("a good grant: %+v, %v", g, ok)
	}
}

// TestIntersect: what a token allows is what both it and its creator are
// granted, never more than either.
func TestIntersect(t *testing.T) {
	fleet := func(r Role) Grant { return Grant{Role: r, Fleet: true} }
	on := func(r Role, ids ...string) Grant { return Grant{Role: r, Clusters: ids} }
	for name, c := range map[string]struct {
		a, b Grant
		want *Grant
	}{
		"the lower role wins":            {fleet(Admin), fleet(Viewer), ptrTo(fleet(Viewer))},
		"fleet and clusters is clusters": {fleet(Admin), on(Operator, "a", "b"), ptrTo(on(Operator, "a", "b"))},
		"clusters and fleet is clusters": {on(Viewer, "a"), fleet(Admin), ptrTo(on(Viewer, "a"))},
		"only the clusters in both":      {on(Admin, "a", "b"), on(Admin, "b", "c"), ptrTo(on(Admin, "b"))},
		"no cluster in both is nothing":  {on(Admin, "a"), on(Admin, "b"), nil},
		"no role is nothing":             {fleet(Admin), Grant{Fleet: true}, nil},
	} {
		got, ok := intersect(c.a, c.b)
		switch {
		case c.want == nil && ok:
			t.Errorf("%s: got %+v", name, got)
		case c.want != nil && (!ok || got.Role != c.want.Role || got.Fleet != c.want.Fleet || !slices.Equal(got.Clusters, c.want.Clusters)):
			t.Errorf("%s: got %+v, %v; want %+v", name, got, ok, *c.want)
		}
	}
	p := &Principal{Grants: []Grant{on(Operator, "a", "b"), fleet(Viewer)}}
	for name, c := range map[string]struct {
		g    Grant
		want bool
	}{
		"its own role on its clusters":  {on(Operator, "a", "b"), true},
		"a lower role on one of them":   {on(Viewer, "a"), true},
		"viewer on the fleet":           {fleet(Viewer), true},
		"viewer on any cluster":         {on(Viewer, "z"), true},
		"operator on the fleet":         {fleet(Operator), false},
		"operator on a cluster not its": {on(Operator, "a", "z"), false},
		"admin on its cluster":          {on(Admin, "a"), false},
		"a grant without a role":        {Grant{Fleet: true}, false},
		"a grant on no cluster":         {Grant{Role: Viewer}, false},
	} {
		if got := p.Covers(c.g); got != c.want {
			t.Errorf("covers %s: %v, want %v", name, got, c.want)
		}
	}
	var nobody *Principal
	if nobody.RoleOn("a") != NoRole || nobody.FleetRole() != NoRole || nobody.AnyRole() != NoRole || nobody.Covers(fleet(Viewer)) {
		t.Error("no principal has a role")
	}
}

func ptrTo[T any](v T) *T { return &v }

func TestIssuedValues(t *testing.T) {
	value, hash := NewSecret(TokenPrefix)
	other, _ := NewSecret(TokenPrefix)
	if value == other || hash != HashSecret(value) || len(hash) != 64 || !wellFormed(value, TokenPrefix) {
		t.Errorf("issued values: %d and %d bytes, hash %d", len(value), len(other), len(hash))
	}
	for name, v := range map[string]string{
		"another prefix": "minosd_join_" + value[len(TokenPrefix):],
		"cut short":      value[:len(value)-1],
		"one too long":   value + "A",
		"not base64url":  value[:len(value)-1] + "=",
		"empty":          "",
		"the prefix":     TokenPrefix,
	} {
		if wellFormed(v, TokenPrefix) {
			t.Errorf("%s has the form of a token", name)
		}
	}
}
