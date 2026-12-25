package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// What these tests are about: the configuration of a machine can hold the
// feature in two forms, Talos merges a patch into what is there, and a
// cluster moves on between attach and detach (an upgrade, a node that is
// down). Attach must refuse where the result would not be exactly the
// inventory; detach must take back what attach wrote in whichever form it
// is, and must not be stopped by what has no part in it.

const cp1 = "10.6.0.2"

// writtenMaterial writes the attach material of a line and returns it with its
// directory.
func writtenMaterial(t *testing.T, line Line) (*Material, string) {
	t.Helper()
	m, err := render(testParams(t, line), testNow)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "out")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	return m, dir
}

// upgradeTo moves every node, and the talosctl at hand, to a version.
func (f *fakeCluster) upgradeTo(version string) {
	for i := range f.nodes {
		f.nodes[i].Talos = version
	}
	f.clientVersion = version
}

func talosChanges(f *fakeCluster) []string {
	var out []string
	for _, m := range f.mutations {
		if strings.HasPrefix(m, "talos ") {
			out = append(out, m)
		}
	}
	return out
}

// TestModelMergesAPatchIntoWhatIsThere pins the model to what talosctl
// does: the attach patch of Talos 1.13 over a field that is switched off
// and names lists gives the lists of both, switched on. That is why attach
// deletes such a field first.
func TestModelMergesAPatchIntoWhatIsThere(t *testing.T) {
	f := newFakeCluster(t, "v1.13.12")
	f.setField(cp1, false, []string{"os:reader"}, []string{"monitoring"})
	if _, err := f.patchMachine(cp1, [][]byte{oursPatch(Line113)}); err != nil {
		t.Fatal(err)
	}
	got := f.state(cp1).String()
	if want := `on, roles ["os:reader" "os:admin"], namespaces ["monitoring" "minosd-system"]`; got != want {
		t.Errorf("the model gives %q, talosctl 1.13.12 gives %q", got, want)
	}
	// Deleted first, in the same call, the result is attach's form alone.
	f.setField(cp1, false, []string{"os:reader"}, []string{"monitoring"})
	if _, err := f.patchMachine(cp1, [][]byte{deletePatch(FormField), oursPatch(Line113)}); err != nil {
		t.Fatal(err)
	}
	if got := f.conf[cp1].feature(); !got.equal(ours(Line113)) {
		t.Errorf("after delete and write the model holds %s", got)
	}
}

// priorForm is one form in which a configuration can hold the feature
// before attach.
type priorForm struct {
	name string
	set  func(f *fakeCluster)
	// refused says that attach must refuse this form, with these words.
	refused string
}

// used marks a cluster on which the feature was on before: Talos has
// created its kind and the Service.
func used(f *fakeCluster) { f.crd, f.invKey, f.svc = true, true, true }

// The forms of the field: all of them exist on Talos 1.13, and on Talos 1.14
// in a cluster that was upgraded.
var fieldForms = []priorForm{
	{"absent", func(f *fakeCluster) {}, ""},
	{"field-empty", func(f *fakeCluster) { f.conf[cp1].field = &accessConf{} }, ""},
	{"field-disabled", func(f *fakeCluster) { f.setField(cp1, false, nil, nil) }, ""},
	{"field-disabled-with-lists", func(f *fakeCluster) { f.setField(cp1, false, []string{"os:reader"}, []string{"monitoring"}) }, ""},
	{"field-disabled-with-the-lists-of-attach", func(f *fakeCluster) { f.setField(cp1, false, []string{TalosRole}, []string{Namespace}) }, ""},
	{"field-lists-without-enabled", func(f *fakeCluster) {
		f.conf[cp1].field = &accessConf{roles: []string{"os:reader"}, namespaces: []string{"monitoring"}}
	}, ""},
	{"field-on-as-attach-writes-it", func(f *fakeCluster) { used(f); f.setField(cp1, true, []string{TalosRole}, []string{Namespace}) }, ""},
	{"field-on-wider-and-lets-the-agent-in", func(f *fakeCluster) {
		used(f)
		f.setField(cp1, true, []string{"os:reader", TalosRole}, []string{"backup", Namespace})
	}, ""},
	{"field-on-for-someone-else", func(f *fakeCluster) { used(f); f.setField(cp1, true, []string{"os:reader"}, []string{"backup"}) },
		"attach does not edit it"},
	{"field-on-with-a-lesser-role", func(f *fakeCluster) { used(f); f.setField(cp1, true, []string{"os:reader"}, []string{Namespace}) },
		"attach does not edit it"},
}

// The forms of the document, on Talos 1.14 only.
var documentForms = []priorForm{
	{"document-as-attach-writes-it", func(f *fakeCluster) { used(f); f.setDoc(cp1, []string{TalosRole}, []string{Namespace}) }, ""},
	{"document-wider-and-lets-the-agent-in", func(f *fakeCluster) {
		used(f)
		f.setDoc(cp1, []string{"os:reader", TalosRole}, []string{"backup", Namespace})
	}, ""},
	{"document-for-someone-else", func(f *fakeCluster) { used(f); f.setDoc(cp1, []string{"os:reader"}, []string{"backup"}) },
		"attach does not edit it"},
	{"document-without-roles", func(f *fakeCluster) { used(f); f.setDoc(cp1, nil, []string{Namespace}) }, "attach does not edit it"},
}

func writePatches(b *strings.Builder, calls [][][]byte) {
	if len(calls) == 0 {
		b.WriteString("  no call of talosctl patch: the configuration is not changed\n")
	}
	for i, call := range calls {
		fmt.Fprintf(b, "  call %d of talosctl patch machineconfig --mode=no-reboot, %d patch(es) in this order:\n", i+1, len(call))
		for j, p := range call {
			fmt.Fprintf(b, "  --- patch %d\n", j+1)
			for _, line := range strings.SplitAfter(string(p), "\n") {
				if line != "" {
					b.WriteString("  | " + line)
				}
			}
		}
	}
}

// TestPriorForms attaches and detaches a cluster for every form in which
// the configuration can hold the feature before attach, on both lines and
// across an upgrade from 1.13 to 1.14 in between. After detach the
// configuration must be, byte for byte in the model, what it was before
// attach. What attach and detach do for each form (the patches, in their
// calls, and the record) is pinned in a golden file.
func TestPriorForms(t *testing.T) {
	runs := []struct {
		dir       string
		version   string
		upgradeTo string
		forms     []priorForm
	}{
		{"1.13", "v1.13.12", "", fieldForms},
		{"1.14", "v1.14.5", "", append(append([]priorForm{}, fieldForms...), documentForms...)},
		{"1.13-then-upgraded-to-1.14", "v1.13.12", "v1.14.5", fieldForms},
	}
	for _, run := range runs {
		for _, form := range run.forms {
			t.Run(run.dir+"/"+form.name, func(t *testing.T) {
				f := newFakeCluster(t, run.version)
				form.set(f)
				before, beforeConfig := f.conf[cp1].feature(), f.machineConfig(cp1)
				line, _ := LineOf(run.version)
				a := f.access1()
				m, dir := writtenMaterial(t, line)

				var g strings.Builder
				fmt.Fprintf(&g, "Talos %s, prior form: %s\n\nbefore attach: %s\n\nattach:\n", run.version, form.name, before)
				var out bytes.Buffer
				err := a.Apply(context.Background(), m, dir, &out)
				if form.refused != "" {
					if err == nil || !strings.Contains(err.Error(), form.refused) {
						t.Fatalf("attach: %v, want a refusal that says %q", err, form.refused)
					}
					if len(f.mutations) != 0 || f.machineConfig(cp1) != beforeConfig {
						t.Errorf("attach refused after it changed: %v", f.mutations)
					}
					fmt.Fprintf(&g, "  refused, nothing changed: %s\n", err)
					golden(t, filepath.Join("forms", run.dir, form.name+".txt"), g.String())
					return
				}
				if err != nil {
					t.Fatalf("attach: %v\n%s", err, out.String())
				}
				ownersCopy(t, a, dir)
				writePatches(&g, f.patched)
				attachedAs := f.conf[cp1].feature()
				fmt.Fprintf(&g, "\nattached: %s\n\nrecord:\n", attachedAs)
				for _, l := range strings.SplitAfter(f.record, "\n") {
					if l != "" {
						g.WriteString("  | " + l)
					}
				}
				if !attachedAs.allowsUs() {
					t.Fatalf("attached, and the feature does not let the agent in: %s", attachedAs)
				}
				// Where attach changed the configuration, the result is its
				// own form and nothing of the owner's lists.
				if len(f.patched) > 0 && !attachedAs.equal(ours(line)) {
					t.Errorf("attach changed the configuration to %s", attachedAs)
				}
				if before.on() && len(f.patched) > 0 {
					t.Error("attach changed a feature that was on")
				}

				if run.upgradeTo != "" {
					f.upgradeTo(run.upgradeTo)
					fmt.Fprintf(&g, "\nupgraded to Talos %s: the configuration is kept as it is\n", run.upgradeTo)
				}
				f.patched = nil
				plan, err := a.BuildPlan(context.Background())
				if err != nil {
					t.Fatal(err)
				}
				out.Reset()
				err = a.Detach(context.Background(), plan, &out)
				if before.isOurs() {
					// Attach did not switch this machine on and wrote nothing
					// of it into the owner's file: detach leaves it.
					var left *ConfigLeftError
					if !errors.As(err, &left) || a.OwnersRecord != nil || len(f.patched) != 0 || f.machineConfig(cp1) != beforeConfig || !f.nsExists || f.record == "" {
						t.Fatalf("detach of a machine attach did not switch on: %v, patches %v, namespace %v\n%s", err, f.patched, f.nsExists, out.String())
					}
					g.WriteString("\ndetach:\n  no patch: attach did not switch the feature on and no record file names the machine; left as it is, the record and the namespace stay, exit 1\n")
					f.neverSaw(configMarker)
					golden(t, filepath.Join("forms", run.dir, form.name+".txt"), g.String())
					return
				}
				if err != nil {
					t.Fatalf("detach: %v\n%s", err, out.String())
				}
				g.WriteString("\ndetach:\n")
				writePatches(&g, f.patched)
				after := f.conf[cp1].feature()
				fmt.Fprintf(&g, "\nafter detach: %s\n", after)
				if !after.equal(before) || f.machineConfig(cp1) != beforeConfig {
					t.Errorf("after detach the configuration holds the feature as %s; before attach it was %s", after, before)
				}
				if f.nsExists || len(f.entries) != 0 || f.record != "" {
					t.Errorf("left in the cluster: namespace %v, objects %v", f.nsExists, f.entries)
				}
				f.neverSaw(configMarker)
				golden(t, filepath.Join("forms", run.dir, form.name+".txt"), g.String())
			})
		}
	}
}

