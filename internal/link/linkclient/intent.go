package linkclient

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"regexp"
	"slices"

	"connectrpc.com/connect"

	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/machinekeys"
)

var (
	// ErrUnimplemented says that the hub has no such call: it is of a
	// version before it. The agent asks no more until its next session.
	ErrUnimplemented = errors.New("linkclient: the hub does not have this call")
	// ErrIntentChanged says that the hub holds another version of the
	// intent than the report names, or none: the report was not kept, and
	// the intent is read again.
	ErrIntentChanged = errors.New("linkclient: the hub holds another version of the intent")
	// ErrIntentTooLarge says that the hub's answer to a read of the intent
	// was larger than the agent reads: nothing of it was taken. A hub of
	// this version keeps no such intent and gives none; an earlier hub
	// may have kept one.
	ErrIntentTooLarge = errors.New("linkclient: the hub's intent is larger than the agent reads of one answer")
)

// Intent is the owner's intent for this agent's cluster, as the hub holds
// it: the text that reaches every machine and the targeted layers, in the
// order they take effect. The agent compares each machine with the parts
// that reach it, and in the manage mode applies them on the owner's
// request.
type Intent struct {
	// Patches is the text; empty for an intent of layers only.
	Patches string
	Version uint64
	// Digest names the whole set with the version: the text's digest when
	// there is no layer.
	Digest string
	Layers []Layer
	// Removals are the fields a revert removes beside the text;
	// given only to an agent that said in its Hello that it takes them.
	Removals []Removal
	// Whole says that the intent is of the whole form: the text and the
	// layers are a machine's configuration, narrower over broader. Given
	// only to an agent that said in its Hello that it compares it.
	Whole bool
	// Settings says that the intent is of the settings form: the text and
	// the layers are differences from Talos's generated base of Contract
	// (talosbase's settings texts), narrower over broader. Given only to
	// an agent that said in its Hello that it builds it.
	Settings bool
	// Contract is the base's version contract, as "1.14": only with
	// Settings, and never empty then.
	Contract string
	// Members, of an intent of the settings form saved from a description,
	// are the machines it is of, by keys: an apply writes only a machine a
	// member's keys give now, alone, and the hub resolved the member to.
	// None for every other intent. Given only to an agent that said in its
	// Hello that it matches them.
	Members []Member
}

// Member is a machine an intent is of: its id (the described machine's
// name), its keys with its role, and Machine, the address the hub
// resolved it to ("" for none).
type Member struct {
	ID      string
	Keys    machinekeys.Keys
	Machine string
}

// maxMembers is the most members an intent has: a description names at
// most 1000 machines.
const maxMembers = 1000

