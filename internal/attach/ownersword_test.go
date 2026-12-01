package attach

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The record in the cluster is an object of the cluster. These tests hold
// detach to this: for a machine, it acts on that record only where the
// owner's own copy, the file "attach --apply" wrote, says the same.

// leftAlone fails unless a run of detach changed no machine, said that the
// machine was not changed back, kept the record and the namespace, printed
// the patch in its listing and ended with a *ConfigLeftError that names
// --record-file.
func leftAlone(t *testing.T, f *fakeCluster, a *Access, why string) (listing, report string) {
	t.Helper()
	before := f.machineConfig(cp1)
	f.mutations = nil
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var l, r bytes.Buffer
	plan.Print(&l, true)
	c := plan.Config[0]
	if c.Remove || c.Restore != nil || !c.Blocked || !plan.RecordStays || plan.NamespaceRemove {
		t.Errorf("the plan: %+v, record stays %v, namespace goes %v", c, plan.RecordStays, plan.NamespaceRemove)
	}
	for _, s := range []string{"NOT CHANGED BACK by this command", "--record-file", why, ByHandPatches} {
		if !strings.Contains(l.String(), s) {
			t.Errorf("the listing does not say %q:\n%s", s, l.String())
		}
	}
	err = a.Detach(context.Background(), plan, &r)
	var left *ConfigLeftError
	if !errors.As(err, &left) || len(left.Machines) != 1 || !strings.Contains(err.Error(), "--record-file") || !strings.Contains(err.Error(), why) {
		t.Errorf("detach ended with %v\n%s", err, r.String())
	}
	if got := talosChanges(f); len(got) != 0 || f.machineConfig(cp1) != before {
		t.Errorf("a machine was changed: %v", got)
	}
	if !f.nsExists || !f.has("ConfigMap", RecordConfigMap) || f.record == "" {
		t.Errorf("the record or the namespace is gone: namespace %v, record %q", f.nsExists, f.record)
	}
	if !strings.Contains(r.String(), "DID NOT change back the Talos configuration of") || !strings.Contains(r.String(), "left the record of attach") {
		t.Errorf("the report:\n%s", r.String())
	}
	return l.String(), r.String()
}

// forge rewrites the record in the cluster, as someone who may update
// ConfigMaps in the namespace can.
func forge(t *testing.T, f *fakeCluster, oldNew ...string) {
	t.Helper()
	for i := 0; i < len(oldNew); i += 2 {
		if !strings.Contains(f.record, oldNew[i]) {
			t.Fatalf("the record does not hold %q:\n%s", oldNew[i], f.record)
		}
		f.record = strings.Replace(f.record, oldNew[i], oldNew[i+1], 1)
	}
	if _, err := parseRecord([]byte(f.record)); err != nil {
		t.Fatalf("the forged record is not one detach would use, and the test tests nothing: %v\n%s", err, f.record)
	}
}

// TestWithoutTheRecordFileNoMachineIsChanged: the record in the cluster
// alone changes no machine, whatever it says was there before; the same
// cluster with the file is detached clean.
func TestWithoutTheRecordFileNoMachineIsChanged(t *testing.T) {
	cases := []struct {
		name    string
		version string
		prior   func(*fakeCluster)
		says    string
	}{
		{"nothing before", "v1.14.5", nil, "attach wrote it over not in the configuration"},
		{"a field switched off", "v1.13.12", func(f *fakeCluster) { f.setField(cp1, false, nil, nil) }, `attach wrote it over the field, "enabled: false"`},
		{"a field switched off, with lists", "v1.14.5", func(f *fakeCluster) { f.setField(cp1, false, []string{"os:reader"}, []string{"monitoring"}) },
			"write them into the configuration only if you know that the machine held them"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, _, _ := attachedWith(t, c.version, c.prior)
			own := a.OwnersRecord
			if own == nil || !f.conf[cp1].feature().isOurs() {
				t.Fatal("not attached with a record file: the test tests nothing")
			}
			a.OwnersRecord = nil
			leftAlone(t, f, a, "no record file was given")
			l, _ := leftAlone(t, f, a, c.says) // a second run is no different
			if !strings.Contains(l, "Your own copy of it was not given") {
				t.Errorf("the listing does not say that no file was given:\n%s", l)
			}

			a.OwnersRecord = own
			if _, out, err := detachOnce(t, a); err != nil {
				t.Fatalf("with the file: %v\n%s", err, out)
			}
			if f.nsExists || f.record != "" || f.conf[cp1].feature().on() {
				t.Errorf("with the file, left: namespace %v, record %q, feature %s", f.nsExists, f.record, f.conf[cp1].feature())
			}
		})
	}
}

