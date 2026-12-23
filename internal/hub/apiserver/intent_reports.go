package apiserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/netip"
	"slices"
	"strings"
	"time"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/hub/events"
	core "github.com/minosfleet/minosd/internal/intent"
	intent "github.com/minosfleet/minosd/internal/intent/intentview"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/store"
)

// What the agent reports of its comparison with the intent (the link's
// IntentReport). The hub keeps the newest report of each machine as a
// cache: a lost hub has the next comparison of the agent.

// ErrIntentReportRefused is wrapped, with content.ErrRefused, by every
// refusal of a report. Its words name a rule, never a value or a
// path the agent sent.
var ErrIntentReportRefused = errors.New("the comparison is refused")

var protoStates = map[linkv1alpha1.IntentPathState]server.IntentPathState{
	linkv1alpha1.IntentPathState_INTENT_PATH_STATE_MATCHES: server.IntentMatches,
	linkv1alpha1.IntentPathState_INTENT_PATH_STATE_DIFFERS: server.IntentDiffers,
	linkv1alpha1.IntentPathState_INTENT_PATH_STATE_ABSENT:  server.IntentAbsent,
	linkv1alpha1.IntentPathState_INTENT_PATH_STATE_INVALID: server.IntentInvalid,
	linkv1alpha1.IntentPathState_INTENT_PATH_STATE_EXTRA:   server.IntentExtra,
}

func reportRefused(rule string) error {
	return fmt.Errorf("%w: %w: %s", content.ErrRefused, ErrIntentReportRefused, rule)
}

// IntentReports holds what the agent link brings of the comparisons. The
// text of an intent is read outside any transaction, through the verdicts
// package intent keeps by the text's own digest (a read takes tens of
// milliseconds); the store's one write transaction only re-checks the
// version and the machine and writes.
type IntentReports struct {
	Store store.Store
	// Events gives where the events of a kept report go; nil for none.
	Events func() events.Publisher
}

// Prepare holds one machine's report of the link against what the hub
// holds, outside any transaction, and returns what writes it in the link's
// transaction. The write re-reads the intent: changed says that it is not of
// the version the report names any more (or the cluster has none), and
// nothing is written. A report that names a version the hub never gave, a
// machine that is not an address or not in the cluster's view, a path the
// intent does not name or a state or a message out of their forms is
// refused whole with an error that wraps content.ErrRefused. A report that
// says the machine was not compared sets the kept one aside; a report equal to
// the kept one writes nothing and announces nothing.
func (r *IntentReports) Prepare(ctx context.Context, clusterID string, req *linkv1alpha1.IntentReportRequest, now time.Time) (
	func(ctx context.Context, q store.Queries) (changed bool, announce func(), err error), error) {
	in, err := reportInput(clusterID, req)
	if err != nil {
		return nil, err
	}
	var (
		cur   intentSet
		found bool
	)
	// An extra path is named only while the cluster allows config imports,
	// as its agent said in its Hello.
	var namesExtra bool
	if err := r.Store.Read(ctx, func(q store.Queries) (err error) {
		if cur, found, err = readIntentSet(ctx, q, clusterID); err != nil || !found {
			return err
		}
		c, err := q.GetCluster(ctx, clusterID)
		if err != nil {
			return err
		}
		namesExtra = c.AgentConfigImport == store.ConfigImportAllowed
		return nil
	}); err != nil {
		return nil, err
	}
	var paths string
	switch {
	case !found || in.version < cur.Version || cur.none():
		return func(context.Context, store.Queries) (bool, func(), error) { return true, nil, nil }, nil
	case in.version > cur.Version:
		return nil, reportRefused("a version of the intent the hub never gave")
	case in.digest != cur.digest:
		return nil, reportRefused("the digest is not that of the version it names")
	case in.whole != heldForm(&cur.ClusterIntent) && !in.notCompared:
		return nil, reportRefused("a report of another form than the intent's")
	case !in.notCompared && in.whole:
		parts, err := cur.wholeParts()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", content.ErrRefused, err)
		}
		check := intent.CheckWholeReport
		if isSettings(&cur.ClusterIntent) {
			check = intent.CheckSettingsReport
		}
		ordered, err := check(parts, in.machineID, in.reached, in.entries, namesExtra)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", content.ErrRefused, err)
		}
		b, err := json.Marshal(ordered)
		if err != nil {
			return nil, err
		}
		paths = string(b)
	case !in.notCompared:
		sources, err := cur.reportSources()
		if err != nil {
			return nil, fmt.Errorf("%w: %w", content.ErrRefused, err)
		}
		ordered, err := intent.CheckSetReport(sources, in.machineID, in.talos, in.entries)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", content.ErrRefused, err)
		}
		b, err := json.Marshal(ordered)
		if err != nil {
			return nil, err
		}
		paths = string(b)
	}
	return func(ctx context.Context, q store.Queries) (bool, func(), error) {
		changed, batch, err := writeReport(ctx, q, in, paths, now)
		if err != nil || batch == nil || r.Events == nil {
			return changed, nil, err
		}
		return changed, func() { batch.Flush(r.Events()) }, nil
	}, nil
}

