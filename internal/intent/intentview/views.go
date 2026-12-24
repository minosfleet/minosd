package intentview

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/minosfleet/minosd/internal/api/httpapi"
	"github.com/minosfleet/minosd/internal/api/server"
	core "github.com/minosfleet/minosd/internal/intent"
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
	// OldForm is the form of an intent an earlier release saved in one
	// that is no more (FormPatches, FormWhole); "" for every other. It is
	// shown and compared with nothing.
	OldForm string
	// Covers are the machines the version covers (its machineIds); a machine of the cluster not among them is not in the
	// configuration: an apply leaves it until it is imported.
	Covers []string
}

// Covered says whether the set covers the machine; every machine where
// there is no set, or one of an old form, which is applied to none.
func (c *Current) Covered(machineID string) bool {
	if c == nil || c.OldForm != "" {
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
	if c.OldForm != "" {
		c.Refused = !ServesOldForm(c.OldForm, c.Patches, c.Layers)
		return
	}
	c.Refused = !ServesSettings(c.Patches, c.Layers)
}

// ReportOf is a machine's report as the API shows it: kept is the newest
// report the agent made for it, nil for none. Without an intent, or
// without a report, or with an intent of an old form, the machine is not
// compared; a report against another
// version than the current one is outdated, and says against which. A
// report against a text this hub refuses is not shown: it may say how a
// place that Talos now redacts compared with the cluster's value. An
// outdated report shows no states: the text it was made against is no
// longer held, so this hub cannot judge it.
func ReportOf(m server.Machine, cur *Current, kept *server.IntentReport) server.IntentReport {
	if cur == nil || kept == nil || cur.Refused || cur.OldForm != "" {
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

// ErrReport is wrapped by every refusal of a report. The words after it
// name a rule, never a path or anything else the agent sent.
var ErrReport = errors.New("intent: the report is refused")

// The fixed messages of an invalid entry, as package intent writes them.
const (
	MsgInvalid = core.MsgInvalid
)

// MsgInvalidAt is package intent's message naming a field.
var MsgInvalidAt = core.MsgInvalidAt
