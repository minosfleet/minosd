package history

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent"
)

var t0 = time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

func at(d time.Duration) *time.Time { v := t0.Add(d); return &v }

func TestAChangeIsThroughMinosdOnlyInTheTimeOfAStepThatSentSomething(t *testing.T) {
	m := "cl-1/m1"
	step := func(state server.MachineApplyState, started, ended *time.Time) server.ApplyRequest {
		return server.ApplyRequest{Id: "ar-1", CreatedAt: t0, Machines: []server.MachineApplyProgress{
			{Machine: "10.0.0.1", MachineId: &m, State: state, StartedAt: started, EndedAt: ended},
		}}
	}
	now := t0.Add(time.Hour)
	cases := []struct {
		name string
		r    server.ApplyRequest
		seen time.Duration
		want bool
	}{
		{"during the step", step(server.MachineApplyConfirmed, at(0), at(time.Minute)), 30 * time.Second, true},
		{"just inside before it", step(server.MachineApplyConfirmed, at(0), at(time.Minute)), -CoverBefore, true},
		{"before it", step(server.MachineApplyConfirmed, at(0), at(time.Minute)), -CoverBefore - time.Second, false},
		{"just inside after it", step(server.MachineApplyRolledBack, at(0), at(time.Minute)), time.Minute + CoverAfter, true},
		{"after it", step(server.MachineApplyFailed, at(0), at(time.Minute)), time.Minute + CoverAfter + time.Second, false},
		{"a step that sent nothing", step(server.MachineApplyRefused, at(0), at(time.Minute)), 30 * time.Second, false},
		{"a step not begun", step(server.MachineApplyPending, nil, nil), 30 * time.Second, false},
		{"a step still running ends now", step(server.MachineApplyApplying, at(0), nil), 50 * time.Minute, true},
	}
	for _, c := range cases {
		got := coveredBy(m, t0.Add(c.seen), []server.ApplyRequest{c.r}, now) != ""
		if got != c.want {
			t.Errorf("%s: through minosd %v, want %v", c.name, got, c.want)
		}
		if other := coveredBy("cl-1/m2", t0.Add(c.seen), []server.ApplyRequest{c.r}, now); other != "" {
			t.Errorf("%s: a change of another machine is explained by %s", c.name, other)
		}
	}
}