// reportIn is a report of the link in the API's terms.
type reportIn struct {
	clusterID, machineID string
	version              int64
	digest, talos        string
	notCompared          bool
	// why the machine was not compared; only with notCompared.
	why     server.IntentNotComparedReason
	entries []server.IntentPathResult
	// whole: a report of the whole form, with the layers it says reached
	// the machine.
	whole   bool
	reached []string
	unnamed int64
	// values is the agent's digest of what the machine holds at the paths
	// that do not match; "" for none.
	values string
	// moved are the paths where the agent says the machine held another
	// value at its last comparison (movedAt).
	moved map[string]bool
}

// notComparedReasons are the API's words of the protocol's reasons. One
// this hub does not know is told as not said.
var notComparedReasons = map[linkv1alpha1.NotComparedReason]server.IntentNotComparedReason{
	linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOT_READ:         server.NotRead,
	linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOT_JUDGED:       server.NotJudged,
	linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_TOO_LARGE:        server.TooLarge,
	linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_NOTHING_REACHES:  server.NothingReaches,
	linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_INTENT_REFUSED:   server.IntentRefused,
	linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_REPORT_REFUSED:   server.ReportRefused,
	linkv1alpha1.NotComparedReason_NOT_COMPARED_REASON_SECRET_ELSEWHERE: server.SecretElsewhere,
}

func movedAt(e server.IntentPathResult) string { return e.Document + "\x00" + e.Path }

func reportInput(clusterID string, r *linkv1alpha1.IntentReportRequest) (reportIn, error) {
	in := reportIn{clusterID: clusterID, digest: r.GetIntentDigest(), talos: r.GetTalosVersion(), notCompared: r.GetNotCompared(),
		whole: r.GetWhole(), reached: r.GetReachedLayers(), unnamed: int64(r.GetUnnamed())}
	if r.GetIntentVersion() == 0 || r.GetIntentVersion() > math.MaxInt64 {
		return in, reportRefused("a version out of range")
	}
	in.version = int64(r.GetIntentVersion())
	addr, err := netip.ParseAddr(r.GetMachine())
	if err != nil || addr.Zone() != "" || addr.String() != r.GetMachine() {
		return in, reportRefused("a machine that is not an address")
	}
	in.machineID = MachineID(clusterID, r.GetMachine())
	if in.notCompared {
		if len(r.GetPaths()) > 0 {
			return in, reportRefused("entries in a report of a machine not compared")
		}
		if in.why = notComparedReasons[r.GetNotComparedReason()]; in.why == "" {
			in.why = server.NotSaid
		}
		return in, nil
	}
	if in.values = r.GetValuesDigest(); in.values != "" && !core.ReadDigestForm.MatchString(in.values) {
		return in, reportRefused("a digest of values that is not one")
	}
	if _, ok := allowlist.StringFormats[allowlist.FormatVersion](in.talos); !ok {
		return in, reportRefused("a Talos version that is not one")
	}
	if len(r.GetPaths()) > intent.MaxPaths {
		return in, reportRefused("more entries than an intent has paths")
	}
	for _, e := range r.GetPaths() {
		st, ok := protoStates[e.GetState()]
		if !ok || (st == server.IntentExtra) != (in.whole && st == server.IntentExtra) {
			return in, reportRefused("a state that is not one of the report's form")
		}
		out := server.IntentPathResult{Document: e.GetDocument(), Path: e.GetPath(), State: st}
		if e.GetMessage() != "" {
			out.Message = ptr(e.GetMessage())
		}
		if e.GetLayer() != "" {
			out.LayerId = ptr(e.GetLayer())
		}
		if e.GetChanged() && st != server.IntentMatches {
			if in.moved == nil {
				in.moved = map[string]bool{}
			}
			in.moved[movedAt(out)] = true
		}
		in.entries = append(in.entries, out)
	}
	return in, nil
}