// golden compares text with a golden file, or writes the file with -update.
func golden(t *testing.T, name, got string) {
	t.Helper()
	path := filepath.Join("testdata", "golden", name)
	if *update {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("%v (run go test ./internal/attach -update to create it)", err)
	}
	if string(want) != got {
		t.Errorf("%s differs; if the change is meant, run go test ./internal/attach -update and review the difference. Got:\n%s", path, got)
	}
}

// The tests named TestReview... hold cases in which a detach without the
// record would leave the owner's configuration other than it was.

// TestReviewAnExplicitlySwitchedOffFieldComesBack: the configuration says
// "enabled: false" on Talos 1.13. Attach switches it on; detach must put
// the owner's "enabled: false" back, not remove the field.
func TestReviewAnExplicitlySwitchedOffFieldComesBack(t *testing.T) {
	f, a, _, _ := attachedWith(t, "v1.13.12", func(f *fakeCluster) { f.setField(cp1, false, nil, nil) })
	if got := f.conf[cp1].feature(); !got.equal(ours(Line113)) {
		t.Fatalf("attached, the feature is %s", got)
	}
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	c := f.conf[cp1].field
	if c == nil || c.enabled == nil || *c.enabled || len(c.roles) != 0 || len(c.namespaces) != 0 {
		t.Errorf("after detach the field is %+v, want exactly \"enabled: false\"", c)
	}
}

// TestReviewAFeatureThatWasOnStaysOn: the feature was on before attach in
// exactly the form attach writes, and nothing records who switched it on.
// Detach leaves the machine as it is; and since no file of the owner's
// says that attach wrote nothing there, it does not end clean either.
func TestReviewAFeatureThatWasOnStaysOn(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			f, a, _, report := attachedWith(t, version, func(f *fakeCluster) {
				used(f)
				f.setOn(cp1, []string{TalosRole}, []string{Namespace})
			})
			if !strings.Contains(report, "attach did not switch it on: detach will leave it on") {
				t.Errorf("attach does not say it:\n%s", report)
			}
			before := f.conf[cp1].feature()
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var out bytes.Buffer
			var left *ConfigLeftError
			if err := a.Detach(context.Background(), plan, &out); !errors.As(err, &left) || a.OwnersRecord != nil {
				t.Fatalf("detach: %v\n%s", err, out.String())
			}
			if got := talosChanges(f); len(got) != 0 {
				t.Errorf("the Talos configuration was changed: %v", got)
			}
			if got := f.conf[cp1].feature(); !got.equal(before) || !f.state(cp1).Enabled {
				t.Errorf("after detach the feature is %s", got)
			}
			if !strings.Contains(out.String(), "the record in the cluster says that attach changed nothing on this machine") || !strings.Contains(out.String(), "no record file was given") || !strings.Contains(out.String(), stillLetsIn) {
				t.Errorf("detach does not say that it left the feature on, and what that grants:\n%s", out.String())
			}
			if !f.nsExists || f.record == "" {
				t.Error("the namespace or the record is gone while the machine holds attach's form")
			}
		})
	}
}

// TestReviewDetachAfterAnUpgradeFrom113: attach on Talos 1.13 writes the
// field; an upgrade to 1.14 keeps it as a field. Detach on 1.14 must find
// it there and put back what was before, also when that was a field that
// said "enabled: false", which Talos 1.14 would not let stand next to a
// document.
func TestReviewDetachAfterAnUpgradeFrom113(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(*fakeCluster)
		patches string
	}{
		{"nothing before", nil, "talos field-delete 10.6.0.2"},
		{"switched off before", func(f *fakeCluster) { f.setField(cp1, false, nil, nil) }, "talos field-delete+field 10.6.0.2"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f := newFakeCluster(t, "v1.13.12")
			if c.prepare != nil {
				c.prepare(f)
			}
			before := f.conf[cp1].feature()
			a := f.access1()
			m, dir := writtenMaterial(t, Line113)
			if err := a.Apply(context.Background(), m, dir, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			ownersCopy(t, a, dir)
			f.upgradeTo("v1.14.5")
			if f.conf[cp1].field == nil || f.conf[cp1].doc != nil || !f.state(cp1).Enabled {
				t.Fatalf("after the upgrade the model holds %+v", f.conf[cp1])
			}
			f.mutations = nil
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Config) != 1 || !plan.Config[0].Remove || plan.Config[0].Line != Line114 {
				t.Fatalf("the plan: %+v", plan.Config)
			}
			var out bytes.Buffer
			if err := a.Detach(context.Background(), plan, &out); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			if got := strings.Join(talosChanges(f), ", "); got != c.patches {
				t.Errorf("patches applied: %s; want %s", got, c.patches)
			}
			if got := f.conf[cp1].feature(); !got.equal(before) || f.state(cp1).Enabled {
				t.Errorf("after detach the feature is %s; before attach it was %s", got, before)
			}
			if f.nsExists {
				t.Error("the namespace is still there")
			}
		})
	}
}

// TestReviewDetachWorksOnALineItWasNotTriedOn: a cluster that moved to a
// Talos line this version does not know is still detached: detach does its
// work with a Talos client of that line, and says what it could not
// verify.
func TestReviewDetachWorksOnALineItWasNotTriedOn(t *testing.T) {
	for _, version := range []string{"v1.15.1", "v1.15.0-beta.0", "v2.0.0"} {
		t.Run(version, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			f.upgradeTo(version)
			f.mutations = nil
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var listing bytes.Buffer
			plan.Print(&listing, true)
			if !plan.Config[0].Remove || !strings.Contains(listing.String(), "Talos "+version+" is not a line this minosctl was tried on (1.13 and 1.14). Not verified:") {
				t.Fatalf("the plan: %+v\n%s", plan.Config, listing.String())
			}
			var out bytes.Buffer
			if err := a.Detach(context.Background(), plan, &out); err != nil {
				t.Fatalf("detach: %v\n%s", err, out.String())
			}
			if !strings.Contains(out.String(), "Not verified:") {
				t.Errorf("detach does not say what it could not verify:\n%s", out.String())
			}
			if f.nsExists || len(f.entries) != 0 || !f.conf[cp1].feature().equal(absent()) {
				t.Errorf("left: namespace %v, objects %v, feature %s", f.nsExists, f.entries, f.conf[cp1].feature())
			}
		})
	}
}

// TestDetachWithoutARecord: a cluster attached by hand has no record.
// Detach removes what carries the labels of attach, and never switches off
// the feature: nothing proves that attach switched it on. It says so,
// prints the patch, and reports that it is not finished.
func TestDetachWithoutARecord(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5", "v1.15.1"} {
		t.Run(version, func(t *testing.T) {
			at := version
			if version == "v1.15.1" {
				at = "v1.14.5"
			}
			f, a, _, _ := attached(t, at)
			f.upgradeTo(version)
			// As after the steps of STEPS.md: everything but the record.
			f.remove("v1", "ConfigMap", RecordConfigMap)
			f.record = ""
			a.OwnersRecord = nil // attach by hand writes no file either
			before := f.conf[cp1].feature()
			f.mutations = nil

			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			var listing bytes.Buffer
			plan.Print(&listing, true)
			for _, s := range []string{"No record of attach", "NOT CHANGED BACK by this command", "detach does not switch off what it cannot prove it switched on",
				"$patch: delete", "Would remove the namespace minosd-system.", stillLetsIn} {
				if !strings.Contains(listing.String(), s) {
					t.Errorf("the dry run does not say %q:\n%s", s, listing.String())
				}
			}
			var out bytes.Buffer
			err = a.Detach(context.Background(), plan, &out)
			var left *ConfigLeftError
			if !errors.As(err, &left) || len(left.Machines) != 1 {
				t.Fatalf("detach returned %v\n%s", err, out.String())
			}
			if got := talosChanges(f); len(got) != 0 {
				t.Errorf("the Talos configuration was changed without a record: %v", got)
			}
			if got := f.conf[cp1].feature(); !got.equal(before) {
				t.Errorf("the feature is now %s", got)
			}
			// Everything that carries the labels of attach is gone.
			if f.nsExists || len(f.entries) != 0 {
				t.Errorf("left in the cluster: namespace %v, objects %v", f.nsExists, f.entries)
			}
		})
	}
	t.Run("a feature someone else switched on, in another form", func(t *testing.T) {
		f, a, _, _ := attachedWith(t, "v1.14.5", func(f *fakeCluster) {
			used(f)
			f.setDoc(cp1, []string{"os:reader", TalosRole}, []string{"backup", Namespace})
		})
		f.remove("v1", "ConfigMap", RecordConfigMap)
		f.record = ""
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if err := a.Detach(context.Background(), plan, &out); err != nil {
			t.Fatalf("detach: %v", err)
		}
		if got := talosChanges(f); len(got) != 0 || !f.state(cp1).Enabled {
			t.Errorf("the Talos configuration was changed: %v", got)
		}
		if !strings.Contains(out.String(), "nothing says that attach had a part in it") {
			t.Errorf("detach does not say why:\n%s", out.String())
		}
	})
}

