package intentview

import (
	"errors"
	"fmt"
	core "github.com/minosfleet/minosd/internal/intent"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
)

// The parts of package intent the hub uses beside the views.
var (
	Digest = core.Digest
	Leaves = core.Leaves
)

// MaxPaths is the most paths an intent has.
const MaxPaths = core.MaxPaths

// Path is a field path of an intent.
type Path = core.Path

// Check reads an intent's text as package intent does, with the refused
// parts in the contract's form.
func Check(text string) ([]Path, []server.IntentRefusedPart) {
	paths, refused := checkDetailed(text)
	if refused == nil {
		return paths, nil
	}
	parts := make([]server.IntentRefusedPart, len(refused))
	for i, r := range refused {
		parts[i] = server.IntentRefusedPart{Line: r.Part.Line, Path: r.Part.Path, Reason: server.IntentRefusalReason(r.Part.Reason)}
	}
	return nil, parts
}

// CheckWhole is Check for a text of the whole form: `!kept` is read, a
// written identity value and an image field upgrades own are refused.
func CheckWhole(text string) ([]Path, []server.IntentRefusedPart) {
	paths, refused := core.CheckWholeDetailedWith(text, redaction)
	if refused == nil {
		return paths, nil
	}
	parts := make([]server.IntentRefusedPart, len(refused))
	for i, r := range refused {
		parts[i] = server.IntentRefusedPart{Line: r.Part.Line, Path: r.Part.Path, Reason: server.IntentRefusalReason(r.Part.Reason)}
	}
	return nil, parts
}

// CheckWholeLayer is CheckWhole for a layer of an intent of the whole
// form: it may also remove what broader parts set.
func CheckWholeLayer(text string) ([]Path, []server.IntentRefusedPart) {
	paths, refused := core.CheckWholeLayerDetailedWith(text, redaction)
	if refused == nil {
		return paths, nil
	}
	parts := make([]server.IntentRefusedPart, len(refused))
	for i, r := range refused {
		parts[i] = server.IntentRefusedPart{Line: r.Part.Line, Path: r.Part.Path, Reason: server.IntentRefusalReason(r.Part.Reason)}
	}
	return nil, parts
}

// RefusedDetail is the detail of a 422 for a refused text. It says nothing
// of the text: the parts are in refused.
const RefusedDetail = "the intent's text was refused; refused lists the parts by line, path and reason"

// Refused is the problem document of a refused text.
func Refused(parts []server.IntentRefusedPart) server.IntentProblem {
	p := httpapi.Problem(422, RefusedDetail)
	return server.IntentProblem{Type: p.Type, Title: p.Title, Status: p.Status, Detail: p.Detail, Refused: &parts}
}

// Summaries are the paths of an accepted text with the number of machines
// in each state. While the agent does not report against an intent, every
// machine of the cluster is counted as not compared.
func Summaries(paths []Path, machines int) []server.IntentPathSummary {
	out := make([]server.IntentPathSummary, 0, len(paths))
	for i, p := range paths {
		out = append(out, server.IntentPathSummary{
			Position:    int32(i + 1),
			Document:    p.Document,
			Path:        p.Path,
			NotCompared: int32(machines),
		})
	}
	return out
}

// StoredSummaries are the summaries of a stored text. A text this hub
// refuses now (it was saved before the hub learned to refuse it) is shown
// as its refused parts, each marked refused, never as an empty list.
func StoredSummaries(text string, machines int) []server.IntentPathSummary {
	paths, refused := checkDetailed(text)
	if refused == nil {
		return Summaries(paths, machines)
	}
	out := make([]server.IntentPathSummary, 0, len(refused))
	for i, r := range refused {
		reason := server.IntentRefusalReason(r.Part.Reason)
		path := ""
		if r.Part.Path != nil {
			path = *r.Part.Path
		}
		out = append(out, server.IntentPathSummary{
			Position:    int32(i + 1),
			Document:    r.Document,
			Path:        path,
			NotCompared: int32(machines),
			Refused:     &reason,
		})
	}
	return out
}

// KeepPath reports whether a summary passes the filters of listIntentPaths.
func KeepPath(s server.IntentPathSummary, p server.ListIntentPathsParams) bool {
	if p.Document != nil && len(*p.Document) > 0 && !slices.Contains(*p.Document, s.Document) {
		return false
	}
	if p.PathPrefix != nil && !strings.HasPrefix(s.Path, *p.PathPrefix) {
		return false
	}
	if p.State != nil && len(*p.State) > 0 {
		counts := map[server.IntentPathState]int32{
			server.IntentMatches: s.Matches, server.IntentDiffers: s.Differs,
			server.IntentAbsent: s.Absent, server.IntentInvalid: s.Invalid,
		}
		for _, st := range *p.State {
			if counts[st] > 0 {
				return true
			}
		}
		return false
	}
	return true
}

