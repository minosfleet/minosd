package apiserver

import (
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// handText is the intent's text, and handLayer its layer's: one sysctl.
const (
	handText  = "machine:\n  nodeLabels:\n    example.com/a: \"1\"\n"
	handLayer = "machine:\n  sysctls:\n    net.core.somaxconn: \"4631\"\n"
)

// handTargets are the ways a layer selects a machine.
var handTargets = map[string]func(h *chosenHub) string{
	"role":     func(*chosenHub) string { return `{"kind":"role","role":"worker"}` },
	"labels":   func(*chosenHub) string { return `{"kind":"labels","labels":{"pool":"a"}}` },
	"machine":  func(h *chosenHub) string { return `{"kind":"machine","machineId":"` + h.ids[1] + `"}` },
	"address":  func(*chosenHub) string { return `{"kind":"match","match":{"address":"10.5.0.3"}}` },
	"hostname": func(*chosenHub) string { return `{"kind":"match","match":{"hostname":"node-2"}}` },
}

func byKeys(name string) bool { return name == "address" || name == "hostname" }

// handHub is a hub with an intent at version 1, whose one layer
// selects the second machine in the named way.
func handHub(t *testing.T, name string) *chosenHub {
	t.Helper()
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	h.agentMatches(h.agentSays(true))
	h.handVersion(1)
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-1", ClusterID: "cl-1", Target: handTargets[name](h), Patches: handLayer, SavedByKind: "anonymous", Etag: "e"})
	})
	h.handMatched(name)
	return h
}

func (h *chosenHub) handVersion(version int64) {
	h.t.Helper()
	h.write(func(q store.Queries) error { return q.PutClusterIntent(h.ctx, h.settingsRow(handText, version)) })
}

// handMatched is the agent's word on the layer that selects by keys: they
// match the second machine.
func (h *chosenHub) handMatched(name string) {
	h.t.Helper()
	if !byKeys(name) {
		return
	}
	var set intentSet
	h.write(func(q store.Queries) (err error) { set, _, err = readIntentSet(h.ctx, q, "cl-1"); return err })
	said := matchedAt("10.5.0.3")
	said.Layer = "ly-1"
	if changed, err := h.said(&linkv1alpha1.ClusterIntent{Version: uint64(set.Version), Digest: set.digest}, said); err != nil || changed { //nolint:gosec // a version of the test
		h.t.Fatalf("the agent's word on the layer: changed %v, %v", changed, err)
	}
}

// handReport is what the agent says of the machine at a time: the layer's
// sysctl in the state, and the layers it counts as reached, which are role
// and label layers only. A path that matches is not named.
func (h *chosenHub) handReport(id string, state server.IntentPathState, reached []string, when time.Time) {
	h.t.Helper()
	h.handValues(id, state, reached, when, "")
}

// handValues is handReport with the digest of what the machine holds.
func (h *chosenHub) handValues(id string, state server.IntentPathState, reached []string, when time.Time, values string) {
	h.t.Helper()
	h.handSays(id, state, reached, when, values, nil)
}

// handMoved is handReport with the paths the agent says the machine changed.
func (h *chosenHub) handMoved(id string, state server.IntentPathState, reached []string, when time.Time, moved map[string]bool) {
	h.t.Helper()
	h.handSays(id, state, reached, when, "", moved)
}