// TestARecordCannotSwitchTheFeatureOn: the record lies in the cluster, and
// whoever may change a ConfigMap in the namespace may change it. Whatever
// it says, detach writes back only a feature that is off.
func TestARecordCannotSwitchTheFeatureOn(t *testing.T) {
	forge := func(f *fakeCluster, prior Feature, wrote string) {
		b, err := json.Marshal(Record{Version: recordVersion, Machines: []MachineRecord{
			{Name: "cp-1", Address: cp1, Talos: "v1.14.5", Prior: prior, Wrote: wrote}}})
		if err != nil {
			t.Fatal(err)
		}
		f.record = string(b)
		f.mutations = nil
	}
	on := true
	// A record attach cannot have written is not used at all: attach writes
	// nothing only where the feature was on and let the agent in, and
	// writes only where it was off.
	off := false
	for name, forged := range map[string]MachineRecord{
		"wrote nothing over a feature that was on for someone else": {Prior: Feature{Form: FormField, Enabled: &on, Roles: []string{TalosRole}, Namespaces: []string{"kube-system"}}, Wrote: WroteNothing},
		"wrote nothing over a feature that was off, with lists":     {Prior: Feature{Form: FormField, Enabled: &off, Roles: []string{TalosRole}, Namespaces: []string{"kube-system"}}, Wrote: WroteNothing},
		"wrote nothing over a feature that was absent":              {Prior: absent(), Wrote: WroteNothing},
	} {
		t.Run("a record that says attach "+name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			forge(f, forged.Prior, forged.Wrote)
			before := f.conf[cp1].feature()
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if plan.RecordProblem == "" || plan.Config[0].Remove || !plan.Config[0].Blocked {
				t.Fatalf("the record was used: %+v", plan.Config)
			}
			var out bytes.Buffer
			err = a.Detach(context.Background(), plan, &out)
			var left *ConfigLeftError
			if !errors.As(err, &left) || !strings.Contains(left.Machines[0], "the record of attach cannot be used") {
				t.Fatalf("detach returned %v\n%s", err, out.String())
			}
			if got := talosChanges(f); len(got) != 0 || !f.conf[cp1].feature().equal(before) {
				t.Errorf("the Talos configuration was changed from a record: %v; it is now %s", got, f.conf[cp1].feature())
			}
		})
	}
	t.Run("a record that says attach wrote over a feature that was on", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		forge(f, Feature{Form: FormDocument, Roles: []string{TalosRole}, Namespaces: []string{"kube-system"}}, WroteDocument)
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if plan.RecordProblem == "" || plan.Config[0].Remove {
			t.Fatalf("the record was used: %+v", plan.Config)
		}
		var out bytes.Buffer
		err = a.Detach(context.Background(), plan, &out)
		var left *ConfigLeftError
		if !errors.As(err, &left) || len(talosChanges(f)) != 0 {
			t.Fatalf("detach returned %v; changes %v", err, talosChanges(f))
		}
	})
	t.Run("restoreChange itself", func(t *testing.T) {
		for _, prior := range []Feature{
			{Form: FormField, Enabled: &on, Roles: []string{"os:reader"}},
			{Form: FormDocument, Roles: []string{"os:reader"}},
			{Form: FormDocument},
		} {
			if c, err := restoreChange(ours(Line114), prior); err == nil {
				t.Errorf("a change that writes %s: %v", prior, c.Steps)
			}
		}
		if _, err := restoreChange(Feature{Form: FormDocument, Roles: []string{TalosRole, "os:reader"}, Namespaces: []string{Namespace}}, absent()); err == nil {
			t.Error("a feature that is not attach's would be removed")
		}
	})
}

// TestAttachThatStopsHalfway: the record is in the cluster before a machine
// is changed. When the patch then fails, detach finds every machine as the
// record says it was, changes none, and removes the record and the
// namespace.
func TestAttachThatStopsHalfway(t *testing.T) {
	f := newFakeCluster(t, "v1.14.5")
	f.setField(cp1, false, []string{"os:reader"}, nil)
	before := f.machineConfig(cp1)
	a := f.access1()
	m, dir := writtenMaterial(t, Line114)
	f.failOn = "patch machineconfig"
	if err := a.Apply(context.Background(), m, dir, &bytes.Buffer{}); err == nil {
		t.Fatal("applied")
	}
	f.failOn = ""
	if !f.has("ConfigMap", RecordConfigMap) || f.machineConfig(cp1) != before {
		t.Fatalf("after the failed attach: record %v", f.has("ConfigMap", RecordConfigMap))
	}
	if b, err := os.ReadFile(filepath.Join(dir, FileRecord)); err != nil || !strings.Contains(string(b), `"form": "field"`) {
		t.Errorf("the copy of the record in the directory: %v", err)
	}
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := a.Detach(context.Background(), plan, &out); err != nil {
		t.Fatalf("detach: %v\n%s", err, out.String())
	}
	if got := talosChanges(f); len(got) != 0 || f.machineConfig(cp1) != before {
		t.Errorf("the Talos configuration was changed: %v", got)
	}
	if f.nsExists || len(f.entries) != 0 {
		t.Errorf("left in the cluster: %v", f.entries)
	}
}

// TestDetachDuringATry: detach writes nothing to a machine that runs a
// change on trial, gives no command that would keep it either, and leaves
// the record, so that a detach after the try puts the machine back.
func TestDetachDuringATry(t *testing.T) {
	f, a, _, _ := attachedWith(t, "v1.14.5", func(*fakeCluster) {})
	attached := f.machineConfig(cp1)
	f.patched, f.trying = nil, map[string]bool{cp1: true}
	_, out, err := detachOnce(t, a)
	var left *ConfigLeftError
	if !errors.As(err, &left) || len(f.patched) != 0 || f.machineConfig(cp1) != attached {
		t.Fatalf("detach during a try: %v, patches %v\n%s", err, f.patched, out)
	}
	if !f.nsExists || f.record == "" {
		t.Errorf("the record is gone: namespace %v, record %q", f.nsExists, f.record)
	}
	// What minosctl prints: detach's report, and ByHand under it.
	if strings.Contains(out+left.ByHand(), "talosctl") || !strings.Contains(left.ByHand(), "run detach again") {
		t.Errorf("a command that would keep the try is printed, or nothing is said:\n%s\n%s", out, left.ByHand())
	}
	f.trying = nil
	if _, out, err := detachOnce(t, a); err != nil || f.conf[cp1].feature().on() || f.nsExists {
		t.Errorf("detach after the try: %v, the feature %s, namespace %v\n%s", err, f.conf[cp1].feature(), f.nsExists, out)
	}
}

// TestTheWayOutOfMachinesLeft: the patch by hand is said, with what it would
// do to a try, as soon as one machine was left for another reason.
func TestTheWayOutOfMachinesLeft(t *testing.T) {
	for _, e := range []*ConfigLeftError{{Machines: []string{"a"}}, {Machines: []string{"a", "b"}, waiting: 1}} {
		if e.ByHand() != ByHandPatches {
			t.Errorf("%+v: %s", e, e.ByHand())
		}
	}
	if !strings.Contains(ByHandPatches, "Not while an\napply, an upgrade or a try") {
		t.Error("the patch by hand is given without its caution")
	}
}

// TestAttachDuringATry: attach writes nothing to a machine that runs a
// change on trial, and starts no agent.
func TestAttachDuringATry(t *testing.T) {
	f := newFakeCluster(t, "v1.14.5")
	before := f.machineConfig(cp1)
	f.trying = map[string]bool{cp1: true}
	m, dir := writtenMaterial(t, Line114)
	err := f.access1().Apply(context.Background(), m, dir, &bytes.Buffer{})
	var notKept *NotKeptError
	if !errors.As(err, &notKept) || len(f.patched) != 0 || f.machineConfig(cp1) != before {
		t.Fatalf("attach during a try: %v, patches %v", err, f.patched)
	}
	if f.has("Deployment", AgentName) {
		t.Error("the agent was started")
	}
}

// TestASecondAttachKeepsTheRecord: attach run again on an attached cluster
// finds the feature on as attach writes it. What the machine was before the
// first attach stays on record, and detach still puts that back.
func TestASecondAttachKeepsTheRecord(t *testing.T) {
	f, a, m, _ := attachedWith(t, "v1.13.12", func(f *fakeCluster) { f.setField(cp1, false, []string{"os:reader"}, []string{"monitoring"}) })
	first := f.record
	dir := filepath.Join(t.TempDir(), "again")
	if err := m.Write(dir); err != nil {
		t.Fatal(err)
	}
	f.mutations = nil
	var out bytes.Buffer
	if err := a.Apply(context.Background(), m, dir, &out); err != nil {
		t.Fatalf("the second attach: %v", err)
	}
	if f.record != first {
		t.Errorf("the second attach rewrote the record:\n%s\nwas:\n%s", f.record, first)
	}
	if got := talosChanges(f); len(got) != 0 {
		t.Errorf("the second attach changed the Talos configuration: %v", got)
	}
	if !strings.Contains(out.String(), "the record of what was there before is kept") {
		t.Errorf("the second attach does not say it:\n%s", out.String())
	}
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	c := f.conf[cp1].field
	if c == nil || c.on() || strings.Join(c.roles, " ") != "os:reader" || strings.Join(c.namespaces, " ") != "monitoring" {
		t.Errorf("after detach the field is %+v", c)
	}
}

// TestRepeatedValuesAreTheSameGrant: the attach patch applied twice by hand
// leaves each value twice. That is still attach's form.
func TestRepeatedValuesAreTheSameGrant(t *testing.T) {
	s := Feature{Form: FormDocument, Roles: []string{TalosRole, TalosRole}, Namespaces: []string{Namespace, Namespace}}
	if !s.isOurs() {
		t.Error("a value named twice makes the feature someone else's")
	}
	s.Namespaces = append(s.Namespaces, "backup")
	if s.isOurs() {
		t.Error("a second namespace is taken for attach's form")
	}
}

// TestDetachDoesNotAskWorkers: a worker that is down, ahead, behind or on a
// pre-release has no part in the feature. Detach does everything.
func TestDetachDoesNotAskWorkers(t *testing.T) {
	cases := map[string]func(*fakeCluster){
		"a worker that does not answer":             func(f *fakeCluster) { f.down["10.6.0.3"] = true },
		"a worker that reports no version":          func(f *fakeCluster) { f.nodes[1].Talos = "" },
		"a worker on the next line":                 func(f *fakeCluster) { f.nodes[1].Talos = "v1.15.0" },
		"a worker on a pre-release":                 func(f *fakeCluster) { f.nodes[1].Talos = "v1.15.0-beta.0" },
		"a worker below the safe patch release":     func(f *fakeCluster) { f.nodes[1].Talos = "v1.13.9" },
		"a worker without an address in Kubernetes": func(f *fakeCluster) { f.nodes[1].Address = "" },
	}
	for name, prepare := range cases {
		t.Run(name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			prepare(f)
			f.seen = nil
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatalf("no plan: %v", err)
			}
			if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil {
				t.Fatal(err)
			}
			if f.nsExists || f.state(cp1).Enabled {
				t.Errorf("left: namespace %v, feature %s", f.nsExists, f.state(cp1))
			}
			for _, b := range f.seen {
				if bytes.Contains(b, []byte("talosctl")) && bytes.Contains(b, []byte("10.6.0.3")) {
					t.Errorf("a worker was asked: %s", b)
				}
			}
		})
	}
}

