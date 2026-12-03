package apiserver

import (
	"database/sql"
	"maps"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/store"
)

// The store takes the states and reasons of an upgrade request the
// contract names, and no other: the CHECK of the newest migration that
// writes each.
func TestTheStoresUpgradeWordsAreTheContracts(t *testing.T) {
	gen, err := os.ReadFile("../../api/server/server.gen.go")
	if err != nil {
		t.Fatal(err)
	}
	words := func(typ string) map[string]bool {
		out := map[string]bool{}
		for _, m := range regexp.MustCompile(` `+typ+` = "([A-Za-z]+)"`).FindAllStringSubmatch(string(gen), -1) {
			out[m[1]] = true
		}
		return out
	}
	for _, d := range []string{"sqlite", "postgres"} {
		for typ, c := range map[string]struct{ file, re string }{
			"UpgradeRequestState":  {"00027_upgrade_requests.sql", `state +TEXT NOT NULL CHECK \(state IN \(([^)]*)\)\)`},
			"UpgradeRequestReason": {"00028_upgrade_link.sql", `CHECK \(reason IN \(([^)]*)\)\)`},
		} {
			text, err := os.ReadFile("../../store/" + d + "/migrations/" + c.file)
			if err != nil {
				t.Fatal(err)
			}
			m := regexp.MustCompile(c.re).FindSubmatch(text)
			if m == nil {
				t.Fatalf("%s: no CHECK of %s", d, typ)
			}
			got := map[string]bool{}
			for _, v := range strings.Split(string(m[1]), ",") {
				got[strings.Trim(strings.TrimSpace(v), "'")] = true
			}
			if want := words(typ); len(want) == 0 || !maps.Equal(got, want) {
				t.Errorf("%s: the store's %s %v are not the contract's %v", d, typ, got, want)
			}
		}
	}
	// The agent's ends are reasons of the contract.
	for w := range agentUpgradeEnds {
		if w != "" && !words("UpgradeRequestReason")[w] {
			t.Errorf("the agent's end %s is not a reason of the contract", w)
		}
	}
}

// A read shows at once the end a request came to by waiting: pending past
// its bound, notTaken; given and unheard past its bound, agentLost; each
// at the moment its bound ran out. Before the bound, as it is.
func TestAReadShowsTheEndOfARequestThatWaited(t *testing.T) {
	created := time.Date(2026, 12, 4, 10, 0, 0, 0, time.UTC)
	row := func(state string, heard time.Time) store.UpgradeRequest {
		r := store.UpgradeRequest{ID: "up-000000000000000000000001", ClusterID: "cl-1", Kind: "talos", ToVersion: "v1.14.7", State: state,
			RequestedByKind: "anonymous", CreatedAt: store.Micros(created), UpdatedAt: store.Micros(created), Machines: "[]"}
		if !heard.IsZero() {
			r.SentAt = sql.NullInt64{Int64: store.Micros(created), Valid: true}
			r.HeardAt = sql.NullInt64{Int64: store.Micros(heard), Valid: true}
		}
		return r
	}
	heard := created.Add(5 * time.Minute)
	for name, c := range map[string]struct {
		r      store.UpgradeRequest
		at     time.Time
		state  server.UpgradeRequestState
		reason server.UpgradeRequestReason
		ended  time.Time
	}{
		"pending, before":  {row("pending", time.Time{}), created.Add(UpgradeNotTaken - time.Microsecond), server.UpgradePending, "", time.Time{}},
		"pending, after":   {row("pending", time.Time{}), created.Add(time.Hour), server.UpgradeFailed, server.UpgradeReasonNotTaken, created.Add(UpgradeNotTaken)},
		"running, before":  {row("running", heard), heard.Add(ApplyLost - time.Microsecond), server.UpgradeRunning, "", time.Time{}},
		"running, after":   {row("running", heard), heard.Add(time.Hour), server.UpgradeFailed, server.UpgradeReasonAgentLost, heard.Add(ApplyLost)},
		"paused, after":    {row("paused", heard), heard.Add(ApplyLost), server.UpgradeFailed, server.UpgradeReasonAgentLost, heard.Add(ApplyLost)},
		"sent, after":      {row("sent", created), created.Add(ApplyLost), server.UpgradeFailed, server.UpgradeReasonAgentLost, created.Add(ApplyLost)},
		"done, much later": {row("done", heard), heard.Add(48 * time.Hour), server.UpgradeDone, "", time.Time{}},
	} {
		v, err := upgradeView(c.r, c.at, UpgradeNotTaken, ApplyLost, nil)
		if err != nil {
			t.Fatal(err)
		}
		switch {
		case v.State != c.state:
			t.Errorf("%s: state %s, want %s", name, v.State, c.state)
		case c.reason == "" && v.Reason != nil:
			t.Errorf("%s: a reason %s", name, *v.Reason)
		case c.reason != "" && (v.Reason == nil || *v.Reason != c.reason):
			t.Errorf("%s: reason %v, want %s", name, v.Reason, c.reason)
		case !c.ended.IsZero() && (v.EndedAt == nil || !v.EndedAt.Equal(c.ended)):
			t.Errorf("%s: ended %v, want %v", name, v.EndedAt, c.ended)
		}
	}
}