func (h *chosenHub) handSays(id string, state server.IntentPathState, reached []string, when time.Time, values string, moved map[string]bool) {
	h.t.Helper()
	entries := []server.IntentPathResult{}
	if state != server.IntentMatches {
		entries = append(entries, server.IntentPathResult{Document: "v1alpha1", Path: `machine.sysctls."net.core.somaxconn"`, State: state, LayerId: ptr("ly-1")})
	}
	js, err := json.Marshal(entries)
	if err != nil {
		h.t.Fatal(err)
	}
	h.write(func(q store.Queries) error {
		set, _, err := readIntentSet(h.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		in := reportIn{clusterID: "cl-1", machineID: id, version: set.Version, digest: set.digest, talos: "v1.14.5", whole: true, reached: reached, values: values, moved: moved, unnamed: h.extra}
		_, _, err = writeReport(h.ctx, q, in, string(js), when)
		return err
	})
}

// A value changed by hand on a machine is never put back unasked: the first
// request over it is refused with overwritesChange, whichever way the layer that sets the value selects the
// machine. The console's read warns of it and names the path.
func TestAHandChangeAsksWhicheverWayItsLayerSelects(t *testing.T) {
	for name := range handTargets {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := handHub(t, name)
			id := h.ids[1]
			var reached []string
			if name == "role" || name == "labels" {
				reached = []string{"ly-1"}
			}
			h.handReport(id, server.IntentMatches, reached, h.clock.Add(-time.Minute))
			h.handReport(id, server.IntentDiffers, reached, h.clock)
			if got := h.needOf(1, id); !slices.Contains(got, server.ApplyWarningOverwritesChange) {
				t.Errorf("a request over a hand change asks for %v; want overwritesChange", got)
			}
			operator := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
			read, err := h.s.GetClusterIntent(operator, server.GetClusterIntentRequestObject{ClusterId: "cl-1"})
			if err != nil {
				t.Fatal(err)
			}
			r, ok := read.(server.GetClusterIntent200JSONResponse)
			if !ok || r.Body.ApplyWarnings == nil || len(*r.Body.ApplyWarnings) != 1 {
				t.Fatalf("the intent's read: %#v", read)
			}
			line := (*r.Body.ApplyWarnings)[0]
			if !slices.Contains(line.Warnings, server.ApplyWarningOverwritesChange) || !slices.ContainsFunc(line.Paths, func(p server.ApplyWarningPath) bool {
				return pathText(p.Path) == `machine.sysctls."net.core.somaxconn"` && slices.Contains(p.Warnings, server.ApplyWarningOverwritesChange)
			}) {
				t.Errorf("the intent's read warns %v of %v; want overwritesChange with its path", line.Warnings, line.Paths)
			}
		})
	}
}

// handNotCompared is the agent's word that it could not compare the
// machine: it restarts, or does not answer.
func (h *chosenHub) handNotCompared(id string) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		set, _, err := readIntentSet(h.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		_, _, err = writeReport(h.ctx, q, reportIn{clusterID: "cl-1", machineID: id, version: set.Version, digest: set.digest, notCompared: true, why: server.NotRead}, "", h.clock)
		if _, none := q.GetIntentReport(h.ctx, id); !errors.Is(none, store.ErrNotFound) {
			h.t.Errorf("a machine that was not compared has a report: %v", none)
		}
		return err
	})
}

// A machine that could not be compared for a while loses no mark: a change
// made by hand before it, or while it was silent, is asked for by the next
// comparison.
func TestAHandChangeOutlivesAMachineThatIsNotCompared(t *testing.T) {
	for _, name := range []string{"role", "machine"} {
		var reached []string
		if name == "role" {
			reached = []string{"ly-1"}
		}
		asks := func(t *testing.T, h *chosenHub, when string) {
			t.Helper()
			if got := h.needOf(1, h.ids[1]); !slices.Contains(got, server.ApplyWarningOverwritesChange) {
				t.Errorf("%s: a request asks for %v; want overwritesChange", when, got)
			}
		}
		t.Run(name+"/before", func(t *testing.T) {
			t.Parallel()
			h := handHub(t, name)
			h.handReport(h.ids[1], server.IntentMatches, reached, h.clock.Add(-time.Minute))
			h.handReport(h.ids[1], server.IntentDiffers, reached, h.clock)
			h.handNotCompared(h.ids[1])
			h.handNotCompared(h.ids[1])
			h.handReport(h.ids[1], server.IntentDiffers, reached, h.clock)
			asks(t, h, "compared again")
		})
		t.Run(name+"/meanwhile", func(t *testing.T) {
			t.Parallel()
			h := handHub(t, name)
			h.handReport(h.ids[1], server.IntentMatches, reached, h.clock.Add(-time.Minute))
			h.handNotCompared(h.ids[1])
			h.handReport(h.ids[1], server.IntentDiffers, reached, h.clock)
			asks(t, h, "compared again")
			// The change taken back: the comparison set aside is gone.
			h.handReport(h.ids[1], server.IntentMatches, reached, h.clock)
			if got := h.needOf(1, h.ids[1]); slices.Contains(got, server.ApplyWarningOverwritesChange) {
				t.Errorf("a change taken back is asked for: %v", got)
			}
		})
		t.Run(name+"/taken back meanwhile", func(t *testing.T) {
			t.Parallel()
			h := handHub(t, name)
			h.handReport(h.ids[1], server.IntentMatches, reached, h.clock.Add(-time.Minute))
			h.handReport(h.ids[1], server.IntentDiffers, reached, h.clock)
			h.handNotCompared(h.ids[1])
			h.handReport(h.ids[1], server.IntentMatches, reached, h.clock)
			if got := h.needOf(1, h.ids[1]); slices.Contains(got, server.ApplyWarningOverwritesChange) {
				t.Errorf("a change taken back while the machine was not compared is asked for: %v", got)
			}
		})
	}
}