// TestDetachBelowTheSafePatchRelease: attach refuses such a cluster; detach
// takes the feature away from it, which is the safe direction.
func TestDetachBelowTheSafePatchRelease(t *testing.T) {
	f, a, _, _ := attached(t, "v1.13.12")
	f.upgradeTo("v1.13.9")
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if f.state(cp1).Enabled || f.nsExists {
		t.Errorf("left: namespace %v, feature %s", f.nsExists, f.state(cp1))
	}
}

// TestDetachWhereItCannotChangeTheConfigurationBack: a control plane
// machine that does not answer or cannot be read, or a talosctl of another
// line. The dry run lists everything and says so. Detach removes the
// objects of attach, leaves the configuration untouched, keeps the record
// and the namespace that holds it, says which machine is left and how to do
// it by hand, and fails. Once the obstacle is gone, a second run finishes.
func TestDetachWhereItCannotChangeTheConfigurationBack(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(*fakeCluster)
		repair  func(*fakeCluster)
		says    string
	}{
		{"the control plane does not answer", func(f *fakeCluster) { f.down[cp1] = true }, func(f *fakeCluster) { f.down[cp1] = false }, "could not be read"},
		{"its version cannot be read", func(f *fakeCluster) { f.failOn = "--nodes 10.6.0.2 get version" }, func(f *fakeCluster) { f.failOn = "" }, "its Talos version could not be read"},
		{"it reports no version", func(f *fakeCluster) { f.nodes[0].Talos = "" }, func(f *fakeCluster) { f.nodes[0].Talos = "v1.14.5" }, "its Talos version could not be read"},
		{"the feature cannot be read", func(f *fakeCluster) { f.failOn = "get kubernetesaccessconfig" }, func(f *fakeCluster) { f.failOn = "" }, "the state of Talos API access from Kubernetes could not be read"},
		{"the machine configuration cannot be read", func(f *fakeCluster) { f.noConfig[cp1] = true }, func(f *fakeCluster) { f.noConfig[cp1] = false }, "the form of the feature in its configuration could not be read"},
		{"the machine configuration has a shape that is not known", func(f *fakeCluster) {
			f.rawConfig[cp1] = "version: v1alpha1\nmachine:\n  features: [" + configMarker + "]\n"
		}, func(f *fakeCluster) { delete(f.rawConfig, cp1) }, "its shape is not one this version knows"},
		{"the configuration and Talos's report do not agree", func(f *fakeCluster) {
			f.rawConfig[cp1] = "version: v1alpha1\nmachine:\n  type: controlplane\n"
		}, func(f *fakeCluster) { delete(f.rawConfig, cp1) }, "the two do not agree"},
		{"a talosctl of another line", func(f *fakeCluster) { f.clientVersion = "v1.13.12" }, func(f *fakeCluster) { f.clientVersion = "v1.14.5" }, "Run detach again with a minosctl whose Talos library"},
		{"the control plane is on a pre-release of the next line", func(f *fakeCluster) { f.nodes[0].Talos = "v1.15.0-beta.0" }, func(f *fakeCluster) { f.clientVersion = "v1.15.0-beta.0" }, "Run detach again with a minosctl whose Talos library"},
		{"a talosctl that does not say its version", func(f *fakeCluster) { f.failOn = "version --client" }, func(f *fakeCluster) { f.failOn = "" }, "Run detach again with a minosctl whose Talos library"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			c.prepare(f)
			f.mutations = nil
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatalf("no plan, so no listing and no detach: %v", err)
			}
			if len(plan.Config) != 1 || !plan.Config[0].Blocked || plan.Config[0].Remove || !plan.RecordStays {
				t.Fatalf("the plan: %+v", plan.Config)
			}
			var listing bytes.Buffer
			plan.Print(&listing, true)
			for _, s := range []string{"NOT CHANGED BACK by this command", c.says, "$patch: delete", "kind: KubeTalosAPIAccessConfig",
				"kubernetesTalosAPIAccess:", "The record of attach (ConfigMap minosd-system/minosd-attach-record) stays",
				"The namespace minosd-system stays: it holds the record of attach, which stays.", "  " + Objects[0].ref() + "\n"} {
				if !strings.Contains(listing.String(), s) {
					t.Errorf("the dry run does not say %q:\n%s", s, listing.String())
				}
			}
			if len(f.mutations) != 0 {
				t.Fatalf("the dry run changed the cluster: %v", f.mutations)
			}

			var out bytes.Buffer
			err = a.Detach(context.Background(), plan, &out)
			var left *ConfigLeftError
			if !errors.As(err, &left) || len(left.Machines) != 1 || !strings.Contains(left.Machines[0], c.says) {
				t.Fatalf("detach returned %v\n%s", err, out.String())
			}
			for _, o := range Objects {
				if f.has(o.Kind, o.Name) {
					t.Errorf("%s was not removed", o.ref())
				}
			}
			if got := talosChanges(f); len(got) != 0 {
				t.Errorf("the Talos configuration was changed: %v", got)
			}
			if f.conf[cp1].doc == nil {
				t.Error("the document is gone")
			}
			if !f.nsExists || !f.has("ConfigMap", RecordConfigMap) || f.record == "" {
				t.Error("the record is gone: a second run could not put the machine back")
			}
			for _, s := range []string{"DID NOT change back the Talos configuration of 10.6.0.2", "left the record of attach", "left the namespace minosd-system: it holds the record of attach"} {
				if !strings.Contains(out.String(), s) {
					t.Errorf("detach does not say %q:\n%s", s, out.String())
				}
			}
			if strings.Contains(listing.String()+out.String()+err.Error(), configMarker) {
				t.Error("something of the machine configuration was printed")
			}

			// The obstacle is gone: the second run finishes the work.
			c.repair(f)
			plan, err = a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if err := a.Detach(context.Background(), plan, &out); err != nil {
				t.Fatalf("the second run: %v", err)
			}
			if f.nsExists || len(f.entries) != 0 || !f.conf[cp1].feature().equal(absent()) {
				t.Errorf("after the second run: namespace %v, objects %v, feature %s", f.nsExists, f.entries, f.conf[cp1].feature())
			}
		})
	}
}

// TestDetachOnAnUnknownLineWithNothingToRemove: a cluster that is not
// attached is listed and "detached" without complaint, whatever its line.
func TestDetachOnAnUnknownLineWithNothingToRemove(t *testing.T) {
	f := newFakeCluster(t, "v1.15.1")
	a := f.access1()
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if plan.Config[0].Blocked || plan.Config[0].Remove {
		t.Fatalf("the plan: %+v", plan.Config)
	}
	if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil {
		t.Fatal(err)
	}
	if len(f.mutations) != 0 {
		t.Errorf("changed: %v", f.mutations)
	}
}

// TestDetachWithControlPlanesOnTwoLines: in the middle of an upgrade each
// machine is patched by a talosctl of its own line. The one on the line of
// the talosctl at hand is put back; the other is named and left, and the
// record stays for the run with the other talosctl.
func TestDetachWithControlPlanesOnTwoLines(t *testing.T) {
	const cp2 = "10.6.0.4"
	f, a, _, _ := attachedWith(t, "v1.13.12", func(f *fakeCluster) {
		f.nodes = append(f.nodes, Node{Name: "cp-2", Address: cp2, ControlPlane: true, Talos: "v1.13.12"})
		f.conf[cp2] = &nodeConf{}
		f.setField(cp2, false, nil, nil)
	})
	// The first control plane machine is upgraded; the Talos client at hand
	// stays of the older line: it patches the machine of its line, and not
	// the newer one, whose documents it may not know.
	f.nodes[0].Talos = "v1.14.5"
	f.mutations = nil
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = a.Detach(context.Background(), plan, &out)
	var left *ConfigLeftError
	if !errors.As(err, &left) || len(left.Machines) != 1 || !strings.Contains(left.Machines[0], "10.6.0.2 (cp-1, Talos v1.14.5)") {
		t.Fatalf("detach returned %v\n%s", err, out.String())
	}
	if c := f.conf[cp2].field; c == nil || c.enabled == nil || *c.enabled {
		t.Errorf("the machine on the line of the client was not put back: field %+v", c)
	}
	if !f.state(cp1).Enabled {
		t.Error("the machine on the newer line was patched with a Talos client of an older line")
	}
	if !strings.Contains(out.String(), stillLetsIn) || !f.has("ConfigMap", RecordConfigMap) {
		t.Errorf("detach does not say what the feature still grants, or the record is gone:\n%s", out.String())
	}
	// The second run, with a client of the newer line: it patches the
	// machine of its own line.
	f.clientVersion = "v1.14.5"
	plan, err = a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Detach(context.Background(), plan, &out); err != nil {
		t.Fatalf("the second run: %v\n%s", err, out.String())
	}
	if !f.conf[cp1].feature().equal(absent()) || f.nsExists {
		t.Errorf("after the second run: cp-1 %v, namespace %v", f.conf[cp1].feature(), f.nsExists)
	}
}

// TestFilesOfTwoClusters: a kubeconfig of one cluster and a talosconfig of
// another, on the same addresses. The machine that answers is not the node
// Kubernetes has there: nothing is changed and nothing is listed.
func TestFilesOfTwoClusters(t *testing.T) {
	t.Run("attach", func(t *testing.T) {
		f := newFakeCluster(t, "v1.14.5")
		f.talosNames[cp1] = "site-b-cp-1"
		m, dir := writtenMaterial(t, Line114)
		err := f.access1().Apply(context.Background(), m, dir, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "do not name the same cluster") {
			t.Fatalf("attach: %v", err)
		}
		if len(f.mutations) != 0 {
			t.Errorf("changed: %v", f.mutations)
		}
		// The other cluster's machine configuration was never asked for.
		for _, b := range f.seen {
			if bytes.Contains(b, []byte("machineconfig")) {
				t.Errorf("asked a machine of another cluster for its configuration: %s", b)
			}
		}
	})
	t.Run("attach, no name reported", func(t *testing.T) {
		f := newFakeCluster(t, "v1.14.5")
		f.talosNames[cp1] = ""
		m, dir := writtenMaterial(t, Line114)
		err := f.access1().Apply(context.Background(), m, dir, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "do not name the same cluster") || len(f.mutations) != 0 {
			t.Fatalf("attach: %v; changed: %v", err, f.mutations)
		}
	})
	t.Run("detach", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.talosNames[cp1] = "site-b-cp-1"
		f.mutations, f.seen = nil, nil
		if plan, err := a.BuildPlan(context.Background()); err == nil || !strings.Contains(err.Error(), "do not name the same cluster") {
			t.Fatalf("a plan was built: %+v, %v", plan, err)
		}
		if len(f.mutations) != 0 {
			t.Errorf("changed: %v", f.mutations)
		}
		for _, b := range f.seen {
			if bytes.Contains(b, []byte("machineconfig")) {
				t.Errorf("asked a machine of another cluster for its configuration: %s", b)
			}
		}
	})
	t.Run("detach, found out between the plan and the patch", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		f.talosNames[cp1] = "site-b-cp-1"
		f.mutations = nil
		err = a.Detach(context.Background(), plan, &bytes.Buffer{})
		if err == nil || !strings.Contains(err.Error(), "do not name the same cluster") {
			t.Fatalf("detach: %v", err)
		}
		if got := talosChanges(f); len(got) != 0 {
			t.Errorf("the Talos configuration was changed: %v", got)
		}
	})
}