// TestAForgedRecordWritesNothingIntoAMachine: the record in the cluster is
// edited to say that the machine held a field with access lists before
// attach. Detach wrote that field, which the machine never held.
func TestAForgedRecordWritesNothingIntoAMachine(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	forge(t, f, `"form": "absent"`, `"form": "field", "enabled": false, "allowedRoles": ["os:admin"], "allowedKubernetesNamespaces": ["payments", "default"]`)
	l, _ := leftAlone(t, f, a, "says something else of this machine than the record in the cluster")
	if !strings.Contains(l, "write them into the configuration only if you know that the machine held them") {
		t.Errorf("the listing does not warn of the lists:\n%s", l)
	}
	f.neverSaw("payments")
}

// TestAForgedWroteNothingIsNotAnAnswer: attach wrote its document, and the
// record in the cluster is edited to say that attach wrote nothing because
// the feature was on already. Detach removed the record and the namespace,
// said "Detached" and left the feature on.
func TestAForgedWroteNothingIsNotAnAnswer(t *testing.T) {
	forged := func(t *testing.T) (*fakeCluster, *Access) {
		f, a, _, _ := attached(t, "v1.14.5")
		forge(t, f, `"form": "absent"`, `"form": "document", "allowedRoles": ["`+TalosRole+`"], "allowedKubernetesNamespaces": ["`+Namespace+`"]`,
			`"wrote": "document"`, `"wrote": "nothing"`)
		return f, a
	}
	t.Run("with the owner's file", func(t *testing.T) {
		f, a := forged(t)
		leftAlone(t, f, a, "the machine holds the feature exactly as attach writes it. If attach wrote it, it is still on")
	})
	t.Run("without a file", func(t *testing.T) {
		f, a := forged(t)
		a.OwnersRecord = nil
		leftAlone(t, f, a, "no record file was given")
	})
	t.Run("a machine that does not answer", func(t *testing.T) {
		f, a := forged(t)
		f.down[cp1] = true
		leftAlone(t, f, a, "whether it holds what attach writes is not known")
	})
}

// TestAGenuineWroteNothingNeedsTheFileOnlyWhereTheMachineHoldsAttachsForm:
// the owner had the feature on before attach. Where the machine holds
// exactly attach's form, "attach wrote nothing" is taken from the file and
// not from the cluster; where it holds a form attach does not write, there
// is nothing a record could hide, and detach ends clean without the file.
func TestAGenuineWroteNothingNeedsTheFileOnlyWhereTheMachineHoldsAttachsForm(t *testing.T) {
	t.Run("attach's form", func(t *testing.T) {
		f, a, _, out := attachedWith(t, "v1.14.5", func(f *fakeCluster) { used(f); f.setDoc(cp1, []string{TalosRole}, []string{Namespace}) })
		// Attach did not switch this machine on, and so writes nothing of
		// it into a file of the owner's, with or without a record in the
		// cluster.
		if a.OwnersRecord != nil || !strings.Contains(out, "NOT IN THE "+FileRecord+" OF THIS RUN: 10.6.0.2 (cp-1)") || !strings.Contains(out, "no "+FileRecord+" was written") {
			t.Fatalf("attach wrote a record file about a machine it did not switch on: %+v\n%s", a.OwnersRecord, out)
		}
		// A file that does say it, as an earlier version of attach wrote.
		own, err := parseRecord([]byte(f.record))
		if err != nil {
			t.Fatal(err)
		}
		// Said once: the note for a machine detach leaves on with the
		// file's word is not said of one it leaves for want of that word.
		if l, r := leftAlone(t, f, a, "no record file was given"); strings.Contains(l, unprovenLeft) || strings.Contains(r, unprovenLeft) {
			t.Errorf("a machine that is not changed back for want of the file is also said to be left on for good:\n%s\n%s", l, r)
		}
		a.OwnersRecord = own
		if _, out, err := detachOnce(t, a); err != nil || f.nsExists || !f.conf[cp1].feature().isOurs() || !strings.Contains(out, unprovenLeft) {
			t.Fatalf("with the file: %v, namespace %v, feature %s\n%s", err, f.nsExists, f.conf[cp1].feature(), out)
		}
	})
	t.Run("the owner's wider form", func(t *testing.T) {
		f, a, _, _ := attachedWith(t, "v1.14.5", func(f *fakeCluster) {
			used(f)
			f.setDoc(cp1, []string{"os:reader", TalosRole}, []string{"backup", Namespace})
		})
		before := f.machineConfig(cp1)
		a.OwnersRecord = nil
		f.mutations = nil
		if _, out, err := detachOnce(t, a); err != nil || f.nsExists || f.machineConfig(cp1) != before || len(talosChanges(f)) != 0 {
			t.Fatalf("without the file: %v, namespace %v, changes %v\n%s", err, f.nsExists, talosChanges(f), out)
		}
	})
}