// PathID is the tie-break of a path summary in a list: its position.
func PathID(s server.IntentPathSummary) string { return fmt.Sprintf("%010d", s.Position) }

// PathSortKey is the key and direction of a sort of listIntentPaths.
func PathSortKey(sort server.IntentPathSort) (key func(server.IntentPathSummary) string, desc bool) {
	switch sort {
	case server.Path, server.MinusPath:
		return func(s server.IntentPathSummary) string { return s.Path }, sort == server.MinusPath
	default:
		return PathID, sort == server.MinusPosition
	}
}

// NotCompared is the report of a machine the agent has not compared.
func NotCompared(m server.Machine) server.IntentReport {
	return server.IntentReport{
		MachineId:  m.Id,
		ClusterId:  m.ClusterId,
		Hostname:   m.Hostname,
		Comparison: server.None,
		Paths:      []server.IntentPathResult{},
	}
}

// KeepReport reports whether a report passes the filters of
// listIntentReports. path and state keep a report when one of its entries
// has one of the paths in one of the states.
func KeepReport(r server.IntentReport, p server.ListIntentReportsParams) bool {
	if p.MachineId != nil && len(*p.MachineId) > 0 && !slices.Contains(*p.MachineId, r.MachineId) {
		return false
	}
	if p.Comparison != nil && len(*p.Comparison) > 0 && !slices.Contains(*p.Comparison, r.Comparison) {
		return false
	}
	paths := p.Path != nil && len(*p.Path) > 0
	states := p.State != nil && len(*p.State) > 0
	if !paths && !states {
		return true
	}
	for _, e := range r.Paths {
		if (!paths || slices.Contains(*p.Path, e.Path)) && (!states || slices.Contains(*p.State, e.State)) {
			return true
		}
	}
	return false
}

// ReportSortKey is the key and direction of a sort of listIntentReports; a
// report not made yet sorts as the earliest time.
func ReportSortKey(sort server.IntentReportSort) (key func(server.IntentReport) string, desc bool) {
	switch sort {
	case server.IntentReportReportedAt, server.IntentReportReportedAtDesc:
		return func(r server.IntentReport) string {
			if r.ReportedAt == nil {
				return ""
			}
			return r.ReportedAt.UTC().Format("2006-01-02T15:04:05.000000000Z")
		}, sort == server.IntentReportReportedAtDesc
	default:
		return func(r server.IntentReport) string { return r.Hostname }, sort == server.IntentReportHostnameDesc
	}
}

// Current is the version and digest of a cluster's intent as the hub holds
// it; a nil *Current is a cluster without an intent.
type Current struct {
	Version int64
	Digest  string
	// Patches is the stored text, judged outside the store's transaction.
	Patches string
	// Layers are the texts of its targeted layers, judged with Patches.
	Layers []string
	// Refused says that this hub refuses the stored text or one of its
	// layers (Serves): no report stands against it, and every machine is
	// not compared.
	Refused bool
	// Whole says that the intent is of the whole form: its text and layers
	// are judged by the checks of that form (CheckWhole, CheckWholeLayer).
	Whole bool
	// Settings says that the intent is of the settings form: judged by
	// the checks of that form (ServesSettings).
	Settings bool
	// Covers are the machines a version of the whole or the settings form
	// covers (its
	// machineIds); a machine of the cluster not among them is not in the
	// configuration: an apply leaves it until it is imported.
	Covers []string
}

// Covered says whether the set reaches the machine: every machine for a
// set of the patches form or no set, the machines it covers for the whole
// and the settings form.
func (c *Current) Covered(machineID string) bool {
	if c == nil || !c.Whole && !c.Settings {
		return true
	}
	for _, id := range c.Covers {
		if id == machineID {
			return true
		}
	}
	return false
}

// Judge sets Refused: whether this hub refuses the text or any layer. The
// verdict of a text is kept by the process.
func (c *Current) Judge() {
	if c.Settings {
		c.Refused = !ServesSettings(c.Patches, c.Layers)
		return
	}
	if c.Whole {
		c.Refused = !ServesWhole(c.Patches, c.Layers)
		return
	}
	c.Refused = c.Patches != "" && !Serves(c.Patches)
	for _, l := range c.Layers {
		if c.Refused {
			return
		}
		// A layer of removals only has no text to judge.
		c.Refused = l != "" && !Serves(l)
	}
}