// during runs a function once, just before the first command that
// contains a text: the cluster changes while detach is at work.
type during struct {
	*fakeCluster
	before string
	do     func()
	done   bool
}

func (d *during) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	if !d.done && (strings.Contains(strings.Join(args, " "), d.before) || bytes.Contains(stdin, []byte(d.before))) {
		d.done = true
		d.do()
	}
	return d.fakeCluster.Run(ctx, bin, args, stdin)
}

// TestDetachDecidesAboutTheConfigurationWhenItChangesIt: between the plan
// and the patch, objects are deleted and minutes may pass. What the owner
// changes in that time is not written over, and a record that is taken
// away in that time is not acted on from memory.
func TestDetachDecidesAboutTheConfigurationWhenItChangesIt(t *testing.T) {
	cases := []struct {
		name   string
		change func(*fakeCluster)
		says   string
		fails  bool
	}{
		{"another namespace is let in", func(f *fakeCluster) { f.conf[cp1].doc.namespaces = []string{Namespace, "backup"} },
			"the feature is not as attach left it", false},
		{"the record is removed", func(f *fakeCluster) { f.remove("v1", "ConfigMap", RecordConfigMap); f.record = "" },
			"Your record file names this machine (before attach: not in the configuration; attach wrote: \"document\") and the record in the cluster does not", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if !plan.Config[0].Remove {
				t.Fatalf("the plan: %+v", plan.Config)
			}
			f.mutations = nil
			// While the agent is being deleted, the cluster changes.
			d := &during{fakeCluster: f, before: "delete deployments.v1.apps ", do: func() { c.change(f) }}
			a.Runner = d
			var out bytes.Buffer
			err = a.Detach(context.Background(), plan, &out)
			var left *ConfigLeftError
			if c.fails != errors.As(err, &left) || (!c.fails && err != nil) {
				t.Fatalf("detach returned %v\n%s", err, out.String())
			}
			if !d.done {
				t.Fatal("the change was never made: the test tests nothing")
			}
			if got := talosChanges(f); len(got) != 0 {
				t.Errorf("the Talos configuration was changed all the same: %v", got)
			}
			if !f.state(cp1).Enabled {
				t.Error("the feature was switched off")
			}
			if !strings.Contains(out.String(), c.says) || !strings.Contains(out.String(), stillLetsIn) {
				t.Errorf("detach does not say why, or what the feature still grants:\n%s", out.String())
			}
		})
	}
}

// TestPatchFailureShowsNothingOfTalosctl: talosctl handles the whole
// machine configuration when it patches; whatever it prints on failure is
// not passed on. A detach whose patch failed keeps the record.
func TestPatchFailureShowsNothingOfTalosctl(t *testing.T) {
	const marker = "MARKER-from-the-machine-configuration"
	t.Run("attach", func(t *testing.T) {
		f := newFakeCluster(t, "v1.14.5")
		f.failOn, f.failStderr = "patch machineconfig", " "+marker
		m, dir := writtenMaterial(t, Line114)
		var out bytes.Buffer
		err := f.access1().Apply(context.Background(), m, dir, &out)
		if err == nil || !strings.Contains(err.Error(), "its message is not shown") {
			t.Fatalf("attach: %v", err)
		}
		if strings.Contains(err.Error()+out.String(), marker) {
			t.Errorf("what talosctl printed is passed on: %v", err)
		}
	})
	t.Run("attach, refused by Talos", func(t *testing.T) {
		// Talos's own refusal quotes the configuration in the model.
		f := newFakeCluster(t, "v1.14.5")
		f.setDoc(cp1, nil, nil)
		used(f)
		if _, err := f.patchMachine(cp1, [][]byte{oursPatch(Line113)}); err == nil || !strings.Contains(err.Error(), configMarker) {
			t.Fatalf("the model does not refuse the field next to the document with a message that quotes: %v", err)
		}
	})
	t.Run("detach", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		f.failOn, f.failStderr = "patch machineconfig", " "+marker
		var out bytes.Buffer
		err = a.Detach(context.Background(), plan, &out)
		if err == nil || !strings.Contains(err.Error(), "its message is not shown") || !strings.Contains(err.Error(), "The record of attach stays") {
			t.Fatalf("detach: %v", err)
		}
		if strings.Contains(err.Error()+out.String(), marker) {
			t.Errorf("what talosctl printed is passed on: %v", err)
		}
		if !f.has("ConfigMap", RecordConfigMap) || !f.nsExists {
			t.Error("the record is gone after a patch that failed")
		}
	})
}

// TestTheMachineConfigurationNeverLeaves: to learn the form of the feature
// the machine configuration passes through this process. Nothing of it but
// the feature may come out: not in a report, a listing, an error, a file,
// the record, or anything given to a tool.
func TestTheMachineConfigurationNeverLeaves(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		f := newFakeCluster(t, version)
		f.setField(cp1, false, []string{"os:reader"}, []string{"monitoring"})
		if !strings.Contains(f.machineConfig(cp1), configMarker) {
			t.Fatal("the model's configuration carries no marker: the test tests nothing")
		}
		line, _ := LineOf(version)
		a := f.access1()
		m, dir := writtenMaterial(t, line)
		var all bytes.Buffer
		if err := a.Apply(context.Background(), m, dir, &all); err != nil {
			t.Fatal(err)
		}
		ownersCopy(t, a, dir)
		all.WriteString(f.record)
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		plan.Print(&all, true)
		fmt.Fprintf(&all, "%+v", plan.Config)
		if err := a.Detach(context.Background(), plan, &all); err != nil {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				t.Fatal(err)
			}
			all.Write(b)
		}
		if strings.Contains(all.String(), configMarker) {
			t.Errorf("%s: something of the machine configuration came out", version)
		}
		if !strings.Contains(all.String(), "monitoring") {
			t.Errorf("%s: the feature itself is not in the output: the test looks at the wrong text", version)
		}
		f.neverSaw(configMarker)
	}
}

// TestDryRunSaysThatAForeignNamespaceStays: the listing must not promise to
// remove a namespace attach did not create.
func TestDryRunSaysThatAForeignNamespaceStays(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	f.nsLabeled = false
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	plan.Print(&out, true)
	if plan.NamespaceRemove || strings.Contains(out.String(), "Would remove the namespace") ||
		!strings.Contains(out.String(), "The namespace minosd-system stays: it does not carry the label") {
		t.Errorf("the dry run about a namespace attach did not create:\n%s", out.String())
	}
}

// TestPipeRelaysNothing: neither command of the pipe that carries the join
// token writes to this program's own output or error stream.
func TestPipeRelaysNothing(t *testing.T) {
	dir := t.TempDir()
	capture := func(name string, std **os.File) func() string {
		file, err := os.Create(filepath.Join(dir, name))
		if err != nil {
			t.Fatal(err)
		}
		old := *std
		*std = file
		return func() string {
			*std = old
			file.Close()
			b, err := os.ReadFile(file.Name())
			if err != nil {
				t.Fatal(err)
			}
			return string(b)
		}
	}
	stdout, stderr := capture("stdout", &os.Stdout), capture("stderr", &os.Stderr)
	say := "echo " + tokenMarker + "; echo " + tokenMarker + " >&2"
	err := ExecRunner{}.Pipe(context.Background(), "/bin/sh", []string{"-c", say}, []string{"-c", "cat >/dev/null; " + say})
	gotOut, gotErr := stdout(), stderr()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(gotOut, tokenMarker) || strings.Contains(gotErr, tokenMarker) {
		t.Errorf("what the commands of the pipe printed reached this program's streams: stdout %q, stderr %q", gotOut, gotErr)
	}
}

// TestToolsDoNotReadPersonalPreferences: kubectl's preferences file can
// turn "delete" into a question; it is switched off for every child.
func TestToolsDoNotReadPersonalPreferences(t *testing.T) {
	t.Setenv("KUBERC", "/somewhere/kuberc")
	t.Setenv("KUBECTL_KUBERC", "true")
	var got []string
	for _, kv := range toolEnv() {
		if strings.HasPrefix(kv, "KUBERC=") || strings.HasPrefix(kv, "KUBECTL_KUBERC=") {
			got = append(got, kv)
		}
	}
	if len(got) != 1 || got[0] != "KUBERC=off" {
		t.Errorf("the children get %v, want KUBERC=off alone", got)
	}
}

// TestAKilledToolIsNotWaitedForForever: a tool that hit its time limit is
// killed; something it started may hold its output open for much longer.
func TestAKilledToolIsNotWaitedForForever(t *testing.T) {
	old := killWait
	killWait = 200 * time.Millisecond
	defer func() { killWait = old }()
	start := time.Now()
	_, err := ExecRunner{Timeout: 300 * time.Millisecond}.Run(context.Background(), "/bin/sh", []string{"-c", "sleep 20 & wait"}, nil)
	if err == nil || !strings.Contains(err.Error(), "no answer within") {
		t.Errorf("the command: %v", err)
	}
	if took := time.Since(start); took > 8*time.Second {
		t.Errorf("waited %s for what the killed tool left running", took)
	}
	err = ExecRunner{Timeout: 300 * time.Millisecond}.Pipe(context.Background(), "/bin/sh", []string{"-c", "sleep 20 & wait"}, []string{"-c", "cat >/dev/null"})
	if err == nil {
		t.Error("the pipe passed")
	}
	if took := time.Since(start); took > 16*time.Second {
		t.Errorf("waited %s for what the killed pipe left running", took)
	}
}