// TestAForgedRecordDoesNotDeleteTheOwnersDocument: the owner's own feature
// was exactly what attach writes, so attach wrote nothing. The record in
// the cluster is edited to say that attach wrote the document over nothing.
// Detach must not delete the owner's document on that word.
func TestAForgedRecordDoesNotDeleteTheOwnersDocument(t *testing.T) {
	f, a, _, _ := attachedWith(t, "v1.14.5", func(f *fakeCluster) { used(f); f.setDoc(cp1, []string{TalosRole}, []string{Namespace}) })
	if !strings.Contains(f.record, `"wrote": "nothing"`) {
		t.Fatalf("the record: %s", f.record)
	}
	rec, err := parseRecord([]byte(f.record))
	if err != nil {
		t.Fatal(err)
	}
	rec.Machines[0].Wrote = WroteDocument
	if a.OwnersRecord != nil {
		t.Fatalf("attach wrote a record file about a machine it did not switch on: %+v", a.OwnersRecord)
	}
	rec.Machines[0].Prior = absent()
	b, err := rec.marshal()
	if err != nil {
		t.Fatal(err)
	}
	f.record = string(b)
	leftAlone(t, f, a, "no record file was given")
	if !f.conf[cp1].feature().isOurs() {
		t.Errorf("the owner's document is now %s", f.conf[cp1].feature())
	}
}

// TestARecordFileThatDoesNotNameTheMachine: a file of another cluster, or
// of an attach before the machine joined the control plane, is no word
// about this machine.
func TestARecordFileThatDoesNotNameTheMachine(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	other := *a.OwnersRecord
	other.Machines = append([]MachineRecord(nil), other.Machines...)
	other.Machines[0].Name = "some-other-machine"
	a.OwnersRecord = &other
	leftAlone(t, f, a, "no record file given with --record-file names this machine")
}

// TestLoadRecordFile: the file attach wrote is read; anything else is
// refused with the path and nothing of the content.
func TestLoadRecordFile(t *testing.T) {
	_, a, _, _ := attached(t, "v1.14.5")
	good, err := (a.OwnersRecord).manifest()
	if err != nil {
		t.Fatal(err)
	}
	const marker = "MARKER-OF-THE-CONTENT"
	dir := t.TempDir()
	write := func(name string, b []byte) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, b, 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	r, err := LoadRecordFile(write("good.yaml", good))
	if err != nil || len(r.Machines) != 1 || r.Machines[0].Wrote != WroteDocument || !r.Machines[0].Prior.equal(absent()) {
		t.Fatalf("the file attach wrote: %v, %+v", err, r)
	}
	g := string(good)
	bad := map[string][]byte{
		"empty":                        nil,
		"not YAML":                     []byte(marker + ": [\n"),
		"another file":                 []byte("context: " + marker + "\ncontexts: {}\n"),
		"two documents":                []byte(g + "---\n" + g),
		"another name":                 []byte(strings.Replace(g, "name: "+RecordConfigMap, "name: "+marker, 1)),
		"another namespace":            []byte(strings.Replace(g, "namespace: "+Namespace, "namespace: "+marker, 1)),
		"another kind":                 []byte(strings.Replace(g, "kind: ConfigMap", "kind: Secret", 1)),
		"a second key":                 []byte(g + "  other: " + marker + "\n"),
		"a field attach did not write": []byte(g + "binaryData: {}\n"),
		"a record attach cannot write": []byte(strings.Replace(g, `"wrote": "document"`, `"wrote": "nothing"`, 1)),
		"an unknown key in the record": []byte(strings.Replace(g, `"wrote": "document"`, `"wrote": "document", "x": "`+marker+`"`, 1)),
		"too large":                    append([]byte(g), bytes.Repeat([]byte("# "+marker+"\n"), maxRecordBytes/8)...),
	}
	for name, b := range bad {
		p := write("bad.yaml", b)
		r, err := LoadRecordFile(p)
		if err == nil || r != nil {
			t.Errorf("%s: read as %+v", name, r)
			continue
		}
		if !strings.Contains(err.Error(), p) || strings.Contains(err.Error(), marker) {
			t.Errorf("%s: the error must name the path and nothing of the content: %v", name, err)
		}
	}
	for name, p := range map[string]string{"missing": filepath.Join(dir, "none.yaml"), "a directory": dir} {
		if r, err := LoadRecordFile(p); err == nil || r != nil || !strings.Contains(err.Error(), p) {
			t.Errorf("%s: %v, %+v", name, err, r)
		}
	}
}

