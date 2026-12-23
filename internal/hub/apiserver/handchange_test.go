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
	core "github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// handForms are the forms of an intent, each with a text of its own and a
// layer's text that sets one sysctl.
var handForms = map[server.IntentForm]struct{ text, layer string }{
	server.IntentFormPatches:  {"machine:\n  nodeLabels:\n    example.com/a: \"1\"\n", "machine:\n  sysctls:\n    net.core.somaxconn: \"4631\"\n"},
	server.IntentFormSettings: {"machine:\n  nodeLabels:\n    example.com/a: \"1\"\n", "machine:\n  sysctls:\n    net.core.somaxconn: \"4631\"\n"},
	server.IntentFormWhole: {"version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n",
		"version: v1alpha1\nmachine:\n  sysctls:\n    net.core.somaxconn: \"4631\"\n"},
}

// handTargets are the ways a layer selects a machine. An intent of the whole
// form takes no layer by keys (layerProblem).
var handTargets = map[string]func(h *chosenHub) string{
	"role":     func(*chosenHub) string { return `{"kind":"role","role":"worker"}` },
	"labels":   func(*chosenHub) string { return `{"kind":"labels","labels":{"pool":"a"}}` },
	"machine":  func(h *chosenHub) string { return `{"kind":"machine","machineId":"` + h.ids[1] + `"}` },
	"address":  func(*chosenHub) string { return `{"kind":"match","match":{"address":"10.5.0.3"}}` },
	"hostname": func(*chosenHub) string { return `{"kind":"match","match":{"hostname":"node-2"}}` },
}

func byKeys(name string) bool { return name == "address" || name == "hostname" }

// handHub is a hub with an intent of the form at version 1, whose one layer
// selects the second machine in the named way.
func handHub(t *testing.T, form server.IntentForm, name string) *chosenHub {
	t.Helper()
	h := newChosenHub(t, true, "10.5.0.2", "10.5.0.3")
	epoch := h.agentSays(true)
	h.write(func(q store.Queries) error {
		if _, err := q.SetClusterAgentIntentWhole(h.ctx, "cl-1", epoch); err != nil {
			return err
		}
		_, err := q.SetClusterAgentIntentSettings(h.ctx, "cl-1", epoch)
		return err
	})
	h.agentMatches(epoch)
	h.handVersion(form, 1)
	h.write(func(q store.Queries) error {
		return q.PutIntentLayer(h.ctx, store.IntentLayer{ID: "ly-1", ClusterID: "cl-1", Target: handTargets[name](h), Patches: handForms[form].layer, SavedByKind: "anonymous", Etag: "e"})
	})
	h.handMatched(name)
	return h
}

func (h *chosenHub) handVersion(form server.IntentForm, version int64) {
	h.t.Helper()
	text := handForms[form].text
	in := store.ClusterIntent{ClusterID: "cl-1", ID: "in-1", Patches: text, Version: version, Digest: core.Digest(text), Form: string(form), SavedByKind: "anonymous", Etag: "e2"}
	if form != server.IntentFormPatches {
		in.MachineIds = h.covers()
	}
	if form == server.IntentFormSettings {
		in.Contract = "1.14"
	}
	h.write(func(q store.Queries) error { return q.PutClusterIntent(h.ctx, in) })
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
// and label layers only (compare.Render). A path that matches is named in
// the patches form alone.
func (h *chosenHub) handReport(form server.IntentForm, id string, state server.IntentPathState, reached []string, when time.Time) {
	h.t.Helper()
	h.handValues(form, id, state, reached, when, "")
}

// handValues is handReport with the digest of what the machine holds.
func (h *chosenHub) handValues(form server.IntentForm, id string, state server.IntentPathState, reached []string, when time.Time, values string) {
	h.t.Helper()
	h.handSays(form, id, state, reached, when, values, nil)
}

// handMoved is handReport with the paths the agent says the machine changed.
func (h *chosenHub) handMoved(form server.IntentForm, id string, state server.IntentPathState, reached []string, when time.Time, moved map[string]bool) {
	h.t.Helper()
	h.handSays(form, id, state, reached, when, "", moved)
}

func (h *chosenHub) handSays(form server.IntentForm, id string, state server.IntentPathState, reached []string, when time.Time, values string, moved map[string]bool) {
	h.t.Helper()
	entries := []server.IntentPathResult{}
	if state != server.IntentMatches || form == server.IntentFormPatches {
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
		in := reportIn{clusterID: "cl-1", machineID: id, version: set.Version, digest: set.digest, talos: "v1.14.5", whole: form != server.IntentFormPatches, values: values, moved: moved, unnamed: h.extra}
		if in.whole {
			in.reached = reached
		}
		_, _, err = writeReport(h.ctx, q, in, string(js), when)
		return err
	})
}