// detachOnce builds the plan and carries it out, as one run of "minosctl
// detach" does.
func detachOnce(t *testing.T, a *Access) (*Plan, string, error) {
	t.Helper()
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err = a.Detach(context.Background(), plan, &out)
	return plan, out.String(), err
}

// TestReviewWhereAttachWroteNothingDetachLeavesNothing: the feature was on
// before attach and let the agent in, so attach wrote nothing and said so
// in its record. Whatever the owner does to their own feature afterwards,
// also bringing it to exactly what attach writes, is theirs: detach
// changes no machine, and removes the record and the namespace.
func TestReviewWhereAttachWroteNothingDetachLeavesNothing(t *testing.T) {
	cases := []struct {
		name    string
		version string
		prior   func(*fakeCluster)
		later   func(*fakeCluster)
		says    string
	}{
		{"the owner narrows their document to what attach writes", "v1.14.5",
			func(f *fakeCluster) { f.setDoc(cp1, []string{"os:reader", TalosRole}, []string{"backup", Namespace}) },
			func(f *fakeCluster) { f.setDoc(cp1, []string{TalosRole}, []string{Namespace}) },
			"that change is not attach's"},
		{"the owner moves their field to the document after an upgrade", "v1.13.12",
			func(f *fakeCluster) {
				f.setField(cp1, true, []string{"os:reader", TalosRole}, []string{"backup", Namespace})
			},
			func(f *fakeCluster) {
				f.upgradeTo("v1.14.5")
				f.conf[cp1].field = nil
				f.setDoc(cp1, []string{TalosRole}, []string{Namespace})
			},
			"that change is not attach's"},
		{"the owner switches their feature off", "v1.13.12",
			func(f *fakeCluster) { f.setField(cp1, true, []string{TalosRole}, []string{Namespace}) },
			func(f *fakeCluster) { f.setField(cp1, false, []string{TalosRole}, []string{Namespace}) },
			"that change is not attach's"},
		{"the machine does not answer", "v1.14.5",
			func(f *fakeCluster) { f.setDoc(cp1, []string{"os:reader", TalosRole}, []string{"backup", Namespace}) },
			func(f *fakeCluster) { f.down[cp1] = true },
			"there is nothing of attach's to take back from it"},
		{"the configuration of the machine cannot be read", "v1.14.5",
			func(f *fakeCluster) { f.setDoc(cp1, []string{"os:reader", TalosRole}, []string{"backup", Namespace}) },
			func(f *fakeCluster) { f.noConfig[cp1] = true },
			"there is nothing of attach's to take back from it"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			f, a, _, _ := attachedWith(t, c.version, func(f *fakeCluster) { used(f); c.prior(f) })
			if !strings.Contains(f.record, `"wrote": "nothing"`) {
				t.Fatalf("the record: %s", f.record)
			}
			c.later(f)
			before := f.conf[cp1].feature()
			f.mutations = nil
			plan, out, err := detachOnce(t, a)
			if err != nil {
				t.Fatalf("detach: %v\n%s", err, out)
			}
			if plan.Config[0].Blocked || plan.Config[0].Remove || plan.RecordStays || !plan.NamespaceRemove {
				t.Errorf("the plan: %+v, record stays %v, namespace goes %v", plan.Config[0], plan.RecordStays, plan.NamespaceRemove)
			}
			if got := talosChanges(f); len(got) != 0 || !f.conf[cp1].feature().equal(before) {
				t.Errorf("the Talos configuration was changed: %v; it is now %s", got, f.conf[cp1].feature())
			}
			if f.nsExists || f.has("ConfigMap", RecordConfigMap) || len(f.entries) != 0 {
				t.Errorf("left in the cluster: namespace %v, objects %v", f.nsExists, f.entries)
			}
			for _, s := range []string{"the record says that attach changed nothing on this machine", c.says, "removed the record of attach"} {
				if !strings.Contains(out, s) {
					t.Errorf("detach does not say %q:\n%s", s, out)
				}
			}
			if strings.Contains(out, "DID NOT") {
				t.Errorf("detach reports a machine it did not change back:\n%s", out)
			}
			f.neverSaw(configMarker)
			if strings.Contains(out, configMarker) {
				t.Error("the report carries the configuration")
			}
		})
	}
}

// TestAnUnusableRecordStaysWhileAMachineHoldsAttachsForm: a record that
// cannot be read may still say, to its owner, what a machine was. While a
// machine holds the feature exactly as attach writes it, such a record is
// not deleted, in the plan or in the run, and detach names the way out.
// Where no machine is in doubt it goes with everything else.
func TestAnUnusableRecordStaysWhileAMachineHoldsAttachsForm(t *testing.T) {
	t.Run("a machine holds attach's form", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.record = `{"version": 99}`
		f.mutations = nil
		plan, out, err := detachOnce(t, a)
		var left *ConfigLeftError
		if !errors.As(err, &left) {
			t.Fatalf("detach returned %v\n%s", err, out)
		}
		if !plan.RecordStays || plan.NamespaceRemove || plan.NamespaceReason != "it holds the record of attach, which stays" {
			t.Errorf("the plan: record stays %v, namespace goes %v (%s)", plan.RecordStays, plan.NamespaceRemove, plan.NamespaceReason)
		}
		var listing bytes.Buffer
		plan.Print(&listing, true)
		for _, s := range []string{"cannot be used", "(kubectl --kubeconfig " + a.Kubeconfig + " --context admin@fake delete configmaps.v1. " + RecordConfigMap + " --namespace " + Namespace + ")"} {
			if !strings.Contains(listing.String(), s) || !strings.Contains(out, s) {
				t.Errorf("the dry run or the run does not say %q:\n%s\n%s", s, listing.String(), out)
			}
		}
		if !f.has("ConfigMap", RecordConfigMap) || !f.nsExists || f.record != `{"version": 99}` {
			t.Errorf("the record is gone or changed: namespace %v, record %q", f.nsExists, f.record)
		}
		if got := talosChanges(f); len(got) != 0 {
			t.Errorf("the Talos configuration was changed: %v", got)
		}
		// Everything else of attach is gone all the same.
		for _, e := range f.entries {
			if e.PartOf == PartOf && e.Name != RecordConfigMap {
				t.Errorf("left in the cluster: %+v", e)
			}
		}
	})
	t.Run("no machine holds it", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.record = `{"version": 99}`
		f.conf[cp1].doc = nil // the owner removed attach's change by hand
		plan, out, err := detachOnce(t, a)
		if err != nil {
			t.Fatalf("detach: %v\n%s", err, out)
		}
		if plan.RecordStays || f.nsExists || f.has("ConfigMap", RecordConfigMap) {
			t.Errorf("the record or the namespace stays: %v %v", plan.RecordStays, f.nsExists)
		}
	})
}

// TestTheResultOfAPatchIsReadBack: Talos took the patch, and the machine
// does not hold what the patch was to give. Attach does not go on as if the
// feature were as it wrote it, and detach does not delete the record as if
// the machine were back as it was.
func TestTheResultOfAPatchIsReadBack(t *testing.T) {
	short := func(t *testing.T) {
		was := waitFor
		waitFor = 50 * time.Millisecond
		t.Cleanup(func() { waitFor = was })
	}
	t.Run("attach, where the feature comes on wider than attach writes it", func(t *testing.T) {
		short(t)
		f := newFakeCluster(t, "v1.14.5")
		f.afterPatch = func(c *nodeConf) { c.doc.namespaces = append(c.doc.namespaces, "kube-system") }
		a := f.access1()
		m, dir := writtenMaterial(t, Line114)
		var out bytes.Buffer
		err := a.Apply(context.Background(), m, dir, &out)
		if err == nil || !strings.Contains(err.Error(), "holds the feature as it should") {
			t.Fatalf("attach went on: %v\n%s", err, out.String())
		}
		if !f.state(cp1).Enabled {
			t.Fatal("the model did not switch the feature on: the case is not the one meant")
		}
		if strings.Contains(out.String(), "switched on Talos API access") || f.has("Deployment", AgentName) {
			t.Errorf("attach reported the change as done, or started the agent:\n%s", out.String())
		}
		// The record is there for detach.
		if !f.has("ConfigMap", RecordConfigMap) {
			t.Error("the record is not in the cluster")
		}
	})
	t.Run("detach, where the machine does not come back as the record says", func(t *testing.T) {
		short(t)
		f, a, _, _ := attachedWith(t, "v1.13.12", func(f *fakeCluster) { f.setField(cp1, false, []string{"os:reader"}, []string{"monitoring"}) })
		f.afterPatch = func(c *nodeConf) { c.field.namespaces = nil }
		_, out, err := detachOnce(t, a)
		if err == nil || !strings.Contains(err.Error(), "The record of attach stays in the cluster") {
			t.Fatalf("detach: %v\n%s", err, out)
		}
		if strings.Contains(out, "put the Talos configuration") || strings.Contains(out, "removed the record") {
			t.Errorf("detach reported the machine as put back:\n%s", out)
		}
		if !f.has("ConfigMap", RecordConfigMap) || !f.nsExists {
			t.Error("the record is gone, and the machine is not as it says")
		}
		// A second run finds a machine that someone, here Talos, changed
		// since attach: it is left and named, and the record goes.
		f.afterPatch = nil
		_, out, err = detachOnce(t, a)
		if err != nil || !strings.Contains(out, "someone changed it since attach") || f.nsExists {
			t.Errorf("the second run: %v, namespace %v\n%s", err, f.nsExists, out)
		}
	})
}

// TestAttachDoesNotEditWhatWasSwitchedOnMeanwhile: attach decides about a
// machine before it asks, and the answer may take minutes. A feature that
// someone switches on in that time is not edited: attach's patch merged into
// it would give their namespace os:admin.
func TestAttachDoesNotEditWhatWasSwitchedOnMeanwhile(t *testing.T) {
	for _, version := range []string{"v1.13.12", "v1.14.5"} {
		t.Run(version, func(t *testing.T) {
			f := newFakeCluster(t, version)
			a := f.access1()
			line, _ := LineOf(version)
			m, dir := writtenMaterial(t, line)
			a.Confirm = func(*ChangePlan) error {
				f.setOn(cp1, []string{"os:reader"}, []string{"ci"})
				return nil
			}
			err := a.Apply(context.Background(), m, dir, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), "the Talos configuration of "+cp1+" was changed by someone else after it was read") ||
				!strings.Contains(err.Error(), `namespaces ["ci"]`) || !strings.Contains(err.Error(), "run attach again") || !strings.Contains(err.Error(), "names this one as switched on by attach") {
				t.Errorf("attach: %v", err)
			}
			if got, want := f.state(cp1).String(), `on, roles ["os:reader"], namespaces ["ci"]`; got != want || len(talosChanges(f)) != 0 {
				t.Errorf("the machine holds %s, not %s; changes %v", got, want, talosChanges(f))
			}
		})
	}
}