// reportRefresh is how old the kept time of a report may grow before the
// same report received again moves it to the time received. The kept time
// is therefore the last receipt of that comparison, at most this much
// earlier: a record judged by it (recordAge) is judged as older than it
// is, never as younger.
const reportRefresh = time.Minute

// reachedOf is the record of the role and label layers a report of the whole form
// said reached the machine: their ids sorted, as JSON; "" for a report of
// the patches form.
func reachedOf(in reportIn) (string, error) {
	if !in.whole {
		return "", nil
	}
	ids := slices.Sorted(slices.Values(in.reached))
	if ids == nil {
		ids = []string{}
	}
	b, err := json.Marshal(ids)
	return string(b), err
}

// writeReport is the part of a report that runs in the store's
// transaction: the version is still the one held, the machine is in the
// cluster's view, and the report is not the one kept. The same report
// again only moves the kept time (reportRefresh).
func writeReport(ctx context.Context, q store.Queries, in reportIn, paths string, now time.Time) (changed bool, batch *events.Batch, err error) {
	cur, found, err := readIntentSet(ctx, q, in.clusterID)
	if err != nil {
		return false, nil, err
	}
	if !found || cur.Version != in.version || cur.digest != in.digest {
		return true, nil, nil
	}
	m, err := q.GetMachine(ctx, in.machineID)
	switch {
	case errors.Is(err, store.ErrNotFound):
		return false, nil, reportRefused("a machine that is not in the cluster's view")
	case err != nil:
		return false, nil, err
	case m.ClusterID != in.clusterID:
		return false, nil, reportRefused("a machine that is not in the cluster's view")
	}
	if in.notCompared {
		// The machine has no comparison now, and nothing shows the last one;
		// it is set aside for the next, which carries its marks over.
		gone, err := q.SetIntentReportAside(ctx, in.machineID)
		if err != nil {
			return false, nil, err
		}
		said, err := writeNotCompared(ctx, q, in, now)
		if err != nil || !gone && !said {
			return false, nil, err
		}
	} else {
		reached, err := reachedOf(in)
		if err != nil {
			return false, nil, err
		}
		kept, err := q.GetIntentReport(ctx, in.machineID)
		if err != nil && !errors.Is(err, store.ErrNotFound) {
			return false, nil, err
		}
		has := err == nil
		// last is the machine's last comparison: the one kept, or the one
		// set aside while the machine could not be compared.
		last, hasLast := kept, has
		if !has {
			last, err = q.GetIntentReportAside(ctx, in.machineID)
			if err != nil && !errors.Is(err, store.ErrNotFound) {
				return false, nil, err
			}
			hasLast = err == nil
		}
		var before string
		same := false
		if hasLast && last.ClusterID == in.clusterID {
			before = last.Paths
			// A state that comes while the comparison stays against the
			// same version came from the machine, not from a save.
			same = last.IntentVersion == in.version && last.IntentDigest == in.digest
		}
		// The same comparison is judged without the times: a report kept
		// before the hub kept them is the same report.
		bare, err := withSince(paths, "", false, time.Time{}, nil)
		if err != nil {
			return false, nil, err
		}
		keptBare := ""
		if has {
			if keptBare, err = withSince(kept.Paths, "", false, time.Time{}, nil); err != nil {
				keptBare = ""
			}
		}
		// A layer that reaches the machine for the first time under the
		// same version (the Node got the label it selects by) brings
		// differences the machine did not make.
		var arrived func(server.IntentPathResult, bool) bool
		if same {
			arrived = arrivedLayers(in.whole, last.Reached, cur.layerForOne)
		}
		if paths, err = withSince(paths, before, same, now, arrived); err != nil {
			return false, nil, err
		}
		// A path that does not match a new version was made to differ by the
		// save, unless the agent says the machine held another value there at
		// its last comparison. The agent knows which machines it wrote to
		// since; the hub knows of requests only, and one that was refused
		// because of the change must not hide it.
		moved := false
		if len(in.moved) > 0 {
			if paths, moved, err = markPaths(paths, func(e server.IntentPathResult) bool { return in.moved[movedAt(e)] }); err != nil {
				return false, nil, err
			}
		}
		// The same differences with other values: the machine was changed
		// again where it differed already. The digest is of what the machine
		// holds, so it says so across a save too, unless an apply wrote to
		// the cluster in between.
		again := false
		if in.unnamed == 0 && last.UnnamedExtra == 0 && sameDifferences(paths, before) {
			switch {
			case in.values == "":
				// The agent could not make the digest this time: the last one
				// stays what the next is held against.
				in.values = last.ValuesDigest
			case valuesMoved(last.ValuesDigest, in.values):
				wrote := false
				if !same {
					if wrote, err = appliedSince(ctx, q, in.clusterID, last.ReportedAt); err != nil {
						return false, nil, err
					}
				}
				if !wrote {
					if paths, again, err = markPaths(paths, func(server.IntentPathResult) bool { return true }); err != nil {
						return false, nil, err
					}
				}
			}
		}
		switch {
		case !again && !moved && has && kept.ClusterID == in.clusterID && kept.IntentVersion == in.version && kept.IntentDigest == in.digest &&
			kept.TalosVersion == in.talos && keptBare == bare && kept.UnnamedExtra == in.unnamed && kept.Reached == reached:
			// The same comparison again: nothing changed for a reader, so
			// no event. Its time is the record's age (pathsBefore), so it
			// moves, but at most once per reportRefresh, so that an agent
			// on a short period does not make every report a write.
			// A kept time later than now (a clock that ran ahead) is
			// written back to now at once.
			// Other values that marked nothing (another key made the
			// digest) are no change for a reader either, but the next
			// request is bound to them.
			if age := now.Sub(store.Time(kept.ReportedAt)); age >= 0 && age < reportRefresh && kept.ValuesDigest == in.values {
				return false, nil, nil
			}
			kept.ValuesDigest = in.values
			kept.ReportedAt = store.Micros(now)
			return false, nil, q.PutIntentReport(ctx, kept)
		}
		if err := q.PutIntentReport(ctx, store.IntentReport{
			MachineID: in.machineID, ClusterID: in.clusterID, IntentVersion: in.version, IntentDigest: in.digest,
			TalosVersion: in.talos, ReportedAt: store.Micros(now), Paths: paths, UnnamedExtra: in.unnamed, Reached: reached,
			ValuesDigest: in.values,
		}); err != nil {
			return false, nil, err
		}
	}
	batch = &events.Batch{}
	batch.Publish(server.ResourceKindIntentReport, in.machineID, server.Updated, in.clusterID)
	return false, batch, nil
}