// A value changed again where the machine differed already, as after a save
// that is not applied yet, is a hand change like the first: the states of
// the paths stay, and the digest of the values says it. Another key's
// digest says nothing.
func TestAValueChangedAgainAsks(t *testing.T) {
	const key, other = "0123456789abcdef:", "fedcba9876543210:"
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for what, c := range map[string]struct {
		before, now string
		fails       bool
		want        bool
	}{
		"the same values":               {key + a, key + a, false, false},
		"another value":                 {key + a, key + b, false, true},
		"another value after a failure": {key + a, key + b, true, true},
		"the digest of another key":     {key + a, other + b, false, false},
		"no digest before":              {"", key + b, false, false},
		"no digest now":                 {key + a, "", false, false},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			h := handHub(t, "role")
			reached := []string{"ly-1"}
			h.handReport(h.ids[1], server.IntentMatches, reached, h.clock.Add(-3*time.Minute))
			h.handVersion(2)
			h.handValues(h.ids[1], server.IntentDiffers, reached, h.clock.Add(-2*time.Minute), c.before)
			if h.handMarked(h.ids[1]) {
				t.Fatal("a difference of the save itself is marked")
			}
			if c.fails {
				h.handNotCompared(h.ids[1])
			}
			h.handValues(h.ids[1], server.IntentDiffers, reached, h.clock.Add(-time.Minute), c.now)
			if got := h.handMarked(h.ids[1]); got != c.want {
				t.Errorf("marked as changed on the machine: %v, want %v", got, c.want)
			}
			// The mark stays while the values do, and a request asks.
			h.handValues(h.ids[1], server.IntentDiffers, reached, h.clock, c.now)
			if got := slices.Contains(h.needOf(2, h.ids[1]), server.ApplyWarningOverwritesChange); got != c.want {
				t.Errorf("a request over the machine's values asks for overwritesChange: %v, want %v", got, c.want)
			}
		})
	}
}

// handMarked says whether the kept report of the machine marks a path as
// changed on it.
func (h *chosenHub) handMarked(id string) (marked bool) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		rows, err := q.ListIntentReports(h.ctx, "cl-1")
		for _, r := range rows {
			marked = marked || r.MachineID == id && strings.Contains(r.Paths, `"changedOnMachine":true`)
		}
		return err
	})
	return marked
}

// A comparison whose digest the agent could not make leaves the last one to
// hold the next against, and a save between two comparisons hides no
// change; an apply that ran between them may have written the other value.
// Differences the report could not name are told by no digest.
func TestAValueChangedAgainIsSeenAcrossAGap(t *testing.T) {
	const key = "0123456789abcdef:"
	a, b := key+strings.Repeat("a", 64), key+strings.Repeat("b", 64)
	for what, c := range map[string]struct {
		between func(h *chosenHub, say func(values string))
		want    bool
	}{
		"no digest once":        {func(_ *chosenHub, say func(string)) { say("") }, true},
		"differences not named": {func(h *chosenHub, say func(string)) { h.extra = 1; say(a) }, false},
		"a save":                {func(h *chosenHub, _ func(string)) { h.handVersion(3) }, true},
		"a save after an apply that ran": {func(h *chosenHub, _ func(string)) {
			h.ranApply(h.clock.Add(-time.Minute))
			h.handVersion(3)
		}, false},
		"a save after an apply before the last comparison": {func(h *chosenHub, _ func(string)) {
			h.ranApply(h.clock.Add(-time.Hour))
			h.handVersion(3)
		}, true},
	} {
		t.Run(what, func(t *testing.T) {
			t.Parallel()
			h := handHub(t, "role")
			say := func(values string) {
				h.handValues(h.ids[1], server.IntentDiffers, []string{"ly-1"}, h.clock.Add(-2*time.Minute), values)
			}
			h.handVersion(2)
			say(a)
			c.between(h, say)
			say(b)
			if got := h.handMarked(h.ids[1]); got != c.want {
				t.Errorf("marked as changed on the machine: %v, want %v", got, c.want)
			}
		})
	}
}