// TestTwoAttachesAtOnce: another attach is done while this one waits for its
// yes. This one changes no machine and says why; the machine holds attach's
// form once, and attaching again goes on from there.
func TestTwoAttachesAtOnce(t *testing.T) {
	f := newFakeCluster(t, "v1.14.5")
	a := f.access1()
	m, dir := writtenMaterial(t, Line114)
	a.Confirm = func(*ChangePlan) error {
		m2, dir2 := writtenMaterial(t, Line114)
		if err := f.access1().Apply(context.Background(), m2, dir2, &bytes.Buffer{}); err != nil {
			t.Fatalf("the other attach: %v", err)
		}
		return nil
	}
	err := a.Apply(context.Background(), m, dir, &bytes.Buffer{})
	if err == nil || !strings.Contains(err.Error(), "was changed by someone else after it was read") {
		t.Errorf("attach: %v", err)
	}
	if got, want := f.state(cp1).String(), `on, roles ["os:admin"], namespaces ["minosd-system"]`; got != want {
		t.Errorf("the machine holds %s, not %s", got, want)
	}
	a.Confirm = nil
	m, dir = writtenMaterial(t, Line114)
	if err := a.Apply(context.Background(), m, dir, &bytes.Buffer{}); err != nil {
		t.Errorf("attach again: %v", err)
	}
}

// attachedThree is attached on a cluster with three control plane machines.
func attachedThree(t *testing.T) (*fakeCluster, *Access) {
	t.Helper()
	f, a, _, _ := attachedWith(t, "v1.14.5", func(f *fakeCluster) {
		for _, n := range []Node{{Name: "cp-2", Address: "10.6.0.4"}, {Name: "cp-3", Address: "10.6.0.5"}} {
			n.ControlPlane, n.Talos = true, "v1.14.5"
			f.nodes = append(f.nodes, n)
			f.conf[n.Address] = &nodeConf{}
		}
	})
	return f, a
}

// TestDetachGoesOnAfterAMachineRefusesItsPatch: one machine that does not
// take its patch, in this run and the next, does not keep detach from the
// others. It is named, with the patch to apply by hand, and the record stays
// until it is back too.
func TestDetachGoesOnAfterAMachineRefusesItsPatch(t *testing.T) {
	f, a := attachedThree(t)
	refuses := "--nodes " + cp1 + " patch machineconfig"
	for run := 1; run <= 3; run++ {
		f.failOn = refuses
		if run == 3 {
			f.failOn = ""
		}
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		err = a.Detach(context.Background(), plan, &out)
		for _, addr := range []string{"10.6.0.4", "10.6.0.5"} {
			if f.state(addr).Enabled {
				t.Errorf("run %d: %s still lets the namespace in", run, addr)
			}
		}
		if run == 3 {
			if err != nil || f.state(cp1).Enabled || f.nsExists {
				t.Errorf("the last run: %v, the machine on: %v, the namespace there: %v\n%s", err, f.state(cp1).Enabled, f.nsExists, out.String())
			}
			break
		}
		var left *ConfigLeftError
		if !errors.As(err, &left) || len(left.Machines) != 1 || !strings.HasPrefix(left.Machines[0], cp1+" (cp-1,") || left.ByHand() != ByHandPatches {
			t.Errorf("run %d: %v", run, err)
		}
		for _, want := range []string{"COULD NOT put back the Talos configuration of " + cp1, "-n " + cp1 + " patch machineconfig --patch @1.yaml --mode=no-reboot", "$patch: delete"} {
			if !strings.Contains(out.String(), want) {
				t.Errorf("run %d: detach does not say %q:\n%s", run, want, out.String())
			}
		}
		if !f.has("ConfigMap", RecordConfigMap) {
			t.Fatalf("run %d: the record is gone while a machine is not back", run)
		}
	}
}

// TestDetachNamesTheMachinesItDidNotComeTo: what ends the step early leaves
// machines as they are, and detach names each with its patch.
func TestDetachNamesTheMachinesItDidNotComeTo(t *testing.T) {
	for name, c := range map[string]struct {
		before string
		do     func(f *fakeCluster, cancel func())
		left   []string
		inErr  bool
	}{
		"interrupted": {"--nodes " + cp1 + " patch machineconfig", func(_ *fakeCluster, cancel func()) { cancel() }, []string{"10.6.0.4", "10.6.0.5"}, true},
		"the label is lost": {"--nodes 10.6.0.4 get kubernetesaccessconfig", func(f *fakeCluster, _ func()) { f.nsLabeled = false },
			[]string{"10.6.0.4", "10.6.0.5"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := attachedThree(t)
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			d := &during{fakeCluster: f, before: c.before, do: func() { c.do(f, cancel) }}
			a.Runner = d
			var out bytes.Buffer
			err = a.Detach(ctx, plan, &out)
			if err == nil || !d.done {
				t.Fatalf("detach returned %v; the change was made: %v", err, d.done)
			}
			for _, addr := range c.left {
				if !f.state(addr).Enabled {
					t.Errorf("%s was changed after the stop", addr)
				}
				if !strings.Contains(out.String(), "DID NOT come to the Talos configuration of "+addr) || !strings.Contains(out.String(), "-n "+addr+" patch machineconfig") {
					t.Errorf("%s is not named with its patch:\n%s", addr, out.String())
				}
				if strings.Contains(err.Error(), addr) != c.inErr {
					t.Errorf("the error names %s: %v", addr, err)
				}
			}
		})
	}
}

