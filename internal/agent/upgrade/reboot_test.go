package upgrade

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"github.com/siderolabs/talos/pkg/machinery/client"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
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
	refused := []codes.Code{codes.InvalidArgument, codes.FailedPrecondition, codes.PermissionDenied, codes.Unimplemented}
	for c := codes.OK; c <= codes.Unauthenticated; c++ {
		if got, want := rebootRefusal(c), slices.Contains(refused, c); got != want {
			t.Errorf("%v: refusal %v, want %v", c, got, want)
		}
	}
}

// rebootClient answers MachineService/Reboot with err.
type rebootClient struct {
	machineapi.MachineServiceClient
	err error
}

func (r rebootClient) Reboot(context.Context, *machineapi.RebootRequest, ...grpc.CallOption) (*machineapi.RebootResponse, error) {
	if r.err != nil {
		return nil, r.err
	}
	return &machineapi.RebootResponse{}, nil
}

// The adapter itself, through the Talos client: what each answer of the
// Reboot call becomes.
func TestTheAdapterClassesTheRebootAnswer(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want error
	}{
		{"taken", nil, nil},
		{"FailedPrecondition", status.Error(codes.FailedPrecondition, "mode"), ErrRebootRefused},
		{"PermissionDenied", status.Error(codes.PermissionDenied, "not authorized"), ErrRebootRefused},
		{"InvalidArgument", status.Error(codes.InvalidArgument, "x"), ErrRebootRefused},
		{"Unavailable", status.Error(codes.Unavailable, "connection error"), ErrRebootLost},
		{"DeadlineExceeded", status.Error(codes.DeadlineExceeded, "deadline"), ErrRebootLost},
		{"Canceled", status.Error(codes.Canceled, "canceled"), ErrRebootLost},
		{"Internal", status.Error(codes.Internal, "failed proxying"), ErrRebootLost},
		{"ResourceExhausted", status.Error(codes.ResourceExhausted, "reset"), ErrRebootLost},
		{"Unknown", status.Error(codes.Unknown, "x"), ErrRebootLost},
		{"not a status", errors.New("eof"), ErrRebootLost},
		{"a context error", context.DeadlineExceeded, ErrRebootLost},
		{"a wrapped Unavailable", fmt.Errorf("node: %w", status.Error(codes.Unavailable, "x")), ErrRebootLost},
	} {
		got := (&talos{c: &client.Client{MachineClient: rebootClient{err: tc.err}}}).Reboot(context.Background(), "10.0.0.10")
		if !errors.Is(got, tc.want) || (tc.want == nil && got != nil) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

// lostTalos takes no reboot, and its answer is lost.
type lostTalos struct{ ft }

func (l lostTalos) Reboot(_ context.Context, node string) error {
	l.c.mu.Lock()
	defer l.c.mu.Unlock()
	l.c.write("reboot %s", node)
	return ErrRebootLost
}

// A reboot whose answer was not heard, and that the machine did not take:
// one call, the machine ends installed and not rebooted, and its node is
// kept cordoned (it may still reboot).
func TestAnUnheardRebootNotTakenKeepsTheNode(t *testing.T) {
	c := newCluster(1, 2)
	e := engine(t, c, "10.0.1.11", func(cfg *Config) {
		cfg.Open = func(context.Context) (Talos, error) { return lostTalos{ft{c}}, nil }
	})
	rep := e.Run(context.Background(), req(), Control{})
	if n := len(c.written("reboot")); n != 1 {
		t.Errorf("%d reboot calls, want 1", n)
	}
	if got := states(rep)["10.0.0.10"]; got != "installedNotRebooted/rebootNotSeen" {
		t.Errorf("the control plane: %s", got)
	}
	if len(c.written("uncordon")) != 0 {
		t.Errorf("the node of a machine that may still reboot was given back: %v", c.written("uncordon"))
	}
}

// A call-off that lands while the gates are read again is a call-off, not
// an etcd failure: the gate's reads fail on the ended context.
func TestACallOffDuringTheSecondGateIsACallOff(t *testing.T) {
	c := newCluster(3, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var taken atomic.Bool
	e := engine(t, c, "10.0.1.10", func(cfg *Config) {
		open := cfg.Open
		cfg.Open = func(octx context.Context) (Talos, error) {
			if taken.Load() {
				// The first opening after the report was taken is the
				// second gate's: the call-off lands with it, and the
				// gate's reads fail (the fake reads no context: a sick
				// member stands for the failed read).
				cancel()
				c.mu.Lock()
				c.m("10.0.0.11").etcdSick = true
				c.mu.Unlock()
			}
			return open(octx)
		}
	})
	rep := e.Run(ctx, req(), Control{Taken: func(context.Context) error { taken.Store(true); return nil }})
	if got := states(rep)["10.0.0.10"]; got != "installedNotRebooted/canceled" || len(c.written("reboot")) != 0 {
		t.Errorf("the control plane: %s, ended %q, reboots %v", got, rep.End, c.written("reboot"))
	}
}
