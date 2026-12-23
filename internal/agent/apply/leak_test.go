package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/siderolabs/talos/pkg/machinery/client"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// creator keeps the Events the real recorder makes.
type creator struct {
	events []*corev1.Event
	fail   error
}

func (c *creator) Create(_ context.Context, e *corev1.Event, _ metav1.CreateOptions) (*corev1.Event, error) {
	if c.fail != nil {
		return nil, c.fail
	}
	c.events = append(c.events, e.DeepCopy())
	return e, nil
}

// secretsOf are the values the machinery's redaction changes in a
// configuration, as they stand in its text.
func secretsOf(t *testing.T, raw []byte) []string {
	t.Helper()
	p, err := loadQuiet(raw)
	if err != nil {
		t.Fatal(err)
	}
	fl, _ := flatten(p)
	red, _ := flatten(p.RedactSecrets(marker))
	var out []string
	for _, k := range changes(fl, red) {
		e, ok := fl[k]
		if !ok {
			continue
		}
		// A key in PEM stands in the text as indented lines: each line of
		// its body is looked for on its own.
		for _, l := range strings.Split(e.text, "\n") {
			if len(l) >= 8 && !strings.HasPrefix(l, "-----") {
				out = append(out, l)
			}
		}
	}
	return out
}

const plant = "PLANTED-0wner-value-7f3a"

// t0 lets a scenario patch a machine.
var t0 *testing.T

// Nothing the engine emits carries a secret of a machine, a value of the
// owner's from a machine's configuration, or a word Talos said: not its log
// lines, its Events, its report. The machines hold planted values; Talos's
// refusals quote the secrets, as Talos 1.13's do; every path of the engine
// is walked.
func TestNothingOfAConfigurationOrOfTalosLeavesTheEngine(t *testing.T) {
	type scenario struct {
		name string
		set  func(c *cluster)
	}
	scenarios := []scenario{
		{"confirmed", func(*cluster) {}},
		{"gates fail", func(c *cluster) { c.byHost("worker-b").sickAfterTry = true }},
		{"cut off", func(c *cluster) { c.byHost("worker-b").deafAfterTry = true }},
		{"no rollback", func(c *cluster) { n := c.byHost("worker-b"); n.sickAfterTry, n.noRollback = true, true }},
		{"Talos refuses", func(c *cluster) { n := c.byHost("worker-b"); n.applyErr, n.applyErrMode = c.talosErr(), ModeTry }},
		{"Talos refuses the confirmation", func(c *cluster) {
			n := c.byHost("worker-b")
			n.applyErr, n.applyErrMode = c.talosErr(), ModeNoReboot
		}},
		{"locked", func(c *cluster) { c.byHost("worker-b").lockAnswers = 10 }},
		{"changed", func(c *cluster) { c.byHost("worker-b").changeOnRead = 6 }},
		{"overwritten", func(c *cluster) { c.byHost("worker-b").overwriteRead = 10 }},
		{"not healthy", func(c *cluster) { c.byHost("cp-a").sickBefore = true }},
		{"lost answer", func(c *cluster) {
			n := c.byHost("worker-b")
			n.applyErr, n.applyErrMode, n.appliedAnyway = c.talosErr(), ModeTry, true
		}},
		{"lost confirmation", func(c *cluster) {
			n := c.byHost("worker-b")
			n.applyErr, n.applyErrMode, n.appliedAnyway = c.talosErr(), ModeNoReboot, true
		}},
		{"canceled", func(c *cluster) { c.cancelAt = 3 }},
		{"Event not written", func(c *cluster) { c.eventsFail = true }},
		{"refused by Build", func(c *cluster) { c.intent = "machine:\n  install:\n    wipe: true\n" }},
		{"window expired", func(c *cluster) { n := c.byHost("worker-b"); n.slowReadAt, n.slowBy = 4, DefaultWindow }},
		{"pending try", func(c *cluster) {
			n := c.byHost("worker-b")
			n.active = patched(t0, n.active, "machine:\n  nodeAnnotations:\n    owners-try: \"1\"\n")
			n.keptRes, n.activeVersion = false, 2
		}},
		{"stale status", func(c *cluster) { c.byHost("cp-a").staleStatus = true; c.intent = bogus; c.widen = true }},
		{"etcd member down", func(c *cluster) { c.byHost("cp-a").etcdDown = true }},
		{"busy", func(c *cluster) { c.busy = true }},
		{"members unknown", func(c *cluster) { c.noAddr = true }},
	}
	t0 = t
	for _, line := range []string{"1.13", "1.14"} {
		for _, sc := range scenarios {
			t.Run(line+" "+sc.name, func(t *testing.T) {
				c := newCluster(t, line, "cp", "worker")
				var secrets []string
				for _, n := range c.nodes {
					own := "machine:\n  nodeAnnotations:\n    minosd.io/plant: " + plant + "\n"
					if line == "1.14" {
						own = "apiVersion: v1alpha1\nkind: KubeNodeConfig\nannotations:\n  minosd.io/plant: " + plant + "\n"
					}
					n.active = patched(t, n.active, own)
					n.stored = n.active
					n.other = patched(t, n.other, strings.ReplaceAll(own, "plant", "plant2"))
					secrets = append(secrets, secretsOf(t, n.active)...)
				}
				if len(secrets) < 4 {
					t.Fatalf("only %d secrets found in the machines: the probe is not looking", len(secrets))
				}
				c.errText = strings.Join(secrets, " ") + " " + plant
				sc.set(c)

				if c.widen {
					widen(t, clusterAllowed...)
				}
				var log bytes.Buffer
				cr := &creator{}
				if c.eventsFail {
					cr.fail = errors.New("events is forbidden: " + c.errText)
				}
				e := c.engine(t, &KubeEvents{Client: cr, Now: c.clock.Now}, &log)
				// The machines' logs as they are told, and as the link
				// sends them.
				var told strings.Builder
				e.cfg.Steps = func(machine string, steps []LogStep, left int) {
					fmt.Fprintf(&told, "%s %#v %d\n", machine, steps, left)
				}
				e.running.Store(c.busy)
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				c.cancel = cancel
				text := labels[line]
				if c.intent != "" {
					text = c.intent
				}
				r := e.Run(ctx, leaves(t, text))

				evs, err := json.Marshal(cr.events)
				if err != nil {
					t.Fatal(err)
				}
				linked, err := json.Marshal(stepsOnTheLink(r))
				if err != nil {
					t.Fatal(err)
				}
				emitted := log.String() + "\n" + string(evs) + "\n" + fmt.Sprintf("%#v", r) + "\n" + told.String() + "\n" + string(linked)
				// The logs are looked at: every scenario that reaches a
				// machine has one.
				if !c.busy && !c.noAddr && (told.Len() == 0 || !strings.Contains(string(linked), `"Step"`)) {
					t.Error("no machine has a log: the probe saw nothing of the logs")
				}
				// Failures name the index of what leaked, never the value.
				for i, s := range append(secrets, plant, "rpc error", "immediate mode") {
					if strings.Contains(emitted, s) {
						t.Errorf("probe %d of %d leaves the engine", i, len(secrets)+3)
					}
				}
				// The probe sees what it looks for: each secret is in the
				// machine's text.
				all := ""
				for _, n := range c.nodes {
					all += string(n.active)
				}
				for i, s := range append(secrets, plant) {
					if !strings.Contains(all, s) {
						t.Errorf("probe %d of %d is not in the machines' text: the probe is not looking", i, len(secrets)+1)
					}
				}
				if log.Len() == 0 {
					t.Error("the engine logged nothing: the probe saw nothing")
				}
			})
		}
	}
}

