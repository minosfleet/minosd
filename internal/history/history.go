// Package history builds the history of a cluster, as the hub and the
// in-memory server answer it: one feed, newest first, of the kept versions
// of its intent, its apply and upgrade requests and the changes its agent
// observed. Nothing here is stored: the feed is read from those records
// each time. An observed change that an upgrade request explains (upgrade.go)
// is listed inside that request's entry.
//
// A version's entry lists the paths that changed against the kept version
// before it, named in words from the schema of the cluster's Talos line,
// with the value the new version sets when the intent sets one. No value
// from before and no value of an observed change is given.
package history

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/settingsmerge"
	"github.com/minosfleet/minosd/internal/intent/validate"
	"github.com/minosfleet/minosd/internal/talosbase"
)

const (
	// MaxPaths is the most paths an entry lists; the rest are counted.
	MaxPaths = 100
	// MaxValue is the longest value, as JSON, an entry gives.
	MaxValue = 200

	// CoverBefore and CoverAfter widen a machine's step of an apply or
	// upgrade request into the time in which an observed change of that machine is
	// counted as through minosd: the agent's clock against the time the
	// change was observed, and the agent's period between reports.
	CoverBefore = time.Minute
	CoverAfter  = 5 * time.Minute
)

// Version is a kept version of the intent, without its texts.
type Version struct {
	Version int64
	SavedBy server.Actor
	SavedAt time.Time
}

// Text is what a kept version holds: the intent's own text ("" when it has
// none) and its targeted layers in the order they take effect.
type Text struct {
	Text   string
	Layers []Layer
	// OldForm is the form of a version an earlier release saved in one that
	// is no more (intent.OldFormOf), "" for every other: its texts are read
	// as their save read them.
	OldForm string
}

// Layer is a targeted layer's id and text in a kept version.
type Layer struct{ ID, Text string }

// Entry is an entry of the feed before its page is cut. A version's entry
// is filled for its page only (VersionEntry), since that reads two texts.
type Entry struct {
	ID   string
	At   time.Time
	Kind server.HistoryKind
	// For a version's entry: the version, and the kept version before it
	// (0 when none is kept).
	Version  Version
	Previous int64
	// The entry of an apply request or of an observed change.
	Item server.HistoryEntry
}

// SortKey orders entries by time; paginate breaks a tie by the id.
func SortKey(e Entry) string { return e.At.UTC().Format("2006-01-02T15:04:05.000000Z") }

// EntryID is an entry's id.
func EntryID(e Entry) string { return e.ID }

// Namer names a field path in words.
type Namer struct{ line string }

// NamerFor names fields from the schema of the newest Talos line among the
// machines that the hub has a schema for, or of the newest line it has
// when no machine is on one.
func NamerFor(machines []server.Machine) Namer {
	lines := validate.Lines()
	best := ""
	for _, m := range machines {
		if l, ok := validate.LineOf(m.Versions.Talos); ok && slices.Index(lines, l) > slices.Index(lines, best) {
			best = l
		}
	}
	if best == "" {
		best = lines[len(lines)-1]
	}
	return Namer{line: best}
}

func (n Namer) name(kind string, steps []string) *string {
	if s := validate.FieldNameOf(n.line, kind, steps); s != "" {
		return &s
	}
	return nil
}

func (n Namer) path(p string) *string {
	if s := validate.FieldName(n.line, "", p); s != "" {
		return &s
	}
	return nil
}