// memberForm is the form of a member's id: a described machine's name.
var memberForm = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,61}[a-z0-9])?$`)

// readMember takes a member of the hub's answer, only in its form: an id
// of a name's form, keys in the form the hub keeps them with a role, and a
// resolved address in its normal form or none.
func readMember(m *linkv1alpha1.IntentMember) (Member, bool) {
	k := m.GetMatch()
	keys := machinekeys.Keys{Hostname: k.GetHostname(), Address: k.GetAddress(), MAC: k.GetMac(), Serial: k.GetSerial(), Role: k.GetRole()}
	checked, problem := machinekeys.Check(keys)
	if !memberForm.MatchString(m.GetId()) || problem != "" || checked != keys || keys.Role == "" {
		return Member{}, false
	}
	if r := k.GetResolved(); r != "" {
		if a, ok := machinekeys.NormalAddress(r); !ok || a != r {
			return Member{}, false
		}
	}
	return Member{ID: m.GetId(), Keys: keys, Machine: k.GetResolved()}, true
}

// Removal is a field an intent removes (the revert of an apply): the
// document's identity, all empty for the machine configuration, and the
// field names from the document's root. The agent checks each one before
// it compares or applies (intent.RemovalLeaves).
type Removal struct {
	APIVersion, Kind, Name string
	Names                  []string
}

// The ranks of a layer's target.
const (
	RankRole    = 1
	RankLabels  = 2
	RankMachine = 3
)

// Layer is a targeted layer of the intent. Exactly one of Role, Labels and
// Machine says what it reaches: by Rank, a role ("controlplane" or
// "worker"), node labels (every one equal), or the machine the agent's
// snapshots name by the address Machine; a machine layer with no address
// reaches no machine. A layer that names its machine by keys has Match,
// and Machine is the address the hub resolved them to: the agent holds the
// layer to it only while its own match of the keys gives that machine
// alone (compare.HoldMatches).
type Layer struct {
	ID       string
	Rank     int
	Position int32
	Role     string
	Labels   map[string]string
	Machine  string
	Match    *machinekeys.Keys
	Patches  string
	// Removals are the fields the layer removes; Patches may then be
	// empty.
	Removals []Removal
}

// readRemovals takes removals of the hub's answer, only in their form:
// each names at least one field. The agent checks them whole before it
// compares or applies.
func readRemovals(rs []*linkv1alpha1.IntentRemoval) ([]Removal, bool) {
	if len(rs) == 0 {
		return nil, true
	}
	out := make([]Removal, 0, len(rs))
	for _, r := range rs {
		if len(r.GetNames()) == 0 {
			return nil, false
		}
		out = append(out, Removal{APIVersion: r.GetApiVersion(), Kind: r.GetKind(), Name: r.GetName(), Names: slices.Clone(r.GetNames())})
	}
	return out, true
}

// layerForm is the form of a layer's id.
var layerForm = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

// readLayer takes a layer of the hub's answer, only in its form: its text
// is there and is the one its digest names, its rank is that of its target.
func readLayer(l *linkv1alpha1.IntentLayer) (Layer, bool) {
	out := Layer{ID: l.GetId(), Rank: int(l.GetRank()), Position: l.GetPosition(), Patches: l.GetPatches()}
	removals, ok := readRemovals(l.GetRemovals())
	if !ok || !layerForm.MatchString(out.ID) || (out.Patches == "" && len(removals) == 0) || len(out.Patches) > maxLayerBytes || l.GetDigest() != textDigest(out.Patches) {
		return Layer{}, false
	}
	out.Removals = removals
	switch t := l.GetTarget().(type) {
	case *linkv1alpha1.IntentLayer_Role:
		out.Role = t.Role.GetRole()
		if out.Rank != RankRole || (out.Role != "controlplane" && out.Role != "worker") {
			return Layer{}, false
		}
	case *linkv1alpha1.IntentLayer_Labels:
		out.Labels = t.Labels.GetLabels()
		if out.Rank != RankLabels || len(out.Labels) == 0 {
			return Layer{}, false
		}
	case *linkv1alpha1.IntentLayer_Machine:
		out.Machine = t.Machine.GetAddress()
		if out.Rank != RankMachine {
			return Layer{}, false
		}
	case *linkv1alpha1.IntentLayer_Match:
		// Keys in the form the hub keeps them, and nothing else: a key
		// this agent would read otherwise is not matched.
		m := t.Match
		keys := machinekeys.Keys{Hostname: m.GetHostname(), Address: m.GetAddress(), MAC: m.GetMac(), Serial: m.GetSerial(), Role: m.GetRole()}
		checked, problem := machinekeys.Check(keys)
		if out.Rank != RankMachine || problem != "" || checked != keys {
			return Layer{}, false
		}
		if r := m.GetResolved(); r != "" {
			if a, ok := machinekeys.NormalAddress(r); !ok || a != r {
				return Layer{}, false
			}
		}
		out.Match, out.Machine = &keys, m.GetResolved()
	default:
		return Layer{}, false
	}
	return out, true
}

// maxLayerBytes is the contract's bound on a text.
const maxLayerBytes = 256 << 10

func textDigest(text string) string {
	sum := sha256.Sum256([]byte(text))
	return "sha256:" + hex.EncodeToString(sum[:])
}

// PathState is how a field path of the intent stands on a machine.
type PathState int

// The four states, as the link numbers them.
const (
	Matches PathState = PathState(linkv1alpha1.IntentPathState_INTENT_PATH_STATE_MATCHES)
	Differs PathState = PathState(linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS)
	Absent  PathState = PathState(linkv1alpha1.IntentPathState_INTENT_PATH_STATE_ABSENT)
	Invalid PathState = PathState(linkv1alpha1.IntentPathState_INTENT_PATH_STATE_INVALID)
	// Extra is only in a report of the whole form: the machine holds the
	// path and the rendering does not.
	Extra PathState = PathState(linkv1alpha1.IntentPathState_INTENT_PATH_STATE_EXTRA)
)

func (s PathState) String() string {
	switch s {
	case Matches:
		return "matches"
	case Differs:
		return "differs"
	case Absent:
		return "absent"
	case Invalid:
		return "invalid"
	case Extra:
		return "extra"
	}
	return "unknown"
}

// PathResult is one field path of the intent on one machine; Message only
// with Invalid.
type PathResult struct {
	Document, Path string
	State          PathState
	Message        string
	// Layer is the id of the layer the path came from, "" for the text.
	Layer string
	// Changed: the machine held another value there at its last comparison
	// the hub took in this session, and no apply of this agent wrote to it
	// since.
	Changed bool
}

// NotComparedReason is why a machine could not be compared, as the
// protocol says it.
type NotComparedReason int

// The reasons of a machine not compared.
const (
	NotRead         = NotComparedReason(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOT_READ)
	NotJudged       = NotComparedReason(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOT_JUDGED)
	TooLarge        = NotComparedReason(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_TOO_LARGE)
	NothingReaches  = NotComparedReason(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOTHING_REACHES)
	IntentRefused   = NotComparedReason(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_INTENT_REFUSED)
	ReportRefused   = NotComparedReason(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_REPORT_REFUSED)
	SecretElsewhere = NotComparedReason(linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_SECRET_ELSEWHERE)
)

// IntentReport is how one machine stands against a version of the intent.
type IntentReport struct {
	Machine       string
	IntentVersion uint64
	IntentDigest  string
	TalosVersion  string
	Paths         []PathResult
	// NotCompared says that the machine could not be compared with this
	// version: the hub then keeps no report of it. Paths is empty. Why
	// says for what reason.
	NotCompared bool
	Why         NotComparedReason
	// Whole: a report of the whole form. Paths holds only what does not
	// match; Reached the role and label layers that reached the machine;
	// Unnamed the Extra paths not named.
	Whole   bool
	Reached []string
	Unnamed uint32
	// Values is the agent's keyed digest of what the machine holds at the
	// paths that do not match (intent.ReadDigestForm); "" without one.
	Values string
}

var digestForm = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)

// maxContractBytes bounds an intent's contract: a Talos minor line, as
// "1.14".
const maxContractBytes = 16

// unimplemented turns the answer of a hub without the call into
// ErrUnimplemented; every other failure is the attempt's.
func unimplemented(try *attempt, call string, err error) error {
	if try.reason == "" && connect.CodeOf(err) == connect.CodeUnimplemented {
		return ErrUnimplemented
	}
	return try.failed(call, true, err)
}

// Intent reads the intent of this agent's cluster in the session of the
// epoch and the stream. ok is false when the cluster has none. ErrFenced:
// the session is not the active one. ErrUnimplemented: the hub has no
// such call.
func (c *Client) Intent(ctx context.Context, epoch uint64, stream string) (in Intent, ok bool, err error) {
	if _, err := c.ready(); err != nil {
		return Intent{}, false, err
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.intentLink.Intent(ctx, connect.NewRequest(&linkv1alpha1.IntentRequest{Epoch: epoch, Stream: stream}))
	if err != nil {
		if try.reason == "" && connect.CodeOf(err) == connect.CodeResourceExhausted {
			// The answer passed maxIntentAnswerBytes on the agent's side:
			// the hub refuses with a reason word, never with this code.
			return Intent{}, false, ErrIntentTooLarge
		}
		return Intent{}, false, unimplemented(try, "intent", err)
	}
	switch r := resp.Msg.GetReply().(type) {
	case *linkv1alpha1.IntentResponse_None:
		return Intent{}, false, nil
	case *linkv1alpha1.IntentResponse_Fenced:
		return Intent{}, false, ErrFenced
	case *linkv1alpha1.IntentResponse_Intent:
		in, ok := readIntent(r.Intent)
		if !ok {
			return Intent{}, false, ErrBadAnswer
		}
		return in, true, nil
	}
	return Intent{}, false, ErrBadAnswer
}

// readIntent reads an intent the hub gave; ok is false when it is not one
// this agent takes: a field out of form, a form it does not know, a
// contract beside a form other than settings or none beside settings.
func readIntent(i *linkv1alpha1.ClusterIntent) (Intent, bool) {
	removals, ok := readRemovals(i.GetRemovals())
	if !ok || i.GetVersion() == 0 || (i.GetPatches() == "" && len(i.GetLayers()) == 0 && len(removals) == 0 && len(i.GetMembers()) == 0) || !digestForm.MatchString(i.GetDigest()) {
		return Intent{}, false
	}
	switch i.GetForm() {
	case "", "whole", "settings":
	default:
		// A form this agent does not know: it compares nothing.
		return Intent{}, false
	}
	in := Intent{Patches: i.GetPatches(), Version: i.GetVersion(), Digest: i.GetDigest(), Removals: removals,
		Whole: i.GetForm() == "whole", Settings: i.GetForm() == "settings"}
	if (in.Whole || in.Settings) && len(removals) > 0 {
		return Intent{}, false
	}
	// A contract belongs to the settings form alone, and that form
	// never comes without one.
	if in.Settings != (i.GetContract() != "") || len(i.GetContract()) > maxContractBytes {
		return Intent{}, false
	}
	in.Contract = i.GetContract()
	seen := map[string]bool{}
	for _, l := range i.GetLayers() {
		ly, ok := readLayer(l)
		if !ok || seen[ly.ID] {
			return Intent{}, false
		}
		seen[ly.ID] = true
		in.Layers = append(in.Layers, ly)
	}
	// Members are of the settings form alone.
	if len(i.GetMembers()) > 0 && !in.Settings || len(i.GetMembers()) > maxMembers {
		return Intent{}, false
	}
	named := map[string]bool{}
	for _, m := range i.GetMembers() {
		mb, ok := readMember(m)
		if !ok || named[mb.ID] {
			return Intent{}, false
		}
		named[mb.ID] = true
		in.Members = append(in.Members, mb)
	}
	return in, true
}

// ReportIntent sends one machine's comparison in the session of the epoch
// and the stream. nil: kept. ErrIntentChanged: the hub holds another
// version. ErrReportRefused: the hub refused what it carries. ErrFenced and
// ErrUnimplemented as for Intent.
func (c *Client) ReportIntent(ctx context.Context, epoch uint64, stream string, r IntentReport) error {
	if _, err := c.ready(); err != nil {
		return err
	}
	req := &linkv1alpha1.IntentReportRequest{Epoch: epoch, Stream: stream, Machine: r.Machine,
		IntentVersion: r.IntentVersion, IntentDigest: r.IntentDigest, TalosVersion: r.TalosVersion, NotCompared: r.NotCompared,
		Whole: r.Whole, ReachedLayers: r.Reached, Unnamed: r.Unnamed, ValuesDigest: r.Values,
		NotComparedReason: linkv1alpha1.NotComparedReason(r.Why)}
	for _, p := range r.Paths {
		req.Paths = append(req.Paths, &linkv1alpha1.IntentPathResult{Document: p.Document, Path: p.Path,
			State: linkv1alpha1.IntentPathState(p.State), Message: p.Message, Layer: p.Layer, Changed: p.Changed})
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.IntentReport(ctx, connect.NewRequest(req))
	if err != nil {
		return unimplemented(try, "intent report", err)
	}
	switch resp.Msg.GetReply().(type) {
	case *linkv1alpha1.IntentReportResponse_Taken:
		return nil
	case *linkv1alpha1.IntentReportResponse_Changed:
		return ErrIntentChanged
	case *linkv1alpha1.IntentReportResponse_Fenced:
		return ErrFenced
	}
	return ErrBadAnswer
}

// MatchState is how a layer's keys stand against the machines, as
// IntentMatch says it.
type MatchState int

// The states of MatchState, as machinekeys.Match gives them.
const (
	MatchMatched MatchState = MatchState(linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_MATCHED)
	MatchNone    MatchState = MatchState(linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_NONE)
	MatchSeveral MatchState = MatchState(linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_SEVERAL)
	MatchUnread  MatchState = MatchState(linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_UNREAD)
	// MatchOtherRole: one machine has the keys and is not of the role the
	// layer says.
	MatchOtherRole MatchState = MatchState(linkv1alpha1.IntentMatchState_INTENT_MATCH_STATE_OTHER_ROLE)
)

// MatchOutcome is what the agent says of one layer that names its machine
// by keys, or of a member when Member is set (Layer is then the member's
// id): Machines are the addresses of the machines that have the keys, one
// when matched or of another role, each when several (a member's first
// MaxMemberSeveral). Never a key.
type MatchOutcome struct {
	Layer    string
	State    MatchState
	Machines []string
	Member   bool
}

// MaxMemberSeveral is the most machines an outcome of a member names when
// several have its keys: the link takes no more.
const MaxMemberSeveral = 8

// IntentMatch says, in the session of the epoch and the stream, which
// machine each layer of the intent's version that names its machine by
// keys matches. nil: kept. ErrIntentChanged: the hub holds another
// version. ErrReportRefused: the hub refused what it carries. ErrFenced and
// ErrUnimplemented as for Intent.
func (c *Client) IntentMatch(ctx context.Context, epoch uint64, stream string, version uint64, digest string, outcomes []MatchOutcome) error {
	if _, err := c.ready(); err != nil {
		return err
	}
	// This agent holds every layer that says a role to it (HoldMatches).
	req := &linkv1alpha1.IntentMatchRequest{Epoch: epoch, Stream: stream, IntentVersion: version, IntentDigest: digest, Roles: true}
	for _, o := range outcomes {
		out := &linkv1alpha1.IntentMatchOutcome{Layer: o.Layer, State: linkv1alpha1.IntentMatchState(o.State), Machines: o.Machines}
		if o.Member {
			req.Members = append(req.Members, out)
			continue
		}
		req.Outcomes = append(req.Outcomes, out)
	}
	ctx, try := newAttempt(ctx)
	resp, err := c.link.IntentMatch(ctx, connect.NewRequest(req))
	if err != nil {
		return unimplemented(try, "intent match", err)
	}
	switch resp.Msg.GetReply().(type) {
	case *linkv1alpha1.IntentMatchResponse_Taken:
		return nil
	case *linkv1alpha1.IntentMatchResponse_Changed:
		return ErrIntentChanged
	case *linkv1alpha1.IntentMatchResponse_Fenced:
		return ErrFenced
	}
	return ErrBadAnswer
}

// Agrees says whether the intent already holds each layer by keys to what
// the outcomes say: the one matched machine, or none. When it does not,
// the hub holds the layers anew once it takes the outcomes, and a
// comparison with this intent would leave out a layer the hub now counts.
func (in Intent) Agrees(outcomes []MatchOutcome) bool {
	held := map[string]string{}
	for _, l := range in.Layers {
		if l.Match != nil {
			held[l.ID] = l.Machine
		}
	}
	heldMember := map[string]string{}
	for _, m := range in.Members {
		heldMember[m.ID] = m.Machine
	}
	for _, o := range outcomes {
		want := ""
		if o.State == MatchMatched && len(o.Machines) == 1 {
			want = o.Machines[0]
		}
		if o.Member {
			if heldMember[o.Layer] != want {
				return false
			}
			continue
		}
		if held[o.Layer] != want {
			return false
		}
	}
	return true
}
