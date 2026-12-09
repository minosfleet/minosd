package linkclient

import (
	"context"
	"errors"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"math"
	"net/netip"
	"regexp"
	"time"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// ApplyStopHeader is the header by which the hub's refusal of a report
// asks the agent to stop the run.
const ApplyStopHeader = "Minosd-Apply-Stop"

// ErrApplyUnknown says that the hub has no such apply request of this
// agent's cluster: the agent stops the run and reports it no more.
var ErrApplyUnknown = errors.New("linkclient: the hub has no such apply request")

// ApplyOffer is an apply request the owner made through the API: apply
// this version of the intent.
type ApplyOffer struct {
	Request       string
	IntentVersion uint64
	IntentDigest  string
	// Machines, when not empty, limits the request to the machines named
	// by these addresses: every other machine is left as it is.
	Machines []string
	// BatchCount or BatchPercent, when not zero, is how many workers go at
	// once after the first worker: machines, or a percentage of the chosen
	// workers; at most one of them, each from 1 to MaxBatch.
	BatchCount, BatchPercent int
	// Acknowledged are the warnings the request acknowledged
	// (acknowledgedWords): the words of livelist's list the offer named,
	// each once.
	Acknowledged []livelist.Word
	// Update, when not nil, is an agent update instead of an apply
	// request: every other field is empty.
	Update *UpdateOffer
	// Upgrade, when not nil, is an upgrade request instead of an apply
	// request, and Resume the resume of the upgrade request the agent
	// paused: every other field is empty. Only Poll with upgrades gives
	// them.
	Upgrade *UpgradeOffer
	Resume  *UpgradeResume
}

// maxAcknowledged is the most words an offer's acknowledgement is read
// for: the list has fewer.
const maxAcknowledged = 32

// acknowledgedWords are the words of livelist's list an offer
// acknowledged, each once, in the list's order. A word the agent does not
// know is passed over (no change of the agent's carries it), and so is the
// rest of an acknowledgement longer than maxAcknowledged: an offer can
// only acknowledge too little.
func acknowledgedWords(o *linkv1alpha1.ApplyOffer) []livelist.Word {
	var cs []livelist.Class
	for i, w := range o.GetAcknowledgedWarnings() {
		if i >= maxAcknowledged {
			break
		}
		if livelist.IsWord(w) {
			cs = append(cs, livelist.Class{Words: []livelist.Word{livelist.Word(w)}})
		}
	}
	return livelist.Union(cs...)
}

// MaxBatch is the largest batch count and percentage an offer may carry.
const MaxBatch = 50

// batchForm says whether an offer's batch is in the form the agent takes.
func batchForm(o *linkv1alpha1.ApplyOffer) bool {
	c, p := o.GetBatchCount(), o.GetBatchPercent()
	return (c == 0 || p == 0) && c <= MaxBatch && p <= MaxBatch
}

// maxChosen is the most machines an offer may name: the bound of a report.
const maxChosen = 256

// chosenForm says whether the machines of an offer limited to them are in
// the form the agent takes: at least one, each an address without a zone
// written as Go writes it, each once.
func chosenForm(ms []string) bool {
	if len(ms) == 0 || len(ms) > maxChosen {
		return false
	}
	seen := map[string]bool{}
	for _, m := range ms {
		a, err := netip.ParseAddr(m)
		if err != nil || a.Zone() != "" || a.String() != m || seen[m] {
			return false
		}
		seen[m] = true
	}
	return true
}

// MachineStep is one machine of a rollout: its state and reason are words
// of the engine's closed lists.
type MachineStep struct {
	Machine        string
	ControlPlane   bool
	State, Reason  string
	Started, Ended time.Time
	// Steps are the machine's log, in order; StepsLeftOut how many were
	// left out past its bound.
	Steps        []ApplyLogStep
	StepsLeftOut int
}

// ApplyLogStep is one step of a machine's log: every word is of the
// engine's closed lists, and the paths are the intent's own.
type ApplyLogStep struct {
	Step, Outcome, Reason string
	At                    time.Time
	Gate, GateMachine     string
	Seconds               int
	Paths                 []ApplyLogPath
	PathsLeftOut          int
}

// ApplyLogPath is a field path of the intent, as the hub's API names it.
type ApplyLogPath struct {
	Document, Path string
}

// logSteps is a machine's log in the link's form.
func logSteps(in []ApplyLogStep) []*linkv1alpha1.ApplyLogStep {
	if len(in) == 0 {
		return nil
	}
	out := make([]*linkv1alpha1.ApplyLogStep, 0, len(in))
	for _, s := range in {
		ls := &linkv1alpha1.ApplyLogStep{Step: s.Step, Outcome: s.Outcome, AtMicros: micros(s.At), Reason: s.Reason, Gate: s.Gate,
			GateMachine: s.GateMachine, Seconds: count32(s.Seconds), PathsLeftOut: count32(s.PathsLeftOut)}
		for _, p := range s.Paths {
			ls.Paths = append(ls.Paths, &linkv1alpha1.ApplyLogPath{Document: p.Document, Path: p.Path})
		}
		out = append(out, ls)
	}
	return out
}

// count32 is a count in the link's form: never below 0, at most the
// largest uint32.
func count32(n int) uint32 {
	switch {
	case n <= 0:
		return 0
	case uint64(n) > math.MaxUint32:
		return math.MaxUint32
	}
	return uint32(n)
}

// ApplyProgress is a report of the request the agent runs. Ended says that
// the run ended: Machines are as they ended, or Refused says why it reached
// no machine.
type ApplyProgress struct {
	Request  string
	Ended    bool
	Machines []MachineStep
	Refused  string
}

var requestForm = regexp.MustCompile(`^ar-[0-9a-f]{24}$`)

// ApplyPoll asks for the next apply request of this agent's cluster in the
// session of the epoch and the stream. ok is false when none waits.
// ErrFenced: the session is not the active one. ErrUnimplemented: the hub
// has no such call.
func (c *Client) ApplyPoll(ctx context.Context, epoch uint64, stream string) (offer ApplyOffer, ok bool, err error) {
	return c.Poll(ctx, epoch, stream, false)
}

// Poll is ApplyPoll for an agent that says whether it runs upgrade
// requests: with upgrades false an upgrade request or its resume is not an
// answer the agent reads (ErrBadAnswer), as it is for an agent of a
// version without them.
func (c *Client) Poll(ctx context.Context, epoch uint64, stream string, upgrades bool) (offer ApplyOffer, ok bool, err error) {
	if _, err := c.ready(); err != nil {
		return ApplyOffer{}, false, err
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.ApplyPoll(ctx, connect.NewRequest(&linkv1alpha1.ApplyPollRequest{Epoch: epoch, Stream: stream}))
	if err != nil {
		return ApplyOffer{}, false, unimplemented(try, "apply poll", err)
	}
	switch r := resp.Msg.GetReply().(type) {
	case *linkv1alpha1.ApplyPollResponse_None:
		return ApplyOffer{}, false, nil
	case *linkv1alpha1.ApplyPollResponse_Fenced:
		return ApplyOffer{}, false, ErrFenced
	case *linkv1alpha1.ApplyPollResponse_Offer:
		o := r.Offer
		// An offer of every machine names none: one that names some is not
		// an answer of the protocol, and is not run at all.
		if !requestForm.MatchString(o.GetRequest()) || o.GetIntentVersion() == 0 || !digestForm.MatchString(o.GetIntentDigest()) || len(o.GetMachines()) != 0 || !batchForm(o) {
			return ApplyOffer{}, false, ErrBadAnswer
		}
		return ApplyOffer{Request: o.GetRequest(), IntentVersion: o.GetIntentVersion(), IntentDigest: o.GetIntentDigest(),
			BatchCount: int(o.GetBatchCount()), BatchPercent: int(o.GetBatchPercent()), Acknowledged: acknowledgedWords(o)}, true, nil
	case *linkv1alpha1.ApplyPollResponse_Chosen:
		o := r.Chosen
		if !requestForm.MatchString(o.GetRequest()) || o.GetIntentVersion() == 0 || !digestForm.MatchString(o.GetIntentDigest()) || !chosenForm(o.GetMachines()) || !batchForm(o) {
			return ApplyOffer{}, false, ErrBadAnswer
		}
		return ApplyOffer{Request: o.GetRequest(), IntentVersion: o.GetIntentVersion(), IntentDigest: o.GetIntentDigest(),
			Machines: append([]string(nil), o.GetMachines()...), BatchCount: int(o.GetBatchCount()), BatchPercent: int(o.GetBatchPercent()),
			Acknowledged: acknowledgedWords(o)}, true, nil
	case *linkv1alpha1.ApplyPollResponse_Update:
		return updateOffer(r.Update)
	case *linkv1alpha1.ApplyPollResponse_Upgrade:
		if upgrades {
			return upgradeOffer(r.Upgrade, c.kubernetes)
		}
	case *linkv1alpha1.ApplyPollResponse_UpgradeResume:
		if upgrades {
			return upgradeResume(r.UpgradeResume)
		}
	}
	return ApplyOffer{}, false, ErrBadAnswer
}

func micros(t time.Time) int64 {
	if t.IsZero() {
		return 0
	}
	return t.UnixMicro()
}

// ReportApply sends a report of the request the agent runs. stop says that
// the agent stops the run: it was canceled, or the hub no longer follows
// it; a refusal of the report says it too. ErrApplyUnknown: the hub has no such request. ErrReportRefused: the
// hub refused what it carries. ErrFenced and ErrUnimplemented as for
// ApplyPoll.
func (c *Client) ReportApply(ctx context.Context, epoch uint64, stream string, p ApplyProgress) (stop bool, err error) {
	if _, err := c.ready(); err != nil {
		return false, err
	}
	req := &linkv1alpha1.ApplyProgressRequest{Epoch: epoch, Stream: stream, Request: p.Request, Refused: p.Refused,
		Phase: linkv1alpha1.ApplyPhase_APPLY_PHASE_RUNNING}
	if p.Ended {
		req.Phase = linkv1alpha1.ApplyPhase_APPLY_PHASE_ENDED
	}
	for _, m := range p.Machines {
		req.Machines = append(req.Machines, &linkv1alpha1.MachineStep{Machine: m.Machine, ControlPlane: m.ControlPlane,
			State: m.State, Reason: m.Reason, StartedMicros: micros(m.Started), EndedMicros: micros(m.Ended),
			Steps: logSteps(m.Steps), StepsLeftOut: count32(m.StepsLeftOut)})
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.ApplyProgress(ctx, connect.NewRequest(req))
	if err != nil {
		var cerr *connect.Error
		stop := errors.As(err, &cerr) && cerr.Meta().Get(ApplyStopHeader) == "1"
		return stop, unimplemented(try, "apply report", err)
	}
	switch r := resp.Msg.GetReply().(type) {
	case *linkv1alpha1.ApplyProgressResponse_Taken:
		return r.Taken.GetStop(), nil
	case *linkv1alpha1.ApplyProgressResponse_Unknown:
		return true, ErrApplyUnknown
	case *linkv1alpha1.ApplyProgressResponse_Fenced:
		return false, ErrFenced
	}
	return false, ErrBadAnswer
}

// ApplyWait waits for the hub's word that an apply request of this agent's
// cluster was made or canceled, in the session of the epoch and the
// stream. mark is the mark of the last answer, 0 for none; next is the mark
// to send with the next wait. word says that the agent asks now (it polls,
// or reports the run it has); the answer carries nothing else. ErrFenced
// and ErrUnimplemented as for ApplyPoll.
func (c *Client) ApplyWait(ctx context.Context, epoch uint64, stream string, mark uint64) (word bool, next uint64, err error) {
	if _, err := c.ready(); err != nil {
		return false, 0, err
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.waitLink.ApplyWait(ctx, connect.NewRequest(&linkv1alpha1.ApplyWaitRequest{Epoch: epoch, Stream: stream, Mark: mark}))
	if err != nil {
		return false, 0, unimplemented(try, "apply wait", err)
	}
	switch r := resp.Msg.GetReply().(type) {
	case *linkv1alpha1.ApplyWaitResponse_Word:
		return true, r.Word.GetMark(), nil
	case *linkv1alpha1.ApplyWaitResponse_Quiet:
		return false, r.Quiet.GetMark(), nil
	case *linkv1alpha1.ApplyWaitResponse_Fenced:
		return false, 0, ErrFenced
	}
	return false, 0, ErrBadAnswer
}
