package upgrade

import (
	"context"
	"testing"
)

// containerForm makes the engine's agent one Talos runs.
func containerForm(c *Config) { c.ContainerForm = true }

// An agent in a Kubernetes Deployment never takes its cluster to Talos 1.15
// or later, whatever the hub sent: the run and the check are refused before
// anything is read, no machine is written to or read, and the end is a
// refusal of the path. The line is the requirement's: 1.15 and after, a
// pre-release by its line. A version whose line cannot be read (a numeric
// pre-release with a leading zero is not semantic versioning) is refused
// the same: the gate does not pass what it cannot read.
func TestADeploymentIsNeverTakenTo115(t *testing.T) {
	for _, to := range []string{"v1.15.0", "v1.15.0-beta.0", "v1.15.7", "v1.16.0", "v2.0.0", "v1.15.0-01", "v1.15.0-beta.01", "v1.16.0-00", "v1.14.7-01"} {
		t.Run(to, func(t *testing.T) {
			openEveryLine(t)
			c := newCluster(3, 2)
			opened := 0
			r := req()
			r.ToVersion = to
			count := func(cfg *Config) {
				open := cfg.Open
				cfg.Open = func(ctx context.Context) (Talos, error) { opened++; return open(ctx) }
			}
			rep := refused(t, c, r, "10.0.0.10", EndPathRefused, ReasonFormMove, count)
			if len(rep.Machines) != 0 || opened != 0 || len(c.writes) != 0 {
				t.Errorf("refused after reading or writing: %d machines in the report, Talos opened %d times, written %v", len(rep.Machines), opened, c.writes)
			}
			chk := engine(t, c, "10.0.0.10", count).Check(context.Background(), r)
			if chk.Refused != ReasonFormMove || chk.Machine != "" || opened != 0 || len(c.writes) != 0 {
				t.Errorf("the check: refused %q on %q, Talos opened %d times, written %v", chk.Refused, chk.Machine, opened, c.writes)
			}
			// A run taken over is refused the same, before it is judged.
			r.Last = []MachineStep{{Machine: "10.0.1.10", State: Pending}}
			r.Resumed = true
			refused(t, c, r, "10.0.0.10", EndPathRefused, ReasonFormMove, count)
			if opened != 0 {
				t.Errorf("a run taken over opened Talos %d times", opened)
			}
		})
	}
}

// The form refuses nothing before 1.15, nor of kind kubernetes, nor of an
// agent Talos runs: there the machinery's line decides, as before.
func TestTheFormRefusesOnlyItsMove(t *testing.T) {
	c := newCluster(3, 2)
	if rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{}); rep.End != "" {
		t.Errorf("to %s from a Deployment: ended %q (%q)", target, rep.End, rep.Refused)
	}
	// 1.15 is not a supported line yet: an agent Talos runs is refused by
	// the machinery's tables, not by its form.
	c = newCluster(3, 2)
	r := req()
	r.ToVersion = "v1.15.0"
	refused(t, c, r, "10.0.0.10", EndPathRefused, ReasonPath, containerForm)
	// Opened as the tables of a supported line would be, it plans past the
	// form, to the installer the fake registry has of the tests' target
	// alone.
	openEveryLine(t)
	c = newCluster(3, 2)
	refused(t, c, r, "10.0.0.10", EndRefused, ReasonNoInstaller, containerForm)
	if k := kreq("v1.36.0"); new(Engine).formMoves(k) {
		t.Error("a request of kind kubernetes moves the form")
	}
}
