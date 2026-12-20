package link

import (
	"fmt"
	"strings"
	"testing"

	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/agent/apply"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The link's bounds of a machine's log are the agent's, and the largest
// report the agent can send fits the body the link reads.
func TestTheLargestLogFits(t *testing.T) {
	if maxApplySteps != apply.MaxSteps || maxApplyStepPaths != apply.MaxStepPaths || maxApplyPathBytes != apply.MaxPathBytes {
		t.Fatalf("the link takes %d steps, %d paths and %d path bytes; the agent sends %d, %d and %d",
			maxApplySteps, maxApplyStepPaths, maxApplyPathBytes, apply.MaxSteps, apply.MaxStepPaths, apply.MaxPathBytes)
	}
	word := strings.Repeat("w", maxApplyWord)
	addr := "ffff:ffff:ffff:ffff:ffff:ffff:ffff:ffff"
	req := &linkv1alpha1.ApplyProgressRequest{Epoch: 1 << 62, Stream: strings.Repeat("s", 64), Request: "ar-" + strings.Repeat("0", 24),
		Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING}
	// The paths of the rollout at their bound in bytes, spread over as many
	// steps as they can be, one byte each, so that their framing is the
	// most it can be.
	budget := maxApplyPathBytes
	for i := range maxApplyMachines {
		m := &linkv1alpha1.MachineStep{Machine: fmt.Sprintf("%s:%04x", addr[:34], i), ControlPlane: true, State: word, Reason: word,
			StartedMicros: 1 << 62, EndedMicros: 1 << 62, StepsLeftOut: 1 << 31}
		for range maxApplySteps {
			st := &linkv1alpha1.ApplyLogStep{Step: word, Outcome: word, AtMicros: 1 << 62, Reason: word, Gate: word, GateMachine: addr,
				Seconds: maxApplySeconds, PathsLeftOut: 1 << 31}
			for range maxApplyStepPaths {
				if budget < 2 {
					break
				}
				st.Paths = append(st.Paths, &linkv1alpha1.ApplyLogPath{Document: "d", Path: "p"})
				budget -= 2
			}
			m.Steps = append(m.Steps, st)
		}
		req.Machines = append(req.Machines, m)
	}
	if !applyProgressForm(req) {
		t.Fatal("the largest report the agent sends is not in the link's form")
	}
	if n := proto.Size(req); n > maxApplyProgressBytes {
		t.Errorf("the largest report is %d bytes, the link reads %d", n, maxApplyProgressBytes)
	}
}

// A log past its bounds, or with a word that is no word, is not in the
// link's form.
func TestALogOutOfFormIsRefused(t *testing.T) {
	good := func() *linkv1alpha1.ApplyProgressRequest {
		return &linkv1alpha1.ApplyProgressRequest{Epoch: 1, Stream: "s", Request: "ar-" + strings.Repeat("0", 24), Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING,
			Machines: []*linkv1alpha1.MachineStep{{Machine: "10.0.0.1", State: "applying", Steps: []*linkv1alpha1.ApplyLogStep{
				{Step: "built", Outcome: "done", AtMicros: 1, Paths: []*linkv1alpha1.ApplyLogPath{{Document: "v1alpha1", Path: "machine.nodeLabels"}}},
				{Step: "checksAfter", Outcome: "failed", AtMicros: 2, Gate: "etcdUnhealthy", GateMachine: "10.0.0.2"},
			}}}}
	}
	if !applyProgressForm(good()) {
		t.Fatal("a log in form is refused")
	}
	for name, edit := range map[string]func(r *linkv1alpha1.ApplyProgressRequest){
		"too many steps": func(r *linkv1alpha1.ApplyProgressRequest) {
			for range maxApplySteps {
				r.Machines[0].Steps = append(r.Machines[0].Steps, r.Machines[0].Steps[1])
			}
		},
		"too many paths": func(r *linkv1alpha1.ApplyProgressRequest) {
			for range maxApplyStepPaths {
				r.Machines[0].Steps[0].Paths = append(r.Machines[0].Steps[0].Paths, r.Machines[0].Steps[0].Paths[0])
			}
		},
		"a step that is no word":   func(r *linkv1alpha1.ApplyProgressRequest) { r.Machines[0].Steps[0].Step = "built: key=abc" },
		"an outcome that is empty": func(r *linkv1alpha1.ApplyProgressRequest) { r.Machines[0].Steps[0].Outcome = "" },
		"a gate that is no word":   func(r *linkv1alpha1.ApplyProgressRequest) { r.Machines[0].Steps[1].Gate = "etcd down!" },
		"a reason that is no word": func(r *linkv1alpha1.ApplyProgressRequest) { r.Machines[0].Steps[1].Reason = strings.Repeat("r", 33) },
		"a gate machine too long": func(r *linkv1alpha1.ApplyProgressRequest) {
			r.Machines[0].Steps[1].GateMachine = strings.Repeat("1", 65)
		},
		"a gate machine, no gate": func(r *linkv1alpha1.ApplyProgressRequest) { r.Machines[0].Steps[1].Gate = "" },
		"no time":                 func(r *linkv1alpha1.ApplyProgressRequest) { r.Machines[0].Steps[1].AtMicros = 0 },
		"seconds past a day":      func(r *linkv1alpha1.ApplyProgressRequest) { r.Machines[0].Steps[1].Seconds = maxApplySeconds + 1 },
		"an empty document":       func(r *linkv1alpha1.ApplyProgressRequest) { r.Machines[0].Steps[0].Paths[0].Document = "" },
		"a path past its bound": func(r *linkv1alpha1.ApplyProgressRequest) {
			r.Machines[0].Steps[0].Paths[0].Path = strings.Repeat("p", maxApplyPath+1)
		},
		"a document past its bound": func(r *linkv1alpha1.ApplyProgressRequest) {
			r.Machines[0].Steps[0].Paths[0].Document = strings.Repeat("d", maxApplyDocument+1)
		},
		"paths past the report's bytes": func(r *linkv1alpha1.ApplyProgressRequest) {
			long := &linkv1alpha1.ApplyLogPath{Document: "v1alpha1", Path: strings.Repeat("p", maxApplyPath)}
			for range maxApplyMachines - 1 {
				m := &linkv1alpha1.MachineStep{Machine: "10.0.0.1", State: "applying"}
				st := &linkv1alpha1.ApplyLogStep{Step: "built", Outcome: "done", AtMicros: 1}
				for range 1 {
					st.Paths = append(st.Paths, long)
				}
				m.Steps = append(m.Steps, st)
				r.Machines = append(r.Machines, m)
			}
		},
	} {
		r := good()
		edit(r)
		if applyProgressForm(r) {
			t.Errorf("%s: taken", name)
		}
	}
	// A document named with an empty path is in form: a released agent
	// names a document its change adds so, and the hub leaves it out.
	r := good()
	r.Machines[0].Steps[0].Paths[0].Path = ""
	if !applyProgressForm(r) {
		t.Error("a document with an empty path is refused")
	}
}