// A value changed by hand on a machine is never put back unasked: the first
// request over it is refused with overwritesChange, in every form of the
// intent and whichever way the layer that sets the value selects the
// machine. The console's read warns of it and names the path.
func TestAHandChangeAsksWhicheverWayItsLayerSelects(t *testing.T) {
	for form := range handForms {
		for name := range handTargets {
			if form == server.IntentFormWhole && byKeys(name) {
				continue
			}
			t.Run(string(form)+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := handHub(t, form, name)
				id := h.ids[1]
				var reached []string
				if name == "role" || name == "labels" {
					reached = []string{"ly-1"}
				}
				h.handReport(form, id, server.IntentMatches, reached, h.clock.Add(-time.Minute))
				h.handReport(form, id, server.IntentDiffers, reached, h.clock)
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
// comparison, and by a request of patches made before that one.
func TestAHandChangeOutlivesAMachineThatIsNotCompared(t *testing.T) {
	for form := range handForms {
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
			t.Run(string(form)+"/"+name+"/before", func(t *testing.T) {
				t.Parallel()
				h := handHub(t, form, name)
				h.handReport(form, h.ids[1], server.IntentMatches, reached, h.clock.Add(-time.Minute))
				h.handReport(form, h.ids[1], server.IntentDiffers, reached, h.clock)
				h.handNotCompared(h.ids[1])
				h.handNotCompared(h.ids[1])
				if form == server.IntentFormPatches {
					asks(t, h, "not compared yet")
				}
				h.handReport(form, h.ids[1], server.IntentDiffers, reached, h.clock)
				asks(t, h, "compared again")
			})
			t.Run(string(form)+"/"+name+"/meanwhile", func(t *testing.T) {
				t.Parallel()
				h := handHub(t, form, name)
				h.handReport(form, h.ids[1], server.IntentMatches, reached, h.clock.Add(-time.Minute))
				h.handNotCompared(h.ids[1])
				h.handReport(form, h.ids[1], server.IntentDiffers, reached, h.clock)
				asks(t, h, "compared again")
				// The change taken back: the comparison set aside is gone.
				h.handReport(form, h.ids[1], server.IntentMatches, reached, h.clock)
				if got := h.needOf(1, h.ids[1]); slices.Contains(got, server.ApplyWarningOverwritesChange) {
					t.Errorf("a change taken back is asked for: %v", got)
				}
			})
			t.Run(string(form)+"/"+name+"/taken back meanwhile", func(t *testing.T) {
				t.Parallel()
				h := handHub(t, form, name)
				h.handReport(form, h.ids[1], server.IntentMatches, reached, h.clock.Add(-time.Minute))
				h.handReport(form, h.ids[1], server.IntentDiffers, reached, h.clock)
				h.handNotCompared(h.ids[1])
				h.handReport(form, h.ids[1], server.IntentMatches, reached, h.clock)
				if got := h.needOf(1, h.ids[1]); slices.Contains(got, server.ApplyWarningOverwritesChange) {
					t.Errorf("a change taken back while the machine was not compared is asked for: %v", got)
				}
			})
		}
	}
}

// A value changed again where the machine differed already, as after a save
// that is not applied yet, is a hand change like the first: the states of
// the paths stay, and the digest of the values says it. Another key's
// digest says nothing.
func TestAValueChangedAgainAsks(t *testing.T) {
	const key, other = "0123456789abcdef:", "fedcba9876543210:"
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	for form := range handForms {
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
			t.Run(string(form)+"/"+what, func(t *testing.T) {
				t.Parallel()
				h := handHub(t, form, "role")
				reached := []string{"ly-1"}
				h.handReport(form, h.ids[1], server.IntentMatches, reached, h.clock.Add(-3*time.Minute))
				h.handVersion(form, 2)
				h.handValues(form, h.ids[1], server.IntentDiffers, reached, h.clock.Add(-2*time.Minute), c.before)
				if h.handMarked(h.ids[1]) {
					t.Fatal("a difference of the save itself is marked")
				}
				if c.fails {
					h.handNotCompared(h.ids[1])
				}
				h.handValues(form, h.ids[1], server.IntentDiffers, reached, h.clock.Add(-time.Minute), c.now)
				if got := h.handMarked(h.ids[1]); got != c.want {
					t.Errorf("marked as changed on the machine: %v, want %v", got, c.want)
				}
				// The mark stays while the values do, and a request asks.
				h.handValues(form, h.ids[1], server.IntentDiffers, reached, h.clock, c.now)
				if got := slices.Contains(h.needOf(2, h.ids[1]), server.ApplyWarningOverwritesChange); got != c.want {
					t.Errorf("a request over the machine's values asks for overwritesChange: %v, want %v", got, c.want)
				}
			})
		}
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
	for form := range handForms {
		for what, c := range map[string]struct {
			between func(h *chosenHub, say func(values string))
			want    bool
		}{
			"no digest once":        {func(_ *chosenHub, say func(string)) { say("") }, true},
			"differences not named": {func(h *chosenHub, say func(string)) { h.extra = 1; say(a) }, false},
			"a save":                {func(h *chosenHub, _ func(string)) { h.handVersion(form, 3) }, true},
			"a save after an apply that ran": {func(h *chosenHub, _ func(string)) {
				h.ranApply(h.clock.Add(-time.Minute))
				h.handVersion(form, 3)
			}, false},
			"a save after an apply before the last comparison": {func(h *chosenHub, _ func(string)) {
				h.ranApply(h.clock.Add(-time.Hour))
				h.handVersion(form, 3)
			}, true},
		} {
			t.Run(string(form)+"/"+what, func(t *testing.T) {
				t.Parallel()
				h := handHub(t, form, "role")
				say := func(values string) {
					h.handValues(form, h.ids[1], server.IntentDiffers, []string{"ly-1"}, h.clock.Add(-2*time.Minute), values)
				}
				h.handVersion(form, 2)
				say(a)
				c.between(h, say)
				say(b)
				if got := h.handMarked(h.ids[1]); got != c.want {
					t.Errorf("marked as changed on the machine: %v, want %v", got, c.want)
				}
			})
		}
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
	for _, form := range []server.IntentForm{server.IntentFormSettings, server.IntentFormWhole} {
		h := handHub(t, form, "labels")
		h.handReport(form, h.ids[1], server.IntentMatches, nil, h.clock.Add(-time.Minute))
		h.handNotCompared(h.ids[1])
		h.handReport(form, h.ids[1], server.IntentDiffers, []string{"ly-1"}, h.clock)
		if got := h.needOf(1, h.ids[1]); slices.Contains(got, server.ApplyWarningOverwritesChange) {
			t.Errorf("%s: a layer that has just arrived asks for %v", form, got)
		}
	}
}

// What a save brings is not the machine's doing: the first apply of a new
// layer does not ask, whichever way it selects.
func TestANewLayersFirstApplyIsNoHandChange(t *testing.T) {
	for form := range handForms {
		for _, name := range []string{"role", "machine", "address"} {
			if form == server.IntentFormWhole && byKeys(name) {
				continue
			}
			t.Run(string(form)+"/"+name, func(t *testing.T) {
				t.Parallel()
				h := handHub(t, form, name)
				id := h.ids[1]
				h.handReport(form, id, server.IntentMatches, nil, h.clock.Add(-time.Minute))
				h.handVersion(form, 2)
				h.handMatched(name)
				var reached []string
				if name == "role" {
					reached = []string{"ly-1"}
				}
				h.handReport(form, id, server.IntentDiffers, reached, h.clock)
				if got := h.needOf(2, id); slices.Contains(got, server.ApplyWarningOverwritesChange) {
					t.Errorf("the first apply of a new layer asks for %v", got)
				}
			})
		}
	}
}

// An intent of patches may be applied right after a save, before the agent
// compared the new version: a change by hand the report before it marked is
// still asked for, and only on the machine it was made on.
func TestASaveDoesNotHideAHandChangeOfPatches(t *testing.T) {
	h := handHub(t, server.IntentFormPatches, "role")
	form, id := server.IntentFormPatches, h.ids[1]
	h.handReport(form, id, server.IntentMatches, nil, h.clock.Add(-time.Minute))
	h.handReport(form, id, server.IntentDiffers, nil, h.clock)
	h.handReport(form, h.ids[0], server.IntentMatches, nil, h.clock)
	h.handVersion(form, 2)
	if got := h.needOf(2, id); !slices.Contains(got, server.ApplyWarningOverwritesChange) {
		t.Errorf("a request right after a save asks for %v; want overwritesChange", got)
	}
	if got := h.needOf(2, h.ids[0]); slices.Contains(got, server.ApplyWarningOverwritesChange) {
		t.Errorf("a request of the machine nobody changed asks for %v", got)
	}
}

// What a mark counts for: the machine's last report, however old or ahead
// of the hub's clock; only a path the intent still sets; only a machine
// still in the cluster.
func TestWhichMarksOfPatchesAreAskedFor(t *testing.T) {
	form := server.IntentFormPatches
	marked := func(t *testing.T) (*chosenHub, string) {
		t.Helper()
		h := handHub(t, form, "role")
		h.handReport(form, h.ids[1], server.IntentMatches, nil, h.clock.Add(-time.Minute))
		h.handReport(form, h.ids[1], server.IntentDiffers, nil, h.clock)
		return h, h.ids[1]
	}
	edit := func(h *chosenHub, id string, f func(*store.IntentReport)) {
		h.write(func(q store.Queries) error {
			r, err := q.GetIntentReport(h.ctx, id)
			if err != nil {
				return err
			}
			f(&r)
			return q.PutIntentReport(h.ctx, r)
		})
	}
	for name, by := range map[string]time.Duration{"an old report": -2 * recordAge, "a report ahead of the hub's clock": time.Minute} {
		h, id := marked(t)
		edit(h, id, func(r *store.IntentReport) { r.ReportedAt = store.Micros(h.clock.Add(by)) })
		if got := h.needOf(1, id); !slices.Contains(got, server.ApplyWarningOverwritesChange) {
			t.Errorf("%s: asks for %v; want overwritesChange", name, got)
		}
	}
	h, id := marked(t)
	edit(h, id, func(r *store.IntentReport) { r.Paths = strings.ReplaceAll(r.Paths, "somaxconn", "netdev_max_backlog") })
	if got := h.needOf(1, id); slices.Contains(got, server.ApplyWarningOverwritesChange) {
		t.Errorf("a path the intent does not set asks for %v", got)
	}
	h, id = marked(t)
	h.write(func(q store.Queries) error {
		cur, _, err := readIntentSet(h.ctx, q, "cl-1")
		if err != nil {
			return err
		}
		got, err := overwrittenPaths(h.ctx, q, cur, []server.Machine{{Id: h.ids[0]}}, nil)
		if err == nil && len(got) != 0 {
			t.Errorf("a machine that left the cluster (%s) is asked for: %v", id, got)
		}
		return err
	})
}