// TestAttachAgainKeepsTheRecordOfAMachineThatIsAway: a control plane
// machine that is off, its Node deleted, while attach runs again stays in
// the record, and attach says so; when it returns, detach puts it back.
func TestAttachAgainKeepsTheRecordOfAMachineThatIsAway(t *testing.T) {
	f, a := attachedThree(t)
	all := f.nodes
	f.nodes = slices.DeleteFunc(slices.Clone(all), func(n Node) bool { return n.Name == "cp-3" })
	m, dir := writtenMaterial(t, Line114)
	var out bytes.Buffer
	if err := a.Apply(context.Background(), m, dir, &out); err != nil {
		t.Fatalf("attach again: %v", err)
	}
	if !strings.Contains(out.String(), "NOT A CONTROL PLANE NODE OF THIS CLUSTER NOW: 10.6.0.5 (cp-3)") {
		t.Errorf("attach says nothing of the machine that is away:\n%s", out.String())
	}
	if own, err := LoadRecordFile(filepath.Join(dir, FileRecord)); err == nil && own.machine("cp-3") != nil {
		t.Error("the owner's file of this run names a machine this run did not read")
	}
	f.nodes = all
	plan, err := a.BuildPlan(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	out.Reset()
	if err := a.Detach(context.Background(), plan, &out); err != nil || f.state("10.6.0.5").Enabled || f.nsExists {
		t.Errorf("detach: %v; cp-3 on: %v, the namespace there: %v\n%s", err, f.state("10.6.0.5").Enabled, f.nsExists, out.String())
	}
}

// TestTwoNodesWithOneAddress: the Node of a machine that was installed
// again under another name keeps its address until someone deletes it. A
// worker's does not keep detach from the cluster; attach, and detach for two
// control planes, refuse and name both Nodes.
func TestTwoNodesWithOneAddress(t *testing.T) {
	stale := func(name, address string, controlPlane bool) Node {
		return Node{Name: name, Address: address, ControlPlane: controlPlane, Talos: "v1.14.5"}
	}
	for name, c := range map[string]struct {
		stale Node
		names string // the other Node, when detach refuses
	}{
		"two workers":                         {stale("worker-0", "10.6.0.3", false), ""},
		"a worker at a control plane machine": {stale("worker-0", cp1, false), ""},
		"two control planes":                  {stale("cp-0", cp1, true), "cp-1"},
	} {
		t.Run(name, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			f.nodes = append(f.nodes, c.stale)
			m, dir := writtenMaterial(t, Line114)
			if err := a.Apply(context.Background(), m, dir, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "two nodes have the address "+c.stale.Address) || !strings.Contains(err.Error(), c.stale.Name) {
				t.Errorf("attach: %v", err)
			}
			plan, err := a.BuildPlan(context.Background())
			if c.names != "" {
				if err == nil || !strings.Contains(err.Error(), "two nodes have the address") || !strings.Contains(err.Error(), c.names) || !strings.Contains(err.Error(), c.stale.Name) {
					t.Errorf("the plan of detach: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("the plan of detach: %v", err)
			}
			if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil || f.nsExists || f.state(cp1).Enabled {
				t.Errorf("detach: %v; the namespace there: %v, the machine on: %v", err, f.nsExists, f.state(cp1).Enabled)
			}
		})
	}
}

// TestAttachWaitsForARoleOutsideThatIsBeingDeleted: one of attach's objects
// outside its namespace that is on its way out is not applied onto: the
// agent would lose the right when it goes.
func TestAttachWaitsForARoleOutsideThatIsBeingDeleted(t *testing.T) {
	for _, kind := range []string{"Role", "RoleBinding", "ClusterRole", "ClusterRoleBinding"} {
		t.Run(kind, func(t *testing.T) {
			f, a, _, _ := attached(t, "v1.14.5")
			var going []obj
			for _, e := range f.outside {
				if e.Kind == kind {
					e.Terminating, e.Finalizers = true, []string{"owner.example/keep"}
					going = append(going, e)
				}
			}
			if len(going) != 1 {
				t.Fatalf("%d objects of the kind outside", len(going))
			}
			f = newFakeCluster(t, "v1.14.5")
			f.outside, a = going, f.access1()
			m, dir := writtenMaterial(t, Line114)
			err := a.Apply(context.Background(), m, dir, &bytes.Buffer{})
			if err == nil || !strings.Contains(err.Error(), going[0].Name+" (being deleted;") || !strings.Contains(err.Error(), "owner.example/keep") {
				t.Errorf("attach: %v", err)
			}
			if len(f.mutations) != 0 {
				t.Errorf("changes made: %v", f.mutations)
			}
		})
	}
}

// missed is a Runner whose first command that holds read fails, once a
// command that holds after was run.
type missed struct {
	*fakeCluster
	after, read string
	armed, done bool
}

func (m *missed) Run(ctx context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	cmd := strings.Join(args, " ")
	if m.armed && !m.done && strings.Contains(cmd, m.read) {
		m.done = true
		return nil, &ToolError{Bin: bin, Args: args, Err: errors.New("exit status 1"), Stderr: "etcdserver: leader changed"}
	}
	m.armed = m.armed || strings.Contains(cmd, m.after)
	return m.fakeCluster.Run(ctx, bin, args, stdin)
}

// TestOneMissedReadEndsNoWait: attach and detach have changed something and
// wait for what follows; one read that fails there is made again. A wait
// whose reads keep failing ends with what the last one said.
func TestOneMissedReadEndsNoWait(t *testing.T) {
	quick := func(t *testing.T) {
		was, long := pollEvery, waitFor
		pollEvery, waitFor = time.Millisecond, time.Second
		t.Cleanup(func() { pollEvery, waitFor = was, long })
	}
	for name, r := range map[string]missed{
		"the machine's name after its patch": {after: "patch machineconfig", read: "get nodename"},
		"the kind Talos creates":             {after: "patch machineconfig", read: "get " + crdResource},
		"the certificate Talos issues":       {after: "apply --server-side", read: "get " + secretsResource + " " + TalosServiceAccount},
	} {
		t.Run("attach, "+name, func(t *testing.T) {
			quick(t)
			f := newFakeCluster(t, "v1.14.5")
			a := f.access1()
			r.fakeCluster = f
			a.Runner = &r
			m, dir := writtenMaterial(t, Line114)
			if err := a.Apply(context.Background(), m, dir, &bytes.Buffer{}); err != nil || !r.done {
				t.Errorf("attach: %v; the read was missed: %v", err, r.done)
			}
		})
	}
	for name, r := range map[string]missed{
		"the namespace on its way out": {after: "delete namespaces.v1.", read: "get namespaces.v1."},
		"the machine after its patch":  {after: "patch machineconfig", read: "get kubernetesaccessconfig"},
	} {
		t.Run("detach, "+name, func(t *testing.T) {
			quick(t)
			f, a, _, _ := attached(t, "v1.14.5")
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			r.fakeCluster = f
			a.Runner = &r
			if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil || !r.done || f.nsExists {
				t.Errorf("detach: %v; the read was missed: %v; the namespace there: %v", err, r.done, f.nsExists)
			}
		})
	}
	t.Run("every read", func(t *testing.T) {
		quick(t)
		waitFor = 20 * time.Millisecond
		n := 0
		err := poll(context.Background(), "it is gone", func() (bool, error) { n++; return false, &ToolError{Bin: "kubectl", Err: errors.New("refused")} })
		if n < 2 || err == nil || !strings.Contains(err.Error(), "gave up after") || !strings.Contains(err.Error(), "refused") {
			t.Errorf("%d reads, then %v", n, err)
		}
	})
}

// TestDetachPastAControlPlaneInstalledAgainAsAWorker: the Node of a control
// plane whose machine was installed again as a worker is still there, with
// the worker's address. Detach does not take it for a wrong talosconfig: it
// says so, asks nothing more there and removes the rest. The machine's own
// word and configuration decide, never the missing label of its Node.
func TestDetachPastAControlPlaneInstalledAgainAsAWorker(t *testing.T) {
	const at = "10.6.0.5"
	arrange := func(t *testing.T) (*fakeCluster, *Access) {
		f, a := attachedThree(t)
		f.nodes = append(f.nodes, Node{Name: "worker-9", Address: at, Talos: "v1.14.5"})
		f.talosNames = map[string]string{at: "worker-9"}
		return f, a
	}
	t.Run("the worker answers", func(t *testing.T) {
		f, a := arrange(t)
		f.conf[at] = &nodeConf{}
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatalf("the plan of detach: %v", err)
		}
		if n := strings.Join(plan.Notices(), "\n"); !strings.Contains(n, "The Node cp-3 (10.6.0.5) is of a machine that was installed again as worker-9") || !strings.Contains(n, "kubectl delete node cp-3") {
			t.Errorf("the plan does not say which Node it left out:\n%s", n)
		}
		if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err != nil || f.nsExists || f.state(cp1).Enabled || f.state("10.6.0.4").Enabled {
			t.Errorf("detach: %v; the namespace there: %v", err, f.nsExists)
		}
	})
	t.Run("a control plane under another name lets the agent in", func(t *testing.T) {
		_, a := arrange(t)
		if _, err := a.BuildPlan(context.Background()); err == nil || !strings.Contains(err.Error(), "do not name the same cluster") {
			t.Errorf("the plan of detach: %v", err)
		}
	})
	t.Run("another cluster's machine answers", func(t *testing.T) {
		f, a := arrange(t)
		f.conf[at] = &nodeConf{}
		f.talosNames[at] = "elsewhere"
		if _, err := a.BuildPlan(context.Background()); err == nil || !strings.Contains(err.Error(), "do not name the same cluster") {
			t.Errorf("the plan of detach: %v", err)
		}
	})
	t.Run("no machine answers", func(t *testing.T) {
		f, a := arrange(t)
		f.down[at] = true
		plan, err := a.BuildPlan(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		i := slices.IndexFunc(plan.Config, func(c NodeConfig) bool { return c.Name == "cp-3" })
		if i < 0 || !plan.Config[i].Blocked {
			t.Errorf("the machine that is down is not held back: %+v", plan.Config)
		}
		if err := a.Detach(context.Background(), plan, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), at) {
			t.Errorf("detach ended clean past a machine nobody read: %v", err)
		}
	})
	t.Run("no control plane is left", func(t *testing.T) {
		f, a, _, _ := attached(t, "v1.14.5")
		f.nodes = append(f.nodes, Node{Name: "worker-9", Address: cp1, Talos: "v1.14.5"})
		f.talosNames = map[string]string{cp1: "worker-9"}
		f.conf[cp1] = &nodeConf{}
		if _, err := a.BuildPlan(context.Background()); err == nil || !strings.Contains(err.Error(), "no control plane machine") {
			t.Errorf("the plan of detach: %v", err)
		}
	})
}

// TestDetachAsksAMachineWhoseLabelIsGone: the control plane label of a Node
// is anyone's to take off who may change Nodes. A machine the record names
// is put back all the same; one that is a worker now is left out.
func TestDetachAsksAMachineWhoseLabelIsGone(t *testing.T) {
	for name, tc := range map[string]struct{ worker, down bool }{
		"still a control plane": {}, "a worker now": {worker: true}, "no answer": {down: true},
	} {
		t.Run(name, func(t *testing.T) {
			f, a := attachedThree(t)
			i := slices.IndexFunc(f.nodes, func(n Node) bool { return n.Name == "cp-3" })
			f.nodes[i].ControlPlane = false
			if tc.worker {
				f.conf["10.6.0.5"] = &nodeConf{}
			}
			f.down["10.6.0.5"] = tc.down
			plan, err := a.BuildPlan(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if orphan := slices.Contains(plan.RecordOrphans, "cp-3"); orphan != tc.worker {
				t.Errorf("said to be no control plane: %v", orphan)
			}
			named := slices.ContainsFunc(plan.Config, func(c NodeConfig) bool { return strings.Contains(c.Reason, "kubectl delete node cp-3") })
			if named != tc.down {
				t.Errorf("the way out is named: %v", named)
			}
			err = a.Detach(context.Background(), plan, &bytes.Buffer{})
			if (err != nil) != tc.down || !tc.down && (f.state("10.6.0.5").Enabled || f.nsExists) {
				t.Errorf("detach: %v; the feature on: %v, the namespace there: %v", err, f.state("10.6.0.5").Enabled, f.nsExists)
			}
		})
	}
}

// TestAFindingEndsAWaitAtOnce: what a wait finds, unlike a read that
// failed, is not asked again until the time is over.
func TestAFindingEndsAWaitAtOnce(t *testing.T) {
	for name, found := range map[string]error{
		"a finalizer": errors.New("it carries the finalizer x"), "the namespace is not attach's": &notAttachsNow{},
		"another cluster's machine": wrongCluster(Node{Name: "cp-1"}, "elsewhere"),
	} {
		n := 0
		if err := poll(context.Background(), "it is gone", func() (bool, error) { n++; return false, found }); !errors.Is(err, found) || n != 1 {
			t.Errorf("%s: read %d times, then %v", name, n, err)
		}
	}
}

// TestARecordThatIsFullLeavesOutMachinesThatAreGone: machines of earlier
// attaches that are no nodes now fill the record; attach goes on, keeps
// what fits and says which ones it leaves to the owner's files.
func TestARecordThatIsFullLeavesOutMachinesThatAreGone(t *testing.T) {
	f, a, m, _ := attached(t, "v1.14.5")
	st, err := a.readRecord(context.Background())
	if err != nil || st.Record == nil {
		t.Fatalf("the record: %v", err)
	}
	full := *st.Record
	for i := len(full.Machines); i < maxRecordMachines; i++ {
		gone := full.Machines[0]
		gone.Name, gone.Address = fmt.Sprintf("gone-%02d", i), fmt.Sprintf("10.7.0.%d", i)
		full.Machines = append(full.Machines, gone)
	}
	b, err := full.marshal()
	if err != nil {
		t.Fatal(err)
	}
	f.record = string(b)
	f.nodes = append(f.nodes, Node{Name: "cp-2", Address: "10.6.0.4", ControlPlane: true, Talos: "v1.14.5"})
	f.conf["10.6.0.4"] = &nodeConf{}
	_, dir := writtenMaterial(t, Line114)
	var out bytes.Buffer
	if err := a.Apply(context.Background(), m, dir, &out); err != nil {
		t.Fatalf("attach again: %v", err)
	}
	if !strings.Contains(out.String(), "NO LONGER IN THE RECORD: 10.7.0.63 (gone-63).") {
		t.Errorf("attach does not say which machine left the record:\n%s", out.String())
	}
	if st, err = a.readRecord(context.Background()); err != nil || st.Record == nil || st.Record.machine("cp-2") == nil || st.Record.machine("gone-62") == nil || st.Record.machine("gone-63") != nil {
		t.Errorf("the record now: %+v %v", st, err)
	}
}