// TestOwnersWord: the two records agree about a machine only when both say
// the same of what was there and of what attach wrote; where the machine is
// and which Talos it ran are not compared.
func TestOwnersWord(t *testing.T) {
	off := false
	rec := MachineRecord{Name: "cp-1", Address: "10.6.0.2", Talos: "v1.14.5", Prior: Feature{Form: FormField, Enabled: &off}, Wrote: WroteDocument}
	with := func(change func(*MachineRecord)) *Record {
		m := rec
		change(&m)
		return &Record{Version: recordVersion, Machines: []MachineRecord{m}}
	}
	cases := map[string]struct {
		own  *Record
		want bool
	}{
		"no file":             {nil, false},
		"the same":            {with(func(*MachineRecord) {}), true},
		"moved and upgraded":  {with(func(m *MachineRecord) { m.Address, m.Talos = "10.6.0.9", "v1.13.12" }), true},
		"another machine":     {with(func(m *MachineRecord) { m.Name = "cp-2" }), false},
		"another form wrote":  {with(func(m *MachineRecord) { m.Wrote = WroteField }), false},
		"another prior":       {with(func(m *MachineRecord) { m.Prior = absent() }), false},
		"lists in the prior":  {with(func(m *MachineRecord) { m.Prior.Roles = []string{"os:reader"} }), false},
		"enabled not written": {with(func(m *MachineRecord) { m.Prior.Enabled = nil }), false},
	}
	for name, c := range cases {
		got, why := ownersWord(c.own, &rec)
		if got != c.want || (why == "") != got {
			t.Errorf("%s: %v, %q", name, got, why)
		}
	}
}

// again runs "attach --apply" once more into a directory of its own and
// returns what the owner then holds from that run: the record file it
// wrote, or nothing.
func again(t *testing.T, a *Access, m *Material) (out string, files []string) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "again")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := a.Apply(context.Background(), m, dir, &b); err != nil {
		t.Fatalf("attach again: %v\n%s", err, b.String())
	}
	if p := filepath.Join(dir, FileRecord); fileExists(p) {
		files = append(files, p)
	}
	return b.String(), files
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// TestASecondAttachPutsNothingOfTheClustersRecordIntoTheOwnersFile: the
// record in the cluster is edited, and "attach --apply" runs again. Attach
// copied what the record said into the new attach-record.yaml, and detach
// with that file then did what the edited record asked. Nothing the record
// in the cluster says of a machine that holds attach's form may reach a
// file of the owner's, also when the record no longer names the machine.
func TestASecondAttachPutsNothingOfTheClustersRecordIntoTheOwnersFile(t *testing.T) {
	ours := `"form": "document", "allowedRoles": ["` + TalosRole + `"], "allowedKubernetesNamespaces": ["` + Namespace + `"]`
	cases := []struct {
		name  string
		forge []string
		first string // what detach says with the file of the first attach
	}{
		{"lists that the machine never held",
			[]string{`"form": "absent"`, `"form": "field", "enabled": false, "allowedRoles": ["os:admin"], "allowedKubernetesNamespaces": ["payments", "default"]`},
			"says something else of this machine than the record in the cluster"},
		{"attach wrote nothing",
			[]string{`"form": "absent"`, ours, `"wrote": "document"`, `"wrote": "nothing"`},
			"says something else of this machine than the record in the cluster"},
		{"the machine is taken out of the record",
			[]string{`"name": "cp-1"`, `"name": "cp-9"`},
			"says something else of this machine than the record in the cluster"},
		// Nothing to edit: the record is deleted, and the second attach
		// cannot know that attach ran before.
		{"the record is deleted", nil,
			"says something else of this machine than the record in the cluster"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, m, _ := attached(t, "v1.14.5")
			first := a.OwnersRecord
			if c.forge == nil {
				f.remove("v1", "ConfigMap", RecordConfigMap)
				f.record = ""
			} else {
				forge(t, f, c.forge...)
			}
			out, files := again(t, a, m)
			if len(files) != 0 {
				b, _ := os.ReadFile(files[0])
				t.Errorf("the second attach wrote a record file about a machine it did not decide about itself:\n%s", b)
			}
			if !strings.Contains(out, "NOT IN THE "+FileRecord+" OF THIS RUN: 10.6.0.2 (cp-1)") || !strings.Contains(out, "no "+FileRecord+" was written") {
				t.Errorf("attach does not say which machine its file does not cover:\n%s", out)
			}
			// With what the second run gave the owner, and nothing else.
			own, err := LoadRecordFiles(files)
			if err != nil {
				t.Fatal(err)
			}
			a.OwnersRecord = own
			leftAlone(t, f, a, "--record-file")
			// With the file of the first attach: it does not say what the
			// edited record says.
			a.OwnersRecord = first
			leftAlone(t, f, a, c.first)
		})
	}
}