// writeNotCompared keeps why the machine was not compared, and says whether
// that is news: the same reason of the same version again writes nothing,
// so that since is when it was first said.
func writeNotCompared(ctx context.Context, q store.Queries, in reportIn, now time.Time) (bool, error) {
	kept, err := q.GetIntentNotCompared(ctx, in.machineID)
	switch {
	case err != nil && !errors.Is(err, store.ErrNotFound):
		return false, err
	case err == nil && kept.ClusterID == in.clusterID && kept.IntentVersion == in.version && kept.Reason == string(in.why):
		return false, nil
	}
	return true, q.PutIntentNotCompared(ctx, store.IntentNotCompared{MachineID: in.machineID, ClusterID: in.clusterID,
		IntentVersion: in.version, Reason: string(in.why), Since: store.Micros(now)})
}

// ErrIntentChanged is ReportIntent's answer to a report against another
// version than the intent's current one: nothing is kept.
var ErrIntentChanged = errors.New("the intent is not of the version reported")

// ReportIntent keeps a machine's comparison as the agent link does, for a
// caller that names the machine by the hub's id: the same call as the
// in-memory server's. Only intentVersion, talosVersion and paths are taken
// from r; a comparison of none says the machine was not compared, and the
// kept report is set aside. A report the hub refuses wraps content.ErrRefused.
func (s *Server) ReportIntent(machineID string, r server.IntentReport) error {
	ctx := context.Background()
	if r.IntentVersion == nil {
		return reportRefused("a version out of range")
	}
	// The intent's text is read, and judged, before the transaction, so
	// that the check inside it finds the verdict kept.
	var judged intentSet
	if err := s.store.Read(ctx, func(q store.Queries) error {
		m, err := q.GetMachine(ctx, machineID)
		if err != nil {
			return nil // answered inside the transaction
		}
		judged, _, err = readIntentSet(ctx, q, m.ClusterID)
		return err
	}); err != nil {
		return err
	}
	judged.served()
	changed := false
	err := s.write(ctx, func(q store.Queries, ev *events.Batch) error {
		m, err := q.GetMachine(ctx, machineID)
		if errors.Is(err, store.ErrNotFound) {
			return reportRefused("a machine that is not in the cluster's view")
		}
		if err != nil {
			return err
		}
		cur, found, err := readIntentSet(ctx, q, m.ClusterID)
		if err != nil {
			return err
		}
		in := reportIn{clusterID: m.ClusterID, machineID: machineID, version: *r.IntentVersion, notCompared: r.Comparison == server.None,
			why: server.NotSaid}
		if r.NotCompared != nil {
			in.why = r.NotCompared.Reason
		}
		if r.TalosVersion != nil {
			in.talos = *r.TalosVersion
		}
		paths := ""
		if found {
			in.digest = cur.digest
			if !in.notCompared && in.version == cur.Version && heldForm(&cur.ClusterIntent) {
				// A report of the whole form names only what does not
				// match, and the role layers that reach the machine; here
				// no label layer does.
				parts, err := cur.wholeParts()
				if err != nil {
					return fmt.Errorf("%w: %w", content.ErrRefused, err)
				}
				var named []server.IntentPathResult
				for _, e := range r.Paths {
					if e.State != server.IntentMatches {
						named = append(named, e)
					}
				}
				machines, err := clusterMachines(ctx, q, m.ClusterID)
				if err != nil {
					return err
				}
				var self server.Machine
				for _, x := range machines {
					if x.Id == machineID {
						self = x
					}
				}
				reached := intent.RoleReached(cur.kept, machines, self)
				check := intent.CheckWholeReport
				if isSettings(&cur.ClusterIntent) {
					check = intent.CheckSettingsReport
				}
				ordered, err := check(parts, machineID, reached, named, true)
				if err != nil {
					return fmt.Errorf("%w: %w", content.ErrRefused, err)
				}
				b, _ := json.Marshal(ordered)
				paths, in.whole, in.reached = string(b), true, reached
			} else if !in.notCompared && in.version == cur.Version {
				sources, err := cur.reportSources()
				if err != nil {
					return fmt.Errorf("%w: %w", content.ErrRefused, err)
				}
				ordered, err := intent.CheckSetReport(sources, machineID, in.talos, r.Paths)
				if err != nil {
					return fmt.Errorf("%w: %w", content.ErrRefused, err)
				}
				b, _ := json.Marshal(ordered)
				paths = string(b)
			}
		}
		var b *events.Batch
		changed, b, err = writeReport(ctx, q, in, paths, s.now())
		if err == nil && b != nil {
			ev.Publish(server.ResourceKindIntentReport, machineID, server.Updated, m.ClusterID)
		}
		return err
	})
	if err == nil && changed {
		return ErrIntentChanged
	}
	return err
}