// ranApply keeps a request that ended at the time.
func (h *chosenHub) ranApply(ended time.Time) {
	h.t.Helper()
	h.write(func(q store.Queries) error {
		at := sql.NullInt64{Int64: store.Micros(ended), Valid: true}
		return q.InsertApplyRequest(h.ctx, store.ApplyRequest{ID: "ar-ran", ClusterID: "cl-1", IntentVersion: 2, IntentDigest: "d", State: "done",
			RequestedByKind: "anonymous", CreatedAt: at.Int64, UpdatedAt: at.Int64, SentAt: at, StartedAt: at, EndedAt: at, Machines: "[]"})
	})
}

// The digests of two comparisons speak of the same places only when they
// name the same differences, each in the same state.
func TestTheSameDifferences(t *testing.T) {
	path := func(name string, state server.IntentPathState) server.IntentPathResult {
		return server.IntentPathResult{Document: "v1alpha1", Path: name, State: state}
	}
	js := func(es ...server.IntentPathResult) string { return mustJSON(es) }
	x, y, m := path("x", server.IntentDiffers), path("y", server.IntentAbsent), path("m", server.IntentMatches)
	for what, c := range map[string]struct {
		now, before string
		want        bool
	}{
		"the same two":     {js(x, m, y), js(y, x), true},
		"one more now":     {js(x, y), js(x), false},
		"one less now":     {js(x), js(x, y), false},
		"another state":    {js(x), js(path("x", server.IntentAbsent)), false},
		"nothing differs":  {js(m), js(m), false},
		"an unread report": {js(x), "not json", false},
		"no report before": {js(x), "", false},
	} {
		if got := sameDifferences(c.now, c.before); got != c.want {
			t.Errorf("%s: %v, want %v", what, got, c.want)
		}
	}
	every := func(server.IntentPathResult) bool { return true }
	got, marked, err := markPaths(js(x, m, y), every)
	if err != nil || !marked || strings.Count(got, `"changedOnMachine":true`) != 2 {
		t.Errorf("marked: %v %v %s", marked, err, got)
	}
	if again, marked, err := markPaths(got, every); err != nil || marked || again != got {
		t.Errorf("marked twice: %v %v %s", marked, err, again)
	}
}

// Nor does it make a mark: a label layer that began to reach the machine
// while it could not be compared is not the machine's doing.
func TestALayerThatArrivesWhileAMachineIsNotComparedIsNoHandChange(t *testing.T) {
	h := handHub(t, "labels")
	h.handReport(h.ids[1], server.IntentMatches, nil, h.clock.Add(-time.Minute))
	h.handNotCompared(h.ids[1])
	h.handReport(h.ids[1], server.IntentDiffers, []string{"ly-1"}, h.clock)
	if got := h.needOf(1, h.ids[1]); slices.Contains(got, server.ApplyWarningOverwritesChange) {
		t.Errorf("a layer that has just arrived asks for %v", got)
	}
}

// What a save brings is not the machine's doing: the first apply of a new
// layer does not ask, whichever way it selects.
func TestANewLayersFirstApplyIsNoHandChange(t *testing.T) {
	for _, name := range []string{"role", "machine", "address"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := handHub(t, name)
			id := h.ids[1]
			h.handReport(id, server.IntentMatches, nil, h.clock.Add(-time.Minute))
			h.handVersion(2)
			h.handMatched(name)
			var reached []string
			if name == "role" {
				reached = []string{"ly-1"}
			}
			h.handReport(id, server.IntentDiffers, reached, h.clock)
			if got := h.needOf(2, id); slices.Contains(got, server.ApplyWarningOverwritesChange) {
				t.Errorf("the first apply of a new layer asks for %v", got)
			}
		})
	}
}