// TestASecondAttachWritesWhatItDecidedItself: where the machine no longer
// holds attach's change, the second run reads and changes it itself, and
// its file says so. That file alone detaches the cluster; together with the
// file of the first attach, which says something else of the same machine,
// it is refused, with the two paths and nothing the files hold.
func TestASecondAttachWritesWhatItDecidedItself(t *testing.T) {
	f, a, m, _ := attached(t, "v1.14.5")
	firstDir := t.TempDir()
	b, err := a.OwnersRecord.manifest()
	if err != nil {
		t.Fatal(err)
	}
	firstFile := filepath.Join(firstDir, FileRecord)
	if err := os.WriteFile(firstFile, b, 0o644); err != nil {
		t.Fatal(err)
	}
	// The owner took attach's document out and left a field of their own.
	f.conf[cp1].doc = nil
	f.setField(cp1, false, []string{"os:reader"}, []string{"monitoring"})
	out, files := again(t, a, m)
	if len(files) != 1 || strings.Contains(out, "NOT IN THE") {
		t.Fatalf("the second attach: files %v\n%s", files, out)
	}
	if _, err := LoadRecordFiles([]string{firstFile, files[0]}); err == nil || !strings.Contains(err.Error(), firstFile) || !strings.Contains(err.Error(), files[0]) ||
		!strings.Contains(err.Error(), `"cp-1"`) || strings.Contains(err.Error(), "monitoring") || strings.Contains(err.Error(), "os:reader") {
		t.Fatalf("two files that say different things of one machine: %v", err)
	}
	if r, err := LoadRecordFiles([]string{files[0], files[0]}); err != nil || len(r.Machines) != 1 {
		t.Fatalf("the same file twice: %v, %+v", err, r)
	}
	if a.OwnersRecord, err = LoadRecordFiles(files); err != nil {
		t.Fatal(err)
	}
	if _, report, err := detachOnce(t, a); err != nil || f.nsExists {
		t.Fatalf("detach with the file of the second attach: %v\n%s", err, report)
	}
	if got := f.conf[cp1].feature(); got.Form != FormField || got.on() || !sameList(got.Roles, []string{"os:reader"}) || !sameList(got.Namespaces, []string{"monitoring"}) {
		t.Errorf("after detach the feature is %s", got)
	}
}