// stepsOnTheLink are the machines' logs of a report as the agent sends
// them over the link.
func stepsOnTheLink(r Report) [][]any {
	var out [][]any
	for _, m := range r.Machines {
		var row []any
		for _, s := range toLink(m.Steps) {
			row = append(row, s)
		}
		out = append(out, row)
	}
	return out
}

func (c *cluster) talosErr() error {
	return status.Error(codes.InvalidArgument, "this config change can't be applied in immediate mode\ndiff:\n"+c.errText)
}

// The class of an apply's error, and nothing of its text.
func TestAnApplyErrorKeepsOnlyItsClass(t *testing.T) {
	const s = "-----BEGIN EC PRIVATE KEY-----MHcCAQEEI"
	for _, c := range []struct {
		err  error
		want error
	}{
		{status.Error(codes.FailedPrecondition, "another apply configuration is already in progress "+s), ErrLocked},
		{status.Error(codes.InvalidArgument, "diff: "+s), ErrApply},
		{fmt.Errorf("node 10.0.0.1: %w", status.Error(codes.FailedPrecondition, "another apply configuration is already in progress")), ErrLocked},
		{&client.NodeError{Node: "10.0.0.1", Err: status.Error(codes.FailedPrecondition, "another apply configuration is already in progress")}, ErrLocked},
		// The same code while the machine reboots after an apply: not the
		// lock, and not asked again.
		{status.Error(codes.FailedPrecondition, "configuration was already applied and node is rebooting, cannot apply more configuration changes until next reboot "+s), ErrApply},
		{status.Error(codes.FailedPrecondition, s), ErrApply},
		{errors.New(s), ErrApply},
		{context.DeadlineExceeded, ErrApply},
	} {
		got := applyError(c.err)
		if got != c.want || strings.Contains(got.Error(), s) {
			t.Errorf("%v gives %v, want %v", c.err, got, c.want)
		}
	}
}

// An Event is about the agent's Deployment in its namespace, and says the
// machine, the state and the reason; a refusal of the API server is not
// quoted.
func TestTheEventOfAStep(t *testing.T) {
	cr := &creator{}
	k := &KubeEvents{Client: cr, Now: func() time.Time { return time.Unix(1_800_000_000, 0) }}
	if err := k.Record(context.Background(), Step{Machine: "10.0.0.3", State: RolledBack, Reason: ReasonGates}); err != nil {
		t.Fatal(err)
	}
	e := cr.events[0]
	if e.Namespace != "minosd-system" || e.GenerateName != "minosd-agent-apply-" || e.Name != "" ||
		e.InvolvedObject != (corev1.ObjectReference{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "minosd-system", Name: "minosd-agent"}) ||
		e.Reason != "ApplyRolledBack" || e.Type != corev1.EventTypeWarning ||
		e.Message != "minosd-agent apply: machine 10.0.0.3: rolledBack (gatesFailed)" || e.Count != 1 {
		t.Errorf("the Event is %+v", e)
	}
	_ = k.Record(context.Background(), Step{Machine: "10.0.0.3", State: Confirmed})
	if e := cr.events[1]; e.Type != corev1.EventTypeNormal || e.Message != "minosd-agent apply: machine 10.0.0.3: confirmed" {
		t.Errorf("the Event is %+v", e)
	}
	cr.fail = errors.New("events is forbidden: User \"system:serviceaccount:x\" " + plant)
	if err := k.Record(context.Background(), Step{Machine: "10.0.0.3", State: Applying}); err == nil || strings.Contains(err.Error(), plant) {
		t.Errorf("a refused Event gives %v", err)
	}
}