func TestChangesAreOneEntryPerMachineAndTime(t *testing.T) {
	m1, m2 := "m1", "m2"
	changes := []server.Change{
		{Id: "ch-3", MachineId: &m1, ObservedAt: t0, Path: "machine.install.image", Kind: server.Modified},
		{Id: "ch-1", MachineId: &m1, ObservedAt: t0, Path: "machine.certSANs", Kind: server.Added},
		{Id: "ch-2", MachineId: &m2, ObservedAt: t0, Path: "machine.install.image", Kind: server.Removed},
		{Id: "ch-4", MachineId: &m1, ObservedAt: t0.Add(time.Second), Path: "machine.install.disk", Kind: server.Modified},
	}
	es, err := Entries(nil, nil, nil, changes, nil, Namer{line: "1.14"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range es {
		c, _ := e.Item.AsHistoryChangeEntry()
		var ps []string
		for _, p := range c.Paths {
			ps = append(ps, string(p.Change)+" "+p.Path)
		}
		got = append(got, fmt.Sprintf("%s %s %s", c.Id, *c.MachineId, strings.Join(ps, ", ")))
	}
	slices.Sort(got)
	want := []string{
		"ch-1 m1 added machine.certSANs, changed machine.install.image",
		"ch-2 m2 removed machine.install.image",
		"ch-4 m1 changed machine.install.disk",
	}
	if !slices.Equal(got, want) {
		t.Errorf("entries:\n got %q\nwant %q", got, want)
	}
}

func TestEntriesKeepTheKindsAskedFor(t *testing.T) {
	m := "m1"
	versions := []Version{{Version: 2, SavedAt: t0.Add(2 * time.Minute)}, {Version: 1, SavedAt: t0}}
	applies := []server.ApplyRequest{{Id: "ar-1", CreatedAt: t0.Add(3 * time.Minute)}}
	changes := []server.Change{{Id: "ch-1", MachineId: &m, ObservedAt: t0.Add(time.Minute), Path: "machine.install.image", Kind: server.Modified}}
	es, err := Entries(versions, applies, nil, changes, nil, Namer{line: "1.14"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	slices.SortFunc(es, func(a, b Entry) int { return strings.Compare(SortKey(b), SortKey(a)) })
	var ids []string
	for _, e := range es {
		ids = append(ids, e.ID)
	}
	if want := []string{"ar-1", "version-2", "ch-1", "version-1"}; !slices.Equal(ids, want) {
		t.Errorf("newest first: %v, want %v", ids, want)
	}
	if es[1].Previous != 1 || es[3].Previous != 0 {
		t.Errorf("the version before: v2 %d, v1 %d", es[1].Previous, es[3].Previous)
	}
	only, _ := Entries(versions, applies, nil, changes, []server.HistoryKind{server.HistoryKindApply}, Namer{line: "1.14"}, t0)
	if len(only) != 1 || only[0].Kind != server.HistoryKindApply {
		t.Errorf("kind apply: %+v", only)
	}
}

func versionOf(t *testing.T, e Entry, cur Text, prev *Text) server.HistoryVersionEntry {
	t.Helper()
	item, err := VersionEntry(e, cur, prev, Namer{line: "1.14"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := item.AsHistoryVersionEntry()
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestAVersionListsWhatChangedWithTheNewValueOnly(t *testing.T) {
	long := strings.Repeat("x", MaxValue)
	prev := Text{Text: "machine:\n  install:\n    image: a\n    disk: /dev/sda\n", Layers: []Layer{{ID: "ly-1", Text: "machine:\n  install:\n    wipe: true\n"}}}
	cur := Text{Text: "machine:\n  install:\n    image: b\n    extraKernelArgs: [" + long + "]\n", Layers: []Layer{{ID: "ly-1", Text: "machine:\n  install:\n    wipe: false\n"}}}
	v := versionOf(t, Entry{ID: "version-2", At: t0, Version: Version{Version: 2}, Previous: 1}, cur, &prev)
	var got []string
	for _, p := range v.Paths {
		s := string(p.Change) + " " + p.Path
		if p.LayerId != nil {
			s += " in " + *p.LayerId
		}
		if p.Value != nil {
			s += " = " + *p.Value
		}
		got = append(got, s)
	}
	want := []string{
		`changed machine.install.image = "b"`,
		"added machine.install.extraKernelArgs", // its value is longer than MaxValue
		"changed machine.install.wipe in ly-1 = false",
		"removed machine.install.disk",
	}
	if !slices.Equal(got, want) || v.ComparedWith == nil || *v.ComparedWith != 1 || v.PathsNotShown != nil {
		t.Errorf("paths:\n got %q\nwant %q (compared with %v)", got, want, v.ComparedWith)
	}
}

// A version that changes 1.1 to 1.10 in a field of text changes the
// machine: it is listed, with the value as the text says it.
func TestAVersionListsANumberSpelledAnew(t *testing.T) {
	text := func(v string) Text { return Text{Text: "machine:\n  nodeLabels:\n    release: " + v + "\n"} }
	prev := text("1.1")
	v := versionOf(t, Entry{ID: "version-2", At: t0, Version: Version{Version: 2}, Previous: 1}, text("1.10"), &prev)
	if len(v.Paths) != 1 || v.Paths[0].Change != server.HistoryPathChanged || v.Paths[0].Value == nil || *v.Paths[0].Value != `"1.10"` {
		t.Errorf("1.1 to 1.10: %+v", v.Paths)
	}
	quoted := versionOf(t, Entry{ID: "version-3", At: t0, Version: Version{Version: 3}, Previous: 2}, text(`"1.10"`), ptr(text("1.10")))
	if len(quoted.Paths) != 1 || quoted.Paths[0].Change != server.HistoryPathChanged {
		t.Errorf("1.10 to \"1.10\": %+v", quoted.Paths)
	}
	if same := versionOf(t, Entry{ID: "version-4", At: t0, Version: Version{Version: 4}, Previous: 3}, text("'1.10'"), ptr(text(`"1.10"`))); len(same.Paths) != 0 {
		t.Errorf("other quotes: %+v", same.Paths)
	}
}

func TestAVersionListsAtMostMaxPaths(t *testing.T) {
	var b strings.Builder
	b.WriteString("machine:\n  nodeLabels:\n")
	for i := range MaxPaths + 3 {
		fmt.Fprintf(&b, "    l%d: v\n", i)
	}
	v := versionOf(t, Entry{ID: "version-1", Version: Version{Version: 1}}, Text{Text: b.String()}, nil)
	if len(v.Paths) != MaxPaths || v.PathsLeftOut != 3 {
		t.Errorf("%d paths and %d left out", len(v.Paths), v.PathsLeftOut)
	}
}

func TestAVersionWhoseBeforeIsGoneOrRefusedListsNothing(t *testing.T) {
	refused := "machine:\n  ca:\n    key: LS0tLS1CRUdJTiBFQyBQUklWQVRFIEtFWS0tLS0t\n"
	if _, parts := intent.Check(refused); parts == nil {
		t.Fatal("the fixture's text is not refused")
	}
	gone := versionOf(t, Entry{ID: "version-7", Version: Version{Version: 7}}, Text{Text: "machine:\n  install:\n    image: a\n"}, nil)
	if gone.PathsNotShown == nil || *gone.PathsNotShown != server.HistoryPathsPreviousNotKept || len(gone.Paths) != 0 || gone.ComparedWith != nil {
		t.Errorf("no version before kept: %+v", gone)
	}
	bad := versionOf(t, Entry{ID: "version-2", Version: Version{Version: 2}, Previous: 1}, Text{Text: "machine:\n  install:\n    image: a\n"}, &Text{Text: refused})
	if bad.PathsNotShown == nil || *bad.PathsNotShown != server.HistoryPathsPreviousRefused || len(bad.Paths) != 0 {
		t.Errorf("a refused text before: %+v", bad)
	}
	bad = versionOf(t, Entry{ID: "version-3", Version: Version{Version: 3}, Previous: 2}, Text{Text: refused}, &Text{Text: refused})
	if bad.PathsNotShown == nil || *bad.PathsNotShown != server.HistoryPathsRefused || len(bad.Paths) != 0 {
		t.Errorf("its own text refused: %+v", bad)
	}
}

// A version of settings is read as its save read it: a removal, a value
// kept and a document of its header alone are no refusal.
func TestAVersionOfSettingsListsItsPaths(t *testing.T) {
	prev := Text{Settings: true, Text: "machine:\n  certSANs: [a.b]\n  sysctls:\n    a.b: \"1\"\n  registries:\n    config:\n      r.example:\n        auth:\n          password: !kept\n"}
	cur := Text{Settings: true, Text: "machine:\n  certSANs: !replace [a.b]\n  sysctls:\n    a.b: !remove\n    c: \"2\"\n---\napiVersion: v1alpha1\nkind: LinkConfig\nname: eth0\nmtu: 1400\n",
		Layers: []Layer{{ID: "ly-1", Text: "apiVersion: v1alpha1\nkind: DHCPv4Config\nname: eth0\n---\napiVersion: v1alpha1\nkind: DHCPv6Config\nname: eth0\n$patch: delete\n"}}}
	v := versionOf(t, Entry{ID: "version-2", At: t0, Version: Version{Version: 2}, Previous: 1}, cur, &prev)
	var got []string
	for _, p := range v.Paths {
		value := "-"
		if p.Value != nil {
			value = *p.Value
		}
		got = append(got, string(p.Change)+" "+*p.Document+" "+p.Path+" "+value)
	}
	want := []string{
		`changed v1alpha1 machine.certSANs ["a.b"]`, `changed v1alpha1 machine.sysctls."a.b" -`, `added v1alpha1 machine.sysctls.c "2"`,
		`added LinkConfig/eth0 mtu 1400`, `added DHCPv6Config/eth0  -`,
	}
	if v.PathsNotShown != nil || !slices.Equal(got, want) {
		t.Errorf("not shown %v; paths %q, want %q", v.PathsNotShown, got, want)
	}
	secret := versionOf(t, Entry{ID: "version-1", Version: Version{Version: 1}}, Text{Settings: true, Text: "machine:\n  token: abc\n"}, nil)
	if secret.PathsNotShown == nil || *secret.PathsNotShown != server.HistoryPathsRefused {
		t.Errorf("a secret in settings: %+v", secret)
	}
}

// A version of the whole form is read in its own form: `!kept` is not a
// refusal, a kept value is no path, and what changed beside it is listed.
func TestAWholeVersionListsItsPaths(t *testing.T) {
	prev := Text{Whole: true, Text: "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  nodeLabels:\n    team: a\n"}
	cur := Text{Whole: true, Text: "version: v1alpha1\nmachine:\n  type: !kept\n  token: !kept\n  nodeLabels:\n    team: b\n", Layers: []Layer{{ID: "ly-1", Text: "version: v1alpha1\nmachine:\n  nodeLabels:\n    stage: canary\n"}}}
	if _, parts := intent.Check(cur.Text); parts == nil {
		t.Fatal("the fixture's text is not one the patches form refuses: the test proves nothing")
	}
	v := versionOf(t, Entry{ID: "version-2", At: t0, Version: Version{Version: 2}, Previous: 1}, cur, &prev)
	var got []string
	for _, p := range v.Paths {
		got = append(got, string(p.Change)+" "+p.Path)
	}
	want := []string{"changed machine.nodeLabels.team", "added machine.nodeLabels.stage"}
	if v.PathsNotShown != nil || !slices.Equal(got, want) {
		t.Errorf("paths of a whole version: %q, not shown %v; want %q", got, v.PathsNotShown, want)
	}
	// The same texts read as the patches form are refused: what the feed said before.
	cur.Whole, prev.Whole = false, false
	if old := versionOf(t, Entry{ID: "version-2", At: t0, Version: Version{Version: 2}, Previous: 1}, cur, &prev); old.PathsNotShown == nil {
		t.Error("the whole text read as patches is not refused: the test proves nothing")
	}
}

// WithoutValues takes every value out of a version's entry, gives an entry
// of another kind back as it is, and gives nothing of an entry it cannot
// read.
func TestWithoutValues(t *testing.T) {
	item, err := VersionEntry(Entry{ID: "version-1", At: t0, Version: Version{Version: 1}}, Text{Text: "machine:\n  env:\n    DB_PASSWORD: hidden-value\n"}, nil, Namer{line: "1.14"})
	if err != nil {
		t.Fatal(err)
	}
	if before, _ := item.MarshalJSON(); !strings.Contains(string(before), "hidden-value") {
		t.Fatalf("the entry has no value to take out: %s", before)
	}
	out, err := WithoutValues(item)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := out.MarshalJSON()
	if strings.Contains(string(b), "hidden-value") || !strings.Contains(string(b), "machine.env.DB_PASSWORD") {
		t.Errorf("without values: %s", b)
	}
	var change server.HistoryEntry
	if err := change.UnmarshalJSON([]byte(`{"kind":"change","id":"ch-1"}`)); err != nil {
		t.Fatal(err)
	}
	if got, err := WithoutValues(change); err != nil || !reflectEqualJSON(t, got, change) {
		t.Errorf("a change entry: %v", err)
	}
	for _, raw := range []string{`{"kind":"version","paths":"hidden-value"}`, `{"paths":[{"value":"hidden-value"}]}`, `not json`} {
		var bad server.HistoryEntry
		_ = bad.UnmarshalJSON([]byte(raw))
		got, err := WithoutValues(bad)
		if err == nil {
			t.Errorf("%s: no error", raw)
		}
		if b, _ := got.MarshalJSON(); strings.Contains(string(b), "hidden-value") {
			t.Errorf("%s: an unreadable entry is given: %s", raw, b)
		}
	}
}

func reflectEqualJSON(t *testing.T, a, b server.HistoryEntry) bool {
	t.Helper()
	x, _ := a.MarshalJSON()
	y, _ := b.MarshalJSON()
	return string(x) == string(y)
}

// TestAMachineJoiningIsAnEntryOfItsOwn: a membership change is one entry
// with no path, never through minosd even in the time of an apply step on
// the machine, never merged with that machine's changes of the same time,
// and listed only when changes are asked for.
func TestAMachineJoiningIsAnEntryOfItsOwn(t *testing.T) {
	m := "cl-1/m1"
	joined := &server.MachineMembership{Event: server.MembershipJoined, Hostname: "worker-1", Role: server.Worker}
	changes := []server.Change{
		{Id: "ch-1", MachineId: &m, ObservedAt: t0, Kind: server.Added, Membership: joined},
		{Id: "ch-2", MachineId: &m, ObservedAt: t0, Path: "machine.certSANs", Kind: server.Added},
	}
	applies := []server.ApplyRequest{{Id: "ar-1", CreatedAt: t0, Machines: []server.MachineApplyProgress{
		{Machine: "10.0.0.1", MachineId: &m, State: server.MachineApplyConfirmed, StartedAt: at(-time.Minute), EndedAt: at(time.Minute)},
	}}}
	es, err := Entries(nil, applies, nil, changes, nil, Namer{line: "1.14"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	var member, other *server.HistoryChangeEntry
	for _, e := range es {
		if e.Kind != server.HistoryKindChange {
			continue
		}
		c, err := e.Item.AsHistoryChangeEntry()
		if err != nil {
			t.Fatal(err)
		}
		if c.Membership != nil {
			member = &c
		} else {
			other = &c
		}
	}
	if member == nil || other == nil {
		t.Fatalf("entries %+v", es)
	}
	if len(member.Paths) != 0 || member.ThroughMinosd || member.ApplyRequestId != nil || member.Id != "ch-1" || *member.Membership != *joined {
		t.Errorf("the membership entry: %+v", member)
	}
	if len(other.Paths) != 1 || !other.ThroughMinosd {
		t.Errorf("the machine's change of the same time: %+v", other)
	}
	only, err := Entries(nil, applies, nil, changes, []server.HistoryKind{server.HistoryKindApply}, Namer{line: "1.14"}, t0)
	if err != nil {
		t.Fatal(err)
	}
	if len(only) != 1 {
		t.Errorf("apply asked: %d entries", len(only))
	}
}