// TestAMachineOnlyTheOwnersFileNames: the machine's entry is taken out of
// the record in the cluster, or the record is deleted, while the machine
// holds attach's change. Detach said "there is no record ... (attach by
// hand writes none)" and removed the record and the namespace. The owner's
// file says that attach was here: the namespace stays, and the record if
// there is one.
func TestAMachineOnlyTheOwnersFileNames(t *testing.T) {
	cases := map[string]func(*fakeCluster){
		"the record is deleted": func(f *fakeCluster) { f.remove("v1", "ConfigMap", RecordConfigMap); f.record = "" },
		"the entry is renamed":  func(f *fakeCluster) { f.record = strings.Replace(f.record, `"name": "cp-1"`, `"name": "cp-9"`, 1) },
	}
	for name, change := range cases {
		t.Run(name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			change(f)
			recordThere := f.record != ""
			before := f.machineConfig(cp1)
			f.mutations = nil
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var l, r bytes.Buffer
			plan.Print(&l, true)
			c := plan.Config[0]
			if c.Remove || !c.Blocked || !c.OwnersOnly || plan.NamespaceRemove || plan.RecordStays != recordThere {
				t.Errorf("the plan: %+v, namespace goes %v, record stays %v", c, plan.NamespaceRemove, plan.RecordStays)
			}
			const says = "Your record file names this machine (before attach: not in the configuration; attach wrote: \"document\") and the record in the cluster does not"
			for _, s := range []string{says, ByHandPatches, "The namespace " + Namespace + " stays"} {
				if !strings.Contains(l.String(), s) {
					t.Errorf("the listing does not say %q:\n%s", s, l.String())
				}
			}
			if strings.Contains(l.String(), "attach by hand writes none") {
				t.Errorf("the listing speaks of an attach by hand:\n%s", l.String())
			}
			err = a.Detach(context.Background(), plan, &r)
			var left *ConfigLeftError
			if !errors.As(err, &left) || !strings.Contains(err.Error(), says) {
				t.Errorf("detach ended with %v\n%s", err, r.String())
			}
			if !f.nsExists || (f.record != "") != recordThere || f.machineConfig(cp1) != before || len(talosChanges(f)) != 0 {
				t.Errorf("namespace %v, record %q, changes %v\n%s", f.nsExists, f.record, talosChanges(f), r.String())
			}
			if !strings.Contains(r.String(), "left the namespace "+Namespace) {
				t.Errorf("the report does not say that the namespace is left:\n%s", r.String())
			}
		})
	}
}

// TestTwoRecordFilesThatDifferOnlyInWhatAttachWrote: the same form before
// attach, and the field in one file, the document in the other. The two
// files do not say the same of the machine.
func TestTwoRecordFilesThatDifferOnlyInWhatAttachWrote(t *testing.T) {
	file := func(wrote string) *Record {
		return &Record{Version: recordVersion, Machines: []MachineRecord{{Name: "cp-1", Address: "10.6.0.2", Talos: "v1.14.5", Prior: absent(), Wrote: wrote}}}
	}
	all := file(WroteField)
	from := map[string]string{"cp-1": "/one"}
	if err := all.add(file(WroteField), from, "/two"); err != nil || len(all.Machines) != 1 {
		t.Fatalf("the same entry twice: %v", err)
	}
	if err := all.add(file(WroteDocument), from, "/two"); err == nil || !strings.Contains(err.Error(), "/one") || !strings.Contains(err.Error(), "/two") {
		t.Errorf("the field in one file and the document in the other: %v", err)
	}
}

// TestAMachineTheFileNamesThatIsNoLongerAttachs: the owner's file says
// that attach switched the feature on, the record in the cluster no longer
// names the machine, and the machine holds a form attach does not write.
// It is left as before, and detach does not say that nothing speaks of
// attach's part in it: the file does.
func TestAMachineTheFileNamesThatIsNoLongerAttachs(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.remove("v1", "ConfigMap", RecordConfigMap)
	f.record = ""
	f.setDoc(cp1, []string{"os:reader", TalosRole}, []string{"backup", Namespace})
	before := f.machineConfig(cp1)
	f.mutations = nil
	plan, out, err := detachOnce(t, a)
	if err != nil || plan.Config[0].Blocked || f.nsExists || len(talosChanges(f)) != 0 || f.machineConfig(cp1) != before {
		t.Fatalf("detach: %v, plan %+v, namespace %v, changes %v\n%s", err, plan.Config[0], f.nsExists, talosChanges(f), out)
	}
	if !strings.Contains(out, `Your record file names this machine (before attach: not in the configuration; attach wrote: "document") and the record in the cluster does not; the form is no longer attach's`) ||
		strings.Contains(out, "nothing says that attach had a part in it") {
		t.Errorf("detach says:\n%s", out)
	}
}