// Entries are the entries of a cluster's feed of the kinds asked for (all
// when kinds is empty). versions are the kept versions, applies and
// upgrades the cluster's requests as their reads give them, changes the
// cluster's observed changes; now ends a machine's step that has not ended.
// The logs of an apply's machines may be left out: its entry is then
// without them until ApplyItem makes it again from the whole request.
// A change an upgrade explains is in that upgrade's entry, unless change is
// asked for and upgrade is not: then it is an entry of its own that names
// the upgrade.
func Entries(versions []Version, applies []server.ApplyRequest, upgrades []server.UpgradeRequest, changes []server.Change, kinds []server.HistoryKind, n Namer, now time.Time) ([]Entry, error) {
	want := func(k server.HistoryKind) bool { return len(kinds) == 0 || slices.Contains(kinds, k) }
	var out []Entry
	if want(server.HistoryKindVersion) {
		vs := slices.Clone(versions)
		slices.SortFunc(vs, func(a, b Version) int { return cmp.Compare(a.Version, b.Version) })
		for i, v := range vs {
			e := Entry{ID: versionID(v.Version), At: v.SavedAt, Kind: server.HistoryKindVersion, Version: v}
			if i > 0 {
				e.Previous = vs[i-1].Version
			}
			out = append(out, e)
		}
	}
	if want(server.HistoryKindApply) {
		for _, r := range applies {
			item, err := ApplyItem(r)
			if err != nil {
				return nil, err
			}
			out = append(out, Entry{ID: r.Id, At: r.CreatedAt, Kind: server.HistoryKindApply, Item: item})
		}
	}
	// A machine joining or leaving is an entry of its own: no request
	// explains it, and it is no change of a configuration that an apply or
	// an upgrade could own.
	var members []Entry
	changes = slices.DeleteFunc(slices.Clone(changes), func(c server.Change) bool {
		if c.Membership == nil {
			return false
		}
		members = append(members, membershipEntry(c))
		return true
	})
	owner := ownChanges(changes, upgrades, now)
	groups, err := changeEntries(changes, owner, applies, n, now)
	if err != nil {
		return nil, err
	}
	folded := want(server.HistoryKindUpgrade)
	if want(server.HistoryKindChange) {
		for _, e := range members {
			if e.Kind == "" {
				return nil, errors.New("history: a membership entry could not be made")
			}
			out = append(out, e)
		}
		for _, g := range groups {
			if folded && g.upgrade != "" {
				continue
			}
			out = append(out, g.Entry)
		}
	}
	if folded {
		ups, err := upgradeEntries(upgrades, changes, owner, groups, n, now)
		if err != nil {
			return nil, err
		}
		out = append(out, ups...)
	}
	return out, nil
}

// ApplyItem is the entry of an apply request.
func ApplyItem(r server.ApplyRequest) (item server.HistoryEntry, err error) {
	err = item.FromHistoryApplyEntry(server.HistoryApplyEntry{Kind: server.HistoryEntryApply, Id: r.Id, At: r.CreatedAt, Request: r})
	return item, err
}

func versionID(v int64) string {
	b, _ := json.Marshal(v)
	return "version-" + string(b)
}

// changeGroup is an entry of observed changes, with what it needs to be
// counted against an upgrade: its machine, its time, and the upgrade whose
// own its changes are ("" when they are not).
type changeGroup struct {
	Entry
	machine string
	upgrade string
}

// changeEntries groups the observed changes by machine, time and the
// upgrade whose own they are, one entry each.
func changeEntries(changes []server.Change, owner map[string]string, applies []server.ApplyRequest, n Namer, now time.Time) ([]changeGroup, error) {
	type group struct {
		machine string
		at      time.Time
		upgrade string
	}
	by := map[group][]server.Change{}
	var order []group
	for _, c := range changes {
		g := group{at: c.ObservedAt.UTC(), upgrade: owner[c.Id]}
		if c.MachineId != nil {
			g.machine = *c.MachineId
		}
		if _, ok := by[g]; !ok {
			order = append(order, g)
		}
		by[g] = append(by[g], c)
	}
	out := make([]changeGroup, 0, len(order))
	for _, g := range order {
		cs := by[g]
		slices.SortFunc(cs, func(a, b server.Change) int { return cmp.Or(cmp.Compare(a.Path, b.Path), cmp.Compare(a.Id, b.Id)) })
		first := slices.MinFunc(cs, func(a, b server.Change) int { return cmp.Compare(a.Id, b.Id) }).Id
		e := server.HistoryChangeEntry{Kind: server.HistoryEntryChange, Id: first, At: g.at, MachineId: cs[0].MachineId, Paths: []server.HistoryPath{}}
		for _, c := range cs {
			if len(e.Paths) == MaxPaths {
				e.PathsLeftOut++
				continue
			}
			e.Paths = append(e.Paths, server.HistoryPath{Path: c.Path, Name: n.path(c.Path), Change: pathChange(c.Kind)})
		}
		switch {
		case g.upgrade != "":
			e.ThroughMinosd, e.UpgradeRequestId = true, &g.upgrade
		case g.machine != "":
			if id := coveredBy(g.machine, g.at, applies, now); id != "" {
				e.ThroughMinosd, e.ApplyRequestId = true, &id
			}
		}
		var item server.HistoryEntry
		if err := item.FromHistoryChangeEntry(e); err != nil {
			return nil, err
		}
		out = append(out, changeGroup{Entry: Entry{ID: first, At: g.at, Kind: server.HistoryKindChange, Item: item}, machine: g.machine, upgrade: g.upgrade})
	}
	return out, nil
}

