package upgrade

import (
	"context"
	"slices"
	"sync"
	"testing"

	"google.golang.org/grpc/codes"
)

// The gates of a control plane are read again after the hub took the
// report of its reboot, right before the call: a member that falls ill
// while the report waits stops the control plane installed and not
// rebooted, and no Reboot is called.
func TestTheGateIsReadAgainAfterTheHubTakesTheReport(t *testing.T) {
	for _, tc := range []struct {
		name string
		ill  func(m *fm)
		want string
	}{
		{"another member without a leader", func(m *fm) { m.etcdSick = true }, "installedNotRebooted/etcdUnhealthy"},
		{"another control plane not ready", func(m *fm) { m.sick = true }, "installedNotRebooted/notHealthyBefore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newCluster(3, 1)
			var once sync.Once
			taken := func(context.Context) error {
				// The first report taken is the first control plane's
				// rebooting: another member falls ill while it waits.
				once.Do(func() {
					c.mu.Lock()
					tc.ill(c.m("10.0.0.11"))
					c.mu.Unlock()
				})
				return nil
			}
			rep := engine(t, c, "10.0.1.10").Run(context.Background(), req(), Control{Taken: taken})
			if got := states(rep)["10.0.0.10"]; got != tc.want || rep.End != EndGateFailed || len(c.written("reboot")) != 0 {
				t.Errorf("the control plane: %s, ended %q, reboots %v", got, rep.End, c.written("reboot"))
			}
		})
	}
}

// A reboot whose answer was not heard is never asked again: the machine
// may have taken it, and its boot ID says. One call, and the machine ends
// done when it booted the target.
func TestAnUnheardRebootIsNotAskedAgain(t *testing.T) {
	for _, addr := range []string{"10.0.0.10", "10.0.1.10"} {
		t.Run(addr, func(t *testing.T) {
			c := newCluster(1, 2)
			c.m(addr).rebootLost = true
			rep := engine(t, c, "10.0.1.11").Run(context.Background(), req(), Control{})
			n := 0
			for _, w := range c.written("reboot") {
				if w == addr {
					n++
				}
			}
			if n != 1 {
				t.Errorf("%d reboot calls for %s, want 1: %v", n, addr, c.written("reboot"))
			}
			if got := states(rep)[addr]; got != "done/" || rep.End != "" {
				t.Errorf("%s: %s, ended %q", addr, got, rep.End)
			}
		})
	}
}

// A reboot Talos refused every time was taken by nothing: the machine
// ends installed and not rebooted, and its node is given back.
func TestARebootRefusedEveryTimeGivesTheNodeBack(t *testing.T) {
	c := newCluster(1, 2)
	c.m("10.0.1.10").rebootFails = 2
	rep := engine(t, c, "10.0.0.10").Run(context.Background(), req(), Control{})
	if got := states(rep)["10.0.1.10"]; got != "installedNotRebooted/rebootNotSeen" || rep.End != EndMachineFailed {
		t.Errorf("the worker: %s, ended %q", got, rep.End)
	}
	if !slices.Contains(c.written("uncordon"), "10.0.1.10") {
		t.Errorf("the worker's node was not given back: %v", c.written("uncordon"))
	}
	n := 0
	for _, w := range c.written("reboot") {
		if w == "10.0.1.10" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("%d reboot calls for the worker, want 2 (refused, asked again)", n)
	}
}

// Only a status that an answering server gives before it acts is a
// refusal; every other one may follow a call Talos took.
func TestRebootRefusalCodes(t *testing.T) {
	refused := []codes.Code{codes.InvalidArgument, codes.FailedPrecondition, codes.PermissionDenied, codes.Unauthenticated,
		codes.Unimplemented, codes.NotFound, codes.AlreadyExists, codes.OutOfRange, codes.ResourceExhausted}
	for c := codes.OK; c <= codes.Unauthenticated; c++ {
		if got, want := rebootRefusal(c), slices.Contains(refused, c); got != want {
			t.Errorf("%v: refusal %v, want %v", c, got, want)
		}
	}
}