// keptReport is a stored report as the API shows it, before ReportOf
// names its machine and its comparison.
func keptReport(row store.IntentReport) (server.IntentReport, error) {
	r := server.IntentReport{
		MachineId:     row.MachineID,
		ClusterId:     row.ClusterID,
		IntentVersion: ptr(row.IntentVersion),
		IntentDigest:  ptr(row.IntentDigest),
		TalosVersion:  ptr(row.TalosVersion),
		ReportedAt:    ptr(store.Time(row.ReportedAt)),
	}
	if row.UnnamedExtra > 0 {
		r.UnnamedExtra = ptr(int32(min(row.UnnamedExtra, math.MaxInt32)))
	}
	if err := json.Unmarshal([]byte(row.Paths), &r.Paths); err != nil {
		return r, fmt.Errorf("the intent report of machine %s: %w", row.MachineID, err)
	}
	return r, nil
}

// clusterReports reads a cluster's intent (nil for none) and the reports
// kept for its machines, by machine id. The caller judges cur.Patches
// after the transaction (judge) before it shows a report.
func clusterReports(ctx context.Context, q store.Queries, clusterID string) (*intent.Current, map[string]*server.IntentReport, error) {
	set, has, err := readIntentSet(ctx, q, clusterID)
	if err != nil || !has || set.none() {
		return nil, nil, err
	}
	rows, err := q.ListIntentReports(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	kept := make(map[string]*server.IntentReport, len(rows))
	for _, r := range rows {
		v, err := keptReport(r)
		if err != nil {
			return nil, nil, err
		}
		kept[r.MachineID] = &v
	}
	not, err := q.ListIntentNotCompared(ctx, clusterID)
	if err != nil {
		return nil, nil, err
	}
	for _, n := range not {
		// A machine with a report was compared since.
		if kept[n.MachineID] == nil {
			kept[n.MachineID] = &server.IntentReport{Comparison: server.None, IntentVersion: ptr(n.IntentVersion),
				NotCompared: &server.IntentNotCompared{Reason: server.IntentNotComparedReason(n.Reason), Since: store.Time(n.Since)}}
		}
	}
	return set.current(), kept, nil
}

// judge sets cur.Refused, outside any transaction: whether this hub
// refuses the stored text. The verdict of a text is kept by the process.
func judge(cur *intent.Current) {
	if cur != nil {
		cur.Judge()
	}
}

// withSince gives each path of a report that does not match the time since
// when the machine's comparisons have named it in that state: the kept
// report's time for the same document, path and state (of any version: a
// difference the owner saved a version over is not new), else now. A path
// that matches has none; a zero now gives none at all. A path whose state
// came while the report before was of the same version is marked changed
// on the machine, and keeps the mark while its state stays. The times the agent
// sent, if any, are not taken.
//
// arrived, when given, says of a path new in this report that it came
// with a part of the configuration that did not reach the machine
// before: such a path is new, and not the machine's doing.
func withSince(paths, before string, sameVersion bool, now time.Time, arrived func(e server.IntentPathResult, listed bool) bool) (string, error) {
	var entries []server.IntentPathResult
	if err := json.Unmarshal([]byte(paths), &entries); err != nil {
		return "", err
	}
	if len(entries) == 0 {
		return paths, nil
	}
	type at struct {
		doc, path string
		state     server.IntentPathState
	}
	type had struct {
		since   *time.Time
		machine bool
	}
	was := map[at]had{}
	// listed are the paths the kept report named, in any state.
	type place struct{ doc, path, layer string }
	listed := map[place]bool{}
	layerOf := func(e server.IntentPathResult) string {
		if e.LayerId == nil {
			return ""
		}
		return *e.LayerId
	}
	stamp := now.UTC().Truncate(time.Second)
	// A path is new when the kept report did not name it in that state,
	// with or without a time: a report kept by a hub that stamped no
	// times (an older release) names old differences without one, and
	// they are not the machine's doing now. A kept report the hub cannot
	// read carries nothing over, and marks nothing.
	known := false
	if before != "" {
		var old []server.IntentPathResult
		if json.Unmarshal([]byte(before), &old) == nil {
			known = true
			for _, e := range old {
				// One kept without a time keeps none: when it began is not known.
				was[at{e.Document, e.Path, e.State}] = had{e.Since, e.ChangedOnMachine != nil && *e.ChangedOnMachine}
				listed[place{e.Document, e.Path, layerOf(e)}] = true
			}
		}
	}
	for i := range entries {
		e := &entries[i]
		e.Since, e.ChangedOnMachine = nil, nil
		// A zero now strips the times: the comparison alone.
		if e.State == server.IntentMatches || now.IsZero() {
			continue
		}
		h, ok := was[at{e.Document, e.Path, e.State}]
		if !ok {
			// New in this report: the machine's doing when the report
			// before was of the same version.
			h = had{&stamp, sameVersion && known &&
				(arrived == nil || !arrived(*e, listed[place{e.Document, e.Path, layerOf(*e)}]))}
		}
		e.Since = h.since
		if h.machine {
			e.ChangedOnMachine = ptr(true)
		}
	}
	b, err := json.Marshal(entries)
	return string(b), err
}

// valuesMoved says that a machine held other values at the paths its two
// comparisons did not match. Digests of two keys say nothing of it.
func valuesMoved(before, now string) bool {
	a, _, ok := strings.Cut(before, ":")
	b, _, ok2 := strings.Cut(now, ":")
	return ok && ok2 && a == b && before != now
}

// appliedSince says that an apply request of the cluster ran at the time or
// later: a value another than before may be one it wrote.
func appliedSince(ctx context.Context, q store.Queries, clusterID string, at int64) (bool, error) {
	rows, err := q.ListApplyRequests(ctx, clusterID)
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(rows, func(r store.ApplyRequest) bool {
		return r.SentAt.Valid && (!r.EndedAt.Valid || r.EndedAt.Int64 >= at)
	}), nil
}

// sameDifferences says that two reports name the same paths as not
// matching, each in the same state, and at least one. Only then do the
// digests of their values speak of the same places.
func sameDifferences(paths, before string) bool {
	differing := func(js string) (map[string]bool, bool) {
		var entries []server.IntentPathResult
		if json.Unmarshal([]byte(js), &entries) != nil {
			return nil, false
		}
		at := map[string]bool{}
		for _, e := range entries {
			if e.State != server.IntentMatches {
				at[e.Document+"\x00"+e.Path+"\x00"+string(e.State)] = true
			}
		}
		return at, len(at) > 0
	}
	a, ok := differing(paths)
	b, ok2 := differing(before)
	return ok && ok2 && maps.Equal(a, b)
}

// markPaths marks the paths of a report that do not match, and that of says,
// as changed on the machine. marked says that a path got the mark now.
func markPaths(paths string, of func(server.IntentPathResult) bool) (out string, marked bool, err error) {
	var entries []server.IntentPathResult
	if err := json.Unmarshal([]byte(paths), &entries); err != nil {
		return "", false, err
	}
	for i := range entries {
		e := &entries[i]
		if e.State != server.IntentMatches && (e.ChangedOnMachine == nil || !*e.ChangedOnMachine) && of(*e) {
			e.ChangedOnMachine, marked = ptr(true), true
		}
	}
	if !marked {
		return paths, false, nil
	}
	b, err := json.Marshal(entries)
	return string(b), err == nil, err
}

// arrivedLayers judges a path new in a report of the same version: whether
// it came because a layer began to reach the machine. A report of the whole
// or settings form says which role and label layers reached it, so a path
// of such a layer the kept report did not count is one. It counts no layer
// for one machine (forOne), so nothing is said of one by its absence: its
// path is the machine's doing. A layer by an address or a host name that
// begins to match under the same version reads so too, and an apply asks
// once more than it must; the other way round a change made by hand would
// be overwritten unasked. A report of the patches form names every path
// that reaches the machine, matching ones too, so a path of a layer the
// kept report did not name at all is one.
func arrivedLayers(whole bool, reachedBefore string, forOne func(layerID string) bool) func(server.IntentPathResult, bool) bool {
	var before []string
	known := json.Unmarshal([]byte(reachedBefore), &before) == nil
	return func(e server.IntentPathResult, listed bool) bool {
		if e.LayerId == nil || *e.LayerId == "" {
			return false
		}
		if whole {
			return known && !forOne(*e.LayerId) && !slices.Contains(before, *e.LayerId)
		}
		return !listed
	}
}