// membershipEntry is the entry of a machine joining or leaving the
// cluster; its Kind is empty when the entry could not be made.
func membershipEntry(c server.Change) Entry {
	e := server.HistoryChangeEntry{Kind: server.HistoryEntryChange, Id: c.Id, At: c.ObservedAt.UTC(), MachineId: c.MachineId, Paths: []server.HistoryPath{}, Membership: c.Membership}
	var item server.HistoryEntry
	if item.FromHistoryChangeEntry(e) != nil {
		return Entry{}
	}
	return Entry{ID: c.Id, At: e.At, Kind: server.HistoryKindChange, Item: item}
}

func pathChange(k server.ChangeKind) server.HistoryPathChange {
	switch k {
	case server.Added:
		return server.HistoryPathAdded
	case server.Removed:
		return server.HistoryPathRemoved
	}
	return server.HistoryPathChanged
}

// sent are the states of a machine's step in which something was sent to it.
var sent = []server.MachineApplyState{server.MachineApplyApplying, server.MachineApplyConfirmed, server.MachineApplyRolledBack, server.MachineApplyFailed}

// coveredBy is the id of an apply request that sent the machine a
// configuration within the time of a change observed at at, or "". Of
// several, the latest made.
func coveredBy(machine string, at time.Time, applies []server.ApplyRequest, now time.Time) string {
	best, bestAt := "", time.Time{}
	for _, r := range applies {
		for _, m := range r.Machines {
			if m.MachineId == nil || *m.MachineId != machine || m.StartedAt == nil || !slices.Contains(sent, m.State) {
				continue
			}
			end := now
			switch {
			case m.EndedAt != nil:
				end = *m.EndedAt
			case r.EndedAt != nil:
				end = *r.EndedAt
			}
			if at.Before(m.StartedAt.Add(-CoverBefore)) || at.After(end.Add(CoverAfter)) {
				continue
			}
			if best == "" || r.CreatedAt.After(bestAt) {
				best, bestAt = r.Id, r.CreatedAt
			}
		}
	}
	return best
}

// errRefused says that a kept text is one this hub refuses, and
// errPreviousRefused that the one before it is.
var (
	errRefused         = errors.New("history: the text is refused")
	errPreviousRefused = errors.New("history: the text of the version before is refused")
)

// VersionEntry is a version's entry, with the paths that changed against
// the kept version before it. cur is the version's texts; prev is the
// texts of e.Previous, nil when none is kept.
func VersionEntry(e Entry, cur Text, prev *Text, n Namer) (server.HistoryEntry, error) {
	v := server.HistoryVersionEntry{Kind: server.HistoryEntryVersion, Id: e.ID, At: e.At, Version: e.Version.Version, SavedBy: e.Version.SavedBy, Paths: []server.HistoryPath{}}
	if e.Previous > 0 {
		v.ComparedWith = &e.Previous
	}
	var item server.HistoryEntry
	switch {
	case e.Previous == 0 && e.Version.Version > 1:
		v.PathsNotShown = ptr(server.HistoryPathsPreviousNotKept)
	default:
		paths, left, err := diff(cur, prev, n)
		if errors.Is(err, errRefused) {
			v.PathsNotShown = ptr(server.HistoryPathsRefused)
			break
		}
		if errors.Is(err, errPreviousRefused) {
			v.PathsNotShown = ptr(server.HistoryPathsPreviousRefused)
			break
		}
		if err != nil {
			return item, err
		}
		v.Paths, v.PathsLeftOut = paths, left
	}
	err := item.FromHistoryVersionEntry(v)
	return item, err
}

type leafKey struct{ layer, document, path string }

type leafAt struct {
	key   leafKey
	kind  string
	names []string
	value string // as JSON, to show
	words string // to compare (intent.Leaf.ValueWords)
}

