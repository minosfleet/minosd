package apiserver

import (
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	"github.com/minosfleet/minosd/internal/store"
)

// heldText changes a node label (no warning) and a kubelet argument
// (restartsKubelet).
const heldText = "machine:\n  nodeLabels:\n    example.com/held: \"1\"\n  kubelet:\n    extraArgs:\n      max-pods: \"110\"\n"

// putReports keeps, for each machine of machines, a comparison with version
// 2 (heldText) made age before the hub's clock: the label differs, and so
// does the kubelet argument where kubelet gives it a state (it matches, and
// is not named, elsewhere).
func (h *chosenHub) putReports(age time.Duration, kubelet map[string]server.IntentPathState, machines []string) {
	h.t.Helper()
	now := h.clock
	h.clock = now.Add(-age)
	defer func() { h.clock = now }()
	for _, id := range machines {
		entries := []server.IntentPathResult{{Document: "v1alpha1", Path: `machine.nodeLabels."example.com/held"`, State: server.IntentDiffers}}
		if state, ok := kubelet[id]; ok {
			entries = append(entries, server.IntentPathResult{Document: "v1alpha1", Path: "machine.kubelet.extraArgs.max-pods", State: state})
		}
		h.comparedWith(2, entries, id)
	}
}

func (h *chosenHub) need(ids ...string) []server.ApplyWarning {
	h.t.Helper()
	return h.needOf(2, ids...)
}

func (h *chosenHub) needOf(v int64, ids ...string) []server.ApplyWarning {
	h.t.Helper()
	body := &server.ApplyRequestCreate{IntentVersion: v}
	if ids != nil {
		body.MachineIds = &ids
	}
	resp, err := h.s.CreateApplyRequest(h.ctx, server.CreateApplyRequestRequestObject{ClusterId: "cl-1", Body: body})
	if err != nil {
		h.t.Fatal(err)
	}
	switch r := resp.(type) {
	case server.CreateApplyRequest409ApplicationProblemPlusJSONResponse:
		if r.Conflict != server.ApplyConflictWarningsNotAcknowledged || r.Warnings == nil {
			h.t.Fatalf("refused: %#v", r)
		}
		return *r.Warnings
	case server.CreateApplyRequest201JSONResponse:
		return []server.ApplyWarning{}
	default:
		h.t.Fatalf("answer %#v", resp)
	}
	return nil
}

// A warning is asked only for a path that changes on some machine of the
// request, as the agent's current reports say; without a current report of
// every machine of it, the request is refused.
func TestAWarningIsOfThePathsThatChange(t *testing.T) {
	kubelet := []server.ApplyWarning{server.ApplyWarningRestartsKubelet}
	for _, c := range []struct {
		name    string
		reports bool
		only    bool
		age     time.Duration
		states  func(ids []string) map[string]server.IntentPathState
		ids     func(ids []string) []string
		want    []server.ApplyWarning
		refused bool
	}{
		{name: "no report", refused: true},
		{name: "every machine holds it", reports: true, want: []server.ApplyWarning{}},
		{name: "one machine differs", reports: true, states: func(ids []string) map[string]server.IntentPathState {
			return map[string]server.IntentPathState{ids[1]: server.IntentDiffers}
		}, want: kubelet},
		{name: "one machine lacks it", reports: true, states: func(ids []string) map[string]server.IntentPathState {
			return map[string]server.IntentPathState{ids[0]: server.IntentAbsent}
		}, want: kubelet},
		{name: "one machine has no report", reports: true, only: true, refused: true},
		{name: "reports gone stale", reports: true, age: recordAge + time.Second, refused: true},
		{name: "only the machine that holds it", reports: true, states: func(ids []string) map[string]server.IntentPathState {
			return map[string]server.IntentPathState{ids[1]: server.IntentDiffers}
		}, ids: func(ids []string) []string { return ids[:1] }, want: []server.ApplyWarning{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newChosenHub(t, true, "10.6.0.2", "10.6.0.3")
			h.write(func(q store.Queries) error { return q.PutClusterIntent(h.ctx, h.settingsRow(heldText, 2)) })
			if c.reports {
				var states map[string]server.IntentPathState
				if c.states != nil {
					states = c.states(h.ids)
				}
				machines := h.ids
				if c.only {
					machines = h.ids[:1]
				}
				h.putReports(c.age, states, machines)
			}
			var ids []string
			if c.ids != nil {
				ids = c.ids(h.ids)
			}
			if c.refused {
				if p, ok := h.createVersion(2).(server.CreateApplyRequest409ApplicationProblemPlusJSONResponse); !ok || p.Conflict != server.ApplyConflictIntentNotCompared {
					t.Errorf("a request without every machine's report: %#v", p)
				}
				return
			}
			if got := h.need(ids...); !slices.Equal(got, c.want) {
				t.Errorf("the request must acknowledge %v, want %v", got, c.want)
			}
			if ids != nil {
				return
			}
			// The intent's read warns of the same, for the editor.
			operator := auth.WithPrincipal(h.ctx, &auth.Principal{Kind: auth.KindUser, UserID: "us-1", Grants: []auth.Grant{{Role: auth.Operator, Clusters: []string{"cl-1"}}}})
			read, err := h.s.GetClusterIntent(operator, server.GetClusterIntentRequestObject{ClusterId: "cl-1"})
			if err != nil {
				t.Fatal(err)
			}
			r, ok := read.(server.GetClusterIntent200JSONResponse)
			if !ok || r.Body.ApplyWarnings == nil || len(*r.Body.ApplyWarnings) != 1 {
				t.Fatalf("the intent's read: %#v", read)
			}
			if got := (*r.Body.ApplyWarnings)[0].Warnings; !slices.Equal(got, c.want) {
				t.Errorf("the intent's read warns %v, want %v", got, c.want)
			}
			if paths := (*r.Body.ApplyWarnings)[0].Paths; len(c.want) == 0 && len(paths) != 0 {
				t.Errorf("the intent's read lists %v for a path every machine holds", paths)
			}
		})
	}
}