// ReportOf is a machine's report as the API shows it: kept is the newest
// report the agent made for it, nil for none. Without an intent, or
// without a report, the machine is not compared; a report against another
// version than the current one is outdated, and says against which. A
// report against a text this hub refuses is not shown: it may say how a
// place that Talos now redacts compared with the cluster's value. An
// outdated report shows no states: the text it was made against is no
// longer held, so this hub cannot judge it.
func ReportOf(m server.Machine, cur *Current, kept *server.IntentReport) server.IntentReport {
	if cur == nil || kept == nil || cur.Refused {
		return NotCompared(m)
	}
	if kept.Comparison == server.None {
		// Not compared, and why, while that was said of this version.
		r := NotCompared(m)
		if kept.IntentVersion != nil && *kept.IntentVersion == cur.Version {
			r.NotCompared = kept.NotCompared
		}
		return r
	}
	r := *kept
	r.MachineId, r.ClusterId, r.Hostname = m.Id, m.ClusterId, m.Hostname
	r.Comparison = server.Outdated
	if r.IntentVersion != nil && *r.IntentVersion == cur.Version && r.IntentDigest != nil && *r.IntentDigest == cur.Digest {
		r.Comparison = server.Current
	}
	if r.Paths == nil || r.Comparison != server.Current {
		r.Paths = []server.IntentPathResult{}
	}
	if r.Comparison != server.Current {
		r.IntentDigest, r.UnnamedExtra = nil, nil
	}
	return r
}

// Count moves each machine whose report is current from not compared into
// the count of its state, path by path. Summaries of a refused text are
// left as they are: nothing is compared against a text the hub refuses.
func Count(sums []server.IntentPathSummary, reports []server.IntentReport) {
	at := map[Path]int{}
	for i, s := range sums {
		if s.Refused != nil {
			return
		}
		at[Path{Document: s.Document, Path: s.Path}] = i
	}
	for _, r := range reports {
		if r.Comparison != server.Current {
			continue
		}
		for _, e := range r.Paths {
			i, ok := at[Path{Document: e.Document, Path: e.Path}]
			if !ok || sums[i].NotCompared == 0 {
				continue
			}
			switch e.State {
			case server.IntentMatches:
				sums[i].Matches++
			case server.IntentDiffers:
				sums[i].Differs++
			case server.IntentAbsent:
				sums[i].Absent++
			case server.IntentInvalid:
				sums[i].Invalid++
			default:
				continue
			}
			sums[i].NotCompared--
		}
	}
}

// ErrReport is wrapped by every refusal of CheckReport. The words after it
// name a rule, never a path or anything else the agent sent.
var ErrReport = errors.New("intent: the report is refused")

// CheckReport holds an agent's entries against the text of the intent
// they claim to be compared with: one entry for each path the text names,
// each once and no other, a state of the enum, and a message only for an
// invalid entry and only in one of the fixed forms. It returns the entries
// in the order of the text.
func CheckReport(text, tag string, entries []server.IntentPathResult) ([]server.IntentPathResult, error) {
	paths, refused := checkDetailed(text)
	if refused != nil {
		return nil, fmt.Errorf("%w: the intent is refused by this hub, so nothing is compared against it", ErrReport)
	}
	return CheckReportPaths(paths, tag, entries)
}

// CheckReportPaths is CheckReport on the paths of a text already read.
func CheckReportPaths(paths []Path, tag string, entries []server.IntentPathResult) ([]server.IntentPathResult, error) {
	if len(entries) != len(paths) {
		return nil, fmt.Errorf("%w: it does not hold one entry for each path of the intent", ErrReport)
	}
	got := make(map[Path]server.IntentPathResult, len(entries))
	for _, e := range entries {
		p := Path{Document: e.Document, Path: e.Path}
		if _, twice := got[p]; twice {
			return nil, fmt.Errorf("%w: a path is reported twice", ErrReport)
		}
		got[p] = e
	}
	out := make([]server.IntentPathResult, 0, len(paths))
	for _, p := range paths {
		e, ok := got[p]
		if !ok {
			return nil, fmt.Errorf("%w: it names a path the intent does not name", ErrReport)
		}
		switch e.State {
		case server.IntentMatches, server.IntentDiffers, server.IntentAbsent:
			if e.Message != nil {
				return nil, fmt.Errorf("%w: a message on an entry that is not invalid", ErrReport)
			}
		case server.IntentInvalid:
			if e.Message != nil && !core.ValidMessage(*e.Message, e.Document, e.Path, tag) {
				return nil, fmt.Errorf("%w: a message that is not one of the fixed forms", ErrReport)
			}
		default:
			return nil, fmt.Errorf("%w: a state that is not one of the four", ErrReport)
		}
		out = append(out, e)
	}
	return out, nil
}

// The fixed messages of an invalid entry, as package intent writes them.
const (
	MsgInvalid = core.MsgInvalid
)

// MsgInvalidAt is package intent's message naming a field.
var MsgInvalidAt = core.MsgInvalidAt
