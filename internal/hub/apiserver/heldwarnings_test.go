package apiserver

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/auth"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/store"
)

// heldText changes a node label (no warning) and a kubelet argument
// (restartsKubelet).
const heldText = "machine:\n  nodeLabels:\n    example.com/held: \"1\"\n  kubelet:\n    extraArgs:\n      max-pods: \"110\"\n"

// putReports keeps a report of heldText for each machine: the kubelet
// argument in the state kubelet gives it (matches when absent), every
// other path differs; reported age before the hub's clock, for each
// machine of machines.
func (h *chosenHub) putReports(age time.Duration, kubelet map[string]server.IntentPathState, machines []string) {
	h.t.Helper()
	paths, refused := intent.Check(heldText)
	if refused != nil {
		h.t.Fatal("the text is refused")
	}
	h.write(func(q store.Queries) error {
		for _, id := range machines {
			var entries []server.IntentPathResult
			for _, p := range paths {
				state := server.IntentDiffers
				if p.Path == "machine.kubelet.extraArgs.max-pods" {
					state = server.IntentMatches
					if s, ok := kubelet[id]; ok {
						state = s
					}
				}
				entries = append(entries, server.IntentPathResult{Document: p.Document, Path: p.Path, State: state})
			}
			js, err := json.Marshal(entries)
			if err != nil {
				return err
			}
			if err := q.PutIntentReport(h.ctx, store.IntentReport{MachineID: id, ClusterID: "cl-1", IntentVersion: 2, IntentDigest: intent.Digest(heldText),
				TalosVersion: "v1.14.5", ReportedAt: store.Micros(h.clock.Add(-age)), Paths: string(js)}); err != nil {
				return err
			}
		}
		return nil
	})
}

func (h *chosenHub) need(ids ...string) []server.ApplyWarning {
	h.t.Helper()
	body := &server.ApplyRequestCreate{IntentVersion: 2}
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
// request, as the agent's current reports say; without a current report
// of every machine of it, every path counts.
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
	}{
		{name: "no report", want: kubelet},
		{name: "every machine holds it", reports: true, want: []server.ApplyWarning{}},
		{name: "one machine differs", reports: true, states: func(ids []string) map[string]server.IntentPathState {
			return map[string]server.IntentPathState{ids[1]: server.IntentDiffers}
		}, want: kubelet},
		{name: "one machine lacks it", reports: true, states: func(ids []string) map[string]server.IntentPathState {
			return map[string]server.IntentPathState{ids[0]: server.IntentAbsent}
		}, want: kubelet},
		{name: "one machine has no report", reports: true, only: true, want: kubelet},
		{name: "reports gone stale", reports: true, age: recordAge + time.Second, want: kubelet},
		{name: "only the machine that holds it", reports: true, states: func(ids []string) map[string]server.IntentPathState {
			return map[string]server.IntentPathState{ids[1]: server.IntentDiffers}
		}, ids: func(ids []string) []string { return ids[:1] }, want: []server.ApplyWarning{}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newChosenHub(t, true, "10.6.0.2", "10.6.0.3")
			h.putVersion(2, heldText)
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
