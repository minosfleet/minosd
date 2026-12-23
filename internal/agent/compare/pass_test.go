package compare

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// reader answers a version and a configuration per address; hang makes a
// read wait for its deadline.
type reader struct {
	tags    map[string]string
	configs map[string][]byte
	hang    map[string]bool
	closed  bool
}

func (r *reader) Members(context.Context) ([]observe.Member, error) { return nil, nil }
func (r *reader) Version(ctx context.Context, n string) (observe.Version, error) {
	if r.hang[n] {
		<-ctx.Done()
		return observe.Version{}, ctx.Err()
	}
	tag, ok := r.tags[n]
	if !ok {
		return observe.Version{}, errors.New("no such machine")
	}
	return observe.Version{Tag: tag}, nil
}
func (r *reader) MachineStatus(context.Context, string) (observe.MachineStatus, error) {
	return observe.MachineStatus{}, nil
}
func (r *reader) Services(context.Context, string) ([]observe.Service, error)       { return nil, nil }
func (r *reader) EtcdMembers(context.Context, string) ([]observe.EtcdMember, error) { return nil, nil }

func (*reader) StaticPodStatuses(context.Context, string) ([]observe.StaticPodStatus, error) {
	return nil, nil
}
func (*reader) KubeletImage(context.Context, string) (string, error) { return "", nil }
func (*reader) NodeIP(context.Context, string) ([]netip.Addr, error) { return nil, nil }
func (*reader) EtcdStatus(context.Context, string) (observe.EtcdStatus, error) {
	return observe.EtcdStatus{}, nil
}

func (r *reader) MachineConfig(_ context.Context, n string) ([]byte, error) { return r.configs[n], nil }
func (r *reader) Close() error                                              { r.closed = true; return nil }

// What a pass builds: a report per machine with its address and version;
// a machine it cannot judge is sent as not compared, never left out; an
// intent whose digest is not its text's, or that this agent refuses, is
// compared on no machine. The leak probe holds what it builds.
func TestAPassReportsEveryMachine(t *testing.T) {
	own := "machine:\n  install:\n    disk: /dev/sda\n  nodeLabels:\n    minosd.io/probe: MARKER-PASS-6e1d\n"
	good := node(t, "1.13", machine.TypeWorker, own)
	r := &reader{
		tags: map[string]string{"10.0.0.1": "v1.13.12", "10.0.0.2": "v1.15.0", "10.0.0.3": "v1.13.12; rm", "10.0.0.5": "v1.13.12"},
		configs: map[string][]byte{"10.0.0.1": good, "10.0.0.2": good, "10.0.0.3": good,
			"10.0.0.5": bytes.Repeat([]byte("a"), observe.MaxConfigBytes+1)},
		hang: map[string]bool{"10.0.0.4": true},
	}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, MachineTimeout: 50 * time.Millisecond,
		Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	text := "machine:\n  install:\n    disk: /dev/sda\n  nodeLabels:\n    minosd.io/probe: other\n"
	in := linkclient.Intent{Patches: text, Version: 3, Digest: intent.Digest(text)}
	got := p.Compare(context.Background(), in, []string{"10.0.0.1", "10.0.0.2", "10.0.0.3", "10.0.0.4", "10.0.0.5", "10.0.0.6"})
	if len(got) != 6 || !r.closed {
		t.Fatalf("%d reports, reader closed %v", len(got), r.closed)
	}
	first := got[0]
	if first.Machine != "10.0.0.1" || first.TalosVersion != "v1.13.12" || first.NotCompared || first.IntentVersion != 3 || first.IntentDigest != in.Digest ||
		len(first.Paths) != 2 || first.Paths[0].State != linkclient.Matches || first.Paths[1].State != linkclient.Differs {
		t.Errorf("the compared machine: %+v", first)
	}
	why := []linkclient.NotComparedReason{linkclient.NotJudged, linkclient.NotJudged, linkclient.NotRead, linkclient.TooLarge, linkclient.NotRead}
	for i, rep := range got[1:] {
		if !rep.NotCompared || rep.Why != why[i] || len(rep.Paths) != 0 || rep.TalosVersion != "" || rep.IntentVersion != 3 {
			t.Errorf("machine %s (a newer line, a version not in form, a read past its deadline, a configuration too large, unknown): %+v", rep.Machine, rep)
		}
	}
	wire := encoded(t, first.Paths)
	if bytes.Contains(wire, []byte("MARKER-PASS-6e1d")) {
		t.Error("the machine's label left in the report")
	}
	for _, s := range secretValues(t, good) {
		if bytes.Contains(wire, []byte(s.value)) {
			t.Errorf("the value at %s left in the report", s.path)
		}
	}

	if got := p.Compare(context.Background(), linkclient.Intent{Patches: text, Version: 3, Digest: intent.Digest("x")}, []string{"10.0.0.1"}); got != nil {
		t.Errorf("an intent whose digest is not its text's was compared: %+v", got)
	}
	refused := "machine:\n  token: abc\n"
	if got := p.Compare(context.Background(), linkclient.Intent{Patches: refused, Version: 3, Digest: intent.Digest(refused)}, []string{"10.0.0.1"}); len(got) != 1 || !got[0].NotCompared || got[0].Why != linkclient.IntentRefused || got[0].IntentDigest != intent.Digest(refused) {
		t.Errorf("an intent this agent refuses: %+v; want its machine not compared, the intent refused", got)
	}
}

func (*reader) KernelRelease(context.Context, string) (string, error) {
	return "", errors.New("not read in this test")
}

func (*reader) BootTime(context.Context, string) (time.Time, error) {
	return time.Time{}, errors.New("not read in this test")
}