// leavesOf are a version's paths with their values, the intent's
// own text first, then each layer.
func leavesOf(t Text) ([]leafAt, error) {
	var out []leafAt
	read := func(layer, text string) error {
		if text == "" {
			return nil
		}
		ls, err := t.leaves(text, layer != "")
		if errors.Is(err, intent.ErrRefused) {
			return errRefused
		}
		if err != nil {
			return err
		}
		for _, l := range ls {
			b, err := l.ValueJSON()
			if err != nil || (t.OldForm == "" && l.Remove) {
				b = nil // a value JSON cannot hold is never shown, and a removal has none
			}
			words := l.ValueWords()
			if l.Node != nil && l.Node.Tag == talosbase.ReplaceTag {
				words = talosbase.ReplaceTag + " " + words
			}
			out = append(out, leafAt{key: leafKey{layer, l.Document, l.Path.Path}, kind: l.Kind, names: l.Names, value: string(b), words: words})
		}
		return nil
	}
	if err := read("", t.Text); err != nil {
		return nil, err
	}
	for _, l := range t.Layers {
		if err := read(l.ID, l.Text); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// leaves are the leaves of one text of the version, in its form. Settings
// are read with their `!replace`, `!remove` and `!kept`, and a document of
// its header alone is a text.
func (t Text) leaves(text string, layer bool) ([]intent.Leaf, error) {
	if t.OldForm != "" {
		return intent.LeavesOfForm(text, t.OldForm == intent.FormWhole, layer)
	}
	if _, why := intent.CheckSettings(text, intent.TalosRedaction); why != "" {
		return nil, intent.ErrRefused
	}
	return settingsmerge.ChangesOf(text)
}

// diff lists the paths added or changed in cur, in its order, then the
// paths removed from prev, in its order.
func diff(cur Text, prev *Text, n Namer) ([]server.HistoryPath, int32, error) {
	now, err := leavesOf(cur)
	if err != nil {
		return nil, 0, err
	}
	var before []leafAt
	if prev != nil {
		if before, err = leavesOf(*prev); errors.Is(err, errRefused) {
			return nil, 0, errPreviousRefused
		} else if err != nil {
			return nil, 0, err
		}
	}
	was := make(map[leafKey]string, len(before))
	for _, l := range before {
		was[l.key] = l.words
	}
	is := make(map[leafKey]bool, len(now))
	out := []server.HistoryPath{}
	var left int32
	add := func(l leafAt, c server.HistoryPathChange) {
		if len(out) == MaxPaths {
			left++
			return
		}
		p := server.HistoryPath{Document: ptr(l.key.document), Path: l.key.path, Name: n.name(l.kind, l.names), Change: c}
		if l.key.layer != "" {
			p.LayerId = ptr(l.key.layer)
		}
		if c != server.HistoryPathRemoved && l.value != "" && len(l.value) <= MaxValue {
			p.Value = ptr(l.value)
		}
		out = append(out, p)
	}
	for _, l := range now {
		is[l.key] = true
		old, ok := was[l.key]
		switch {
		case !ok:
			add(l, server.HistoryPathAdded)
		case old != l.words:
			add(l, server.HistoryPathChanged)
		}
	}
	for _, l := range before {
		if !is[l.key] {
			add(l, server.HistoryPathRemoved)
		}
	}
	return out, left, nil
}

func ptr[T any](v T) *T { return &v }

// WithoutValues is an entry without the values of its paths: the entry of
// a saved version for a reader who may not read the intent's text. An
// apply's or a change's entry carries no value and is given back as it is.
// An entry that cannot be read, or of a kind this hub does not know, is an
// error: nothing of it is given.
func WithoutValues(item server.HistoryEntry) (server.HistoryEntry, error) {
	kind, err := item.Discriminator()
	if err != nil {
		return server.HistoryEntry{}, fmt.Errorf("history: an entry whose kind cannot be read: %w", err)
	}
	switch kind {
	case string(server.HistoryKindApply), string(server.HistoryKindChange), string(server.HistoryKindUpgrade):
		return item, nil
	case string(server.HistoryEntryVersion):
	default:
		return server.HistoryEntry{}, fmt.Errorf("history: an entry of a kind this hub does not know")
	}
	v, err := item.AsHistoryVersionEntry()
	if err != nil {
		return server.HistoryEntry{}, fmt.Errorf("history: a version entry that cannot be read: %w", err)
	}
	for i := range v.Paths {
		v.Paths[i].Value = nil
	}
	var out server.HistoryEntry
	if err := out.FromHistoryVersionEntry(v); err != nil {
		return server.HistoryEntry{}, err
	}
	return out, nil
}
