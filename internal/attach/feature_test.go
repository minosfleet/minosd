package attach

import (
	"strings"
	"testing"
)

// TestFeatureOf: the two places of a machine configuration where the
// feature can be are read exactly, and a configuration whose shape is not
// known is refused with a message that quotes nothing of it.
func TestFeatureOf(t *testing.T) {
	const head = "version: v1alpha1\nmachine:\n  type: controlplane\n  token: " + configMarker + "\n"
	on, off := true, false
	cases := []struct {
		name   string
		config string
		want   Feature
	}{
		{"nothing", head, absent()},
		{"features without the field", head + "  features:\n    rbac: true\n", absent()},
		{"the field, null", head + "  features:\n    kubernetesTalosAPIAccess:\n", absent()},
		{"the field, empty", head + "  features:\n    kubernetesTalosAPIAccess: {}\n", Feature{Form: FormField}},
		{"the field, switched off", head + "  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n", Feature{Form: FormField, Enabled: &off}},
		{"the field, switched off, with lists", head + "  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n      allowedRoles: [os:reader]\n      allowedKubernetesNamespaces:\n        - monitoring\n        - backup\n",
			Feature{Form: FormField, Enabled: &off, Roles: []string{"os:reader"}, Namespaces: []string{"monitoring", "backup"}}},
		{"the field, lists and no enabled", head + "  features:\n    kubernetesTalosAPIAccess:\n      allowedRoles:\n        - os:reader\n",
			Feature{Form: FormField, Roles: []string{"os:reader"}}},
		{"the field, switched on", head + "  features:\n    kubernetesTalosAPIAccess:\n      enabled: true\n      allowedRoles: [os:admin]\n      allowedKubernetesNamespaces: [minosd-system]\n",
			Feature{Form: FormField, Enabled: &on, Roles: []string{"os:admin"}, Namespaces: []string{"minosd-system"}}},
		{"the field, empty lists", head + "  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n      allowedRoles: []\n      allowedKubernetesNamespaces: []\n",
			Feature{Form: FormField, Enabled: &off}},
		{"the document", head + "---\napiVersion: v1alpha1\nkind: HostnameConfig\nauto: stable\n---\napiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\nallowedRoles:\n    - os:admin\nallowedKubernetesNamespaces:\n    - minosd-system\n",
			Feature{Form: FormDocument, Roles: []string{"os:admin"}, Namespaces: []string{"minosd-system"}}},
		{"the document, without lists", head + "---\napiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n", Feature{Form: FormDocument}},
		{"the document, and no main document", "apiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\nallowedRoles: [os:reader]\n", Feature{Form: FormDocument, Roles: []string{"os:reader"}}},
		{"an empty document in between", head + "---\n---\napiVersion: v1alpha1\nkind: HostnameConfig\n", absent()},
		{"the name of the feature elsewhere", head + "  kubelet:\n    extraArgs:\n      kubernetesTalosAPIAccess: x\ncluster:\n  inlineManifests:\n    - name: a\n      contents: |\n        kind: KubeTalosAPIAccessConfig\n", absent()},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got, err := featureOf([]byte(c.config))
			if err != nil {
				t.Fatalf("refused: %v", err)
			}
			if !got.equal(c.want) {
				t.Errorf("read as %s, want %s", got, c.want)
			}
		})
	}

	const field = head + "  features:\n    kubernetesTalosAPIAccess:\n"
	refused := map[string]string{
		"nothing at all":                  "",
		"only empty documents":            "---\n---\n",
		"not YAML":                        head + "  features: [" + configMarker,
		"a list for a document":           "- " + configMarker + "\n",
		"machine is not a mapping":        "version: v1alpha1\nmachine: " + configMarker + "\n",
		"features is a list":              head + "  features: [a]\n",
		"the field is a string":           head + "  features:\n    kubernetesTalosAPIAccess: " + configMarker + "\n",
		"a key that is not known":         field + "      enabled: false\n      allowAll: true\n",
		"enabled is not a boolean":        field + "      enabled: \"false\"\n",
		"enabled is a word":               field + "      enabled: nope\n",
		"a role that is not a string":     field + "      allowedRoles: [1]\n",
		"roles are not a list":            field + "      allowedRoles: os:admin\n",
		"a role that is a mapping":        field + "      allowedRoles:\n        - a: b\n",
		"the field twice":                 field + "      enabled: false\n    kubernetesTalosAPIAccess:\n      enabled: true\n",
		"enabled twice":                   field + "      enabled: false\n      enabled: true\n",
		"features twice":                  head + "  features: {}\n  features:\n    kubernetesTalosAPIAccess: {}\n",
		"a merge key":                     "version: v1alpha1\nbase: &b\n  features: {}\nmachine:\n  <<: *b\n",
		"an alias for the field":          "version: v1alpha1\nx: &x\n  enabled: true\nmachine:\n  features:\n    kubernetesTalosAPIAccess: *x\n",
		"two main documents":              head + "---\nversion: v1alpha1\nmachine: {}\n",
		"two documents of the feature":    "apiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n---\napiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n",
		"the document of another version": "apiVersion: v1beta1\nkind: KubeTalosAPIAccessConfig\n",
		"the document with enabled":       "apiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\nenabled: false\n",
		"the document with a new key":     "apiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\nallowedServiceAccounts: [a]\n",
		"the field and the document":      field + "      enabled: false\n---\napiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\n",
		"a kind that is not a string":     head + "---\napiVersion: v1alpha1\nkind: [KubeTalosAPIAccessConfig]\n",
	}
	for name, config := range refused {
		t.Run("refused: "+name, func(t *testing.T) {
			got, err := featureOf([]byte(config))
			if err == nil {
				t.Fatalf("read as %s", got)
			}
			if err != errConfigUnreadable || strings.Contains(err.Error(), configMarker) {
				t.Errorf("the refusal is %q: it must be the one fixed sentence", err)
			}
		})
	}
}

// TestFeatureFromAnswer: what talosctl printed must be the active machine
// configuration of the machine that was asked, and is wiped once read.
func TestFeatureFromAnswer(t *testing.T) {
	answer := func(node, id, typ string) []byte {
		return []byte(`{"metadata":{"id":"` + id + `","type":"` + typ + `"},"node":"` + node + `","spec":"version: v1alpha1\nmachine:\n  token: ` + configMarker + `\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n"}`)
	}
	out := answer("10.6.0.2", "v1alpha1", "MachineConfigs.config.talos.dev")
	got, err := featureFromAnswer(out, "10.6.0.2")
	off := false
	if err != nil || !got.equal(Feature{Form: FormField, Enabled: &off}) {
		t.Fatalf("read as %s: %v", got, err)
	}
	for _, b := range out {
		if b != 0 {
			t.Fatal("what talosctl printed was not wiped")
		}
	}
	for name, bad := range map[string][]byte{
		"another machine":  answer("10.6.0.9", "v1alpha1", "MachineConfigs.config.talos.dev"),
		"another id":       answer("10.6.0.2", "persistent", "MachineConfigs.config.talos.dev"),
		"another resource": answer("10.6.0.2", "v1alpha1", "Secrets.secrets.talos.dev"),
		"two answers":      append(answer("10.6.0.2", "v1alpha1", "MachineConfigs.config.talos.dev"), answer("10.6.0.2", "v1alpha1", "MachineConfigs.config.talos.dev")...),
		"not JSON":         []byte("node: 10.6.0.2 " + configMarker),
		"nothing":          nil,
	} {
		if got, err := featureFromAnswer(bad, "10.6.0.2"); err == nil || strings.Contains(err.Error(), configMarker) {
			t.Errorf("%s: read as %s, %v", name, got, err)
		}
	}
}

// TestFeatureMeaning pins which forms are on, which are attach's, and which
// are the same.
func TestFeatureMeaning(t *testing.T) {
	on, off := true, false
	if absent().on() || (Feature{Form: FormField}).on() || (Feature{Form: FormField, Enabled: &off, Roles: []string{TalosRole}, Namespaces: []string{Namespace}}).on() {
		t.Error("a form that is off counts as on")
	}
	if !(Feature{Form: FormDocument}).on() || (Feature{Form: FormDocument}).allowsUs() {
		t.Error("a document without roles: it is there, so on, and lets nobody in")
	}
	for _, line := range Lines {
		if o := ours(line); !o.on() || !o.isOurs() || !o.allowsUs() || o.check() != nil {
			t.Errorf("what attach writes on %s is not attach's: %s", line, o)
		}
		got, err := featureOf(append([]byte("version: v1alpha1\nmachine: {}\n---\n"), oursPatch(line)...))
		if line == Line113 {
			got, err = featureOf(append([]byte("version: v1alpha1\n"), oursPatch(line)...))
		}
		if err != nil || !got.equal(ours(line)) {
			t.Errorf("the attach patch of %s reads as %s (%v); the code says attach writes %s", line, got, err, ours(line))
		}
	}
	// "enabled: false" and no "enabled" are both off, and not the same.
	a, b := Feature{Form: FormField, Enabled: &off}, Feature{Form: FormField}
	if a.equal(b) || !a.equal(Feature{Form: FormField, Enabled: &off, Roles: []string{}}) {
		t.Error("equal does not keep an explicit false apart, or keeps an empty list apart")
	}
	if (Feature{Form: FormField, Enabled: &on, Roles: []string{"a", "b"}}).equal(Feature{Form: FormField, Enabled: &on, Roles: []string{"b", "a"}}) {
		t.Error("two orders of a list are taken for the same configuration")
	}
	for _, bad := range []Feature{
		{Form: "kernel-argument"}, {Form: FormAbsent, Roles: []string{"os:admin"}}, {Form: FormDocument, Enabled: &on},
		{Form: FormField, Namespaces: []string{"two words"}}, {Form: FormField, Roles: []string{"os:admin\n      enabled: true"}},
		{Form: FormField, Roles: []string{""}}, {Form: FormField, Namespaces: make([]string, maxFeatureValues+1)},
	} {
		if bad.check() == nil {
			t.Errorf("accepted for the record: %+v", bad)
		}
	}
}

// TestFieldPatch pins the patch that writes a field back, for every shape a
// switched-off field can have.
func TestFieldPatch(t *testing.T) {
	off := false
	for want, f := range map[string]Feature{
		"machine:\n  features:\n    kubernetesTalosAPIAccess: {}\n":                                            {Form: FormField},
		"machine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n":                         {Form: FormField, Enabled: &off},
		"machine:\n  features:\n    kubernetesTalosAPIAccess:\n      allowedRoles:\n        - \"os:reader\"\n": {Form: FormField, Roles: []string{"os:reader"}},
		"machine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n      allowedRoles:\n        - \"os:reader\"\n      allowedKubernetesNamespaces:\n        - \"monitoring\"\n        - \"backup\"\n": {Form: FormField, Enabled: &off, Roles: []string{"os:reader"}, Namespaces: []string{"monitoring", "backup"}},
	} {
		got, err := fieldPatch(f)
		if err != nil || string(got) != want {
			t.Errorf("the patch for %s is\n%s\n(%v) want\n%s", f, got, err, want)
		}
		// Applied to a configuration without the field, it gives the field.
		back, err := featureOf(append([]byte("version: v1alpha1\n"), got...))
		if err != nil || !back.equal(f) {
			t.Errorf("the patch for %s reads back as %s (%v)", f, back, err)
		}
	}
	if _, err := fieldPatch(Feature{Form: FormDocument}); err == nil {
		t.Error("a document is written back as a field")
	}
	if _, err := fieldPatch(Feature{Form: FormField, Roles: []string{"a b"}}); err == nil {
		t.Error("a value that is not a plain name is written into a patch")
	}
}

// TestRecord: the record reads back as it was written, is the same bytes
// for the same content, and is refused whole when any part of it is not
// what this version writes.
func TestRecord(t *testing.T) {
	off := false
	r := &Record{Version: recordVersion, Machines: []MachineRecord{
		{Name: "cp-2", Address: "10.6.0.4", Talos: "v1.13.12", Prior: Feature{Form: FormField, Enabled: &off, Roles: []string{"os:reader"}}, Wrote: WroteField},
		{Name: "cp-1", Address: "fd00::2", Talos: "v1.14.5", Prior: absent(), Wrote: WroteDocument},
	}}
	b, err := r.marshal()
	if err != nil {
		t.Fatal(err)
	}
	again, _ := r.marshal()
	if string(b) != string(again) || strings.Index(string(b), "cp-1") > strings.Index(string(b), "cp-2") {
		t.Errorf("the record is not written the same way twice, or not in the order of the names:\n%s", b)
	}
	back, err := parseRecord(b)
	if err != nil || len(back.Machines) != 2 || !back.machine("cp-2").Prior.equal(r.Machines[0].Prior) || back.machine("cp-1").Wrote != WroteDocument || back.machine("cp-3") != nil {
		t.Fatalf("read back: %+v, %v", back, err)
	}
	var none *Record
	if none.machine("cp-1") != nil {
		t.Error("no record names a machine")
	}
	good := `{"version":1,"machines":[{"name":"cp-1","address":"10.6.0.2","talos":"v1.14.5","prior":{"form":"absent"},"wrote":"document"}]}`
	if _, err := parseRecord([]byte(good)); err != nil {
		t.Fatalf("the plain record is refused: %v", err)
	}
	nothing := strings.Replace(strings.Replace(good, `"wrote":"document"`, `"wrote":"nothing"`, 1),
		`{"form":"absent"}`, `{"form":"document","allowedRoles":["os:reader","os:admin"],"allowedKubernetesNamespaces":["minosd-system"]}`, 1)
	if _, err := parseRecord([]byte(nothing)); err != nil {
		t.Fatalf("the record of a machine attach wrote nothing on is refused: %v", err)
	}
	for name, bad := range map[string]string{
		"another version":                 strings.Replace(good, `"version":1`, `"version":2`, 1),
		"no machines":                     `{"version":1,"machines":[]}`,
		"a key that is not known":         strings.Replace(good, `"wrote"`, `"note":"x","wrote"`, 1),
		"a form that is not known":        strings.Replace(good, `"absent"`, `"kernel"`, 1),
		"wrote something else":            strings.Replace(good, `"document"`, `"everything"`, 1),
		"a machine twice":                 strings.Replace(good, `]}`, `,{"name":"cp-1","address":"10.6.0.3","talos":"v1.14.5","prior":{"form":"absent"},"wrote":"document"}]}`, 1),
		"wrote nothing where nothing was": strings.Replace(good, `"wrote":"document"`, `"wrote":"nothing"`, 1),
		"wrote nothing over a field that was off": strings.Replace(strings.Replace(good, `"wrote":"document"`, `"wrote":"nothing"`, 1),
			`{"form":"absent"}`, `{"form":"field","enabled":false,"allowedRoles":["os:admin"],"allowedKubernetesNamespaces":["minosd-system"]}`, 1),
		"wrote nothing over a feature that kept the agent out": strings.Replace(strings.Replace(good, `"wrote":"document"`, `"wrote":"nothing"`, 1),
			`{"form":"absent"}`, `{"form":"document","allowedRoles":["os:admin"],"allowedKubernetesNamespaces":["kube-system"]}`, 1),
		"a name that is not a node's":      strings.Replace(good, `"cp-1"`, `"CP 1"`, 1),
		"an address that is not one":       strings.Replace(good, `"10.6.0.2"`, `"host; rm"`, 1),
		"a version that is not one":        strings.Replace(good, `"v1.14.5"`, `"latest"`, 1),
		"wrote over a feature that was on": strings.Replace(good, `{"form":"absent"}`, `{"form":"document","allowedRoles":["os:admin"]}`, 1),
		"a value that is not a name":       strings.Replace(good, `{"form":"absent"}`, `{"form":"field","allowedRoles":["a b"]}`, 1),
		"an absent feature with values":    strings.Replace(good, `{"form":"absent"}`, `{"form":"absent","enabled":true}`, 1),
		"something after the record":       good + good,
		"not JSON":                         "version: 1",
		"nothing":                          "",
		"too large":                        good + strings.Repeat(" ", maxRecordBytes),
	} {
		if r, err := parseRecord([]byte(bad)); err == nil {
			t.Errorf("%s: accepted: %+v", name, r)
		}
	}
	if _, err := (&Record{Version: recordVersion}).marshal(); err == nil {
		t.Error("a record without machines is written")
	}
}

// TestMinorOf: the line of any Talos version, for detach.
func TestMinorOf(t *testing.T) {
	for version, want := range map[string]string{
		"v1.13.12": "1.13", "v1.14.5": "1.14", "v1.15.0-beta.0": "1.15", "v2.0.0": "2.0", "v1.13.9": "1.13",
		"": "", "1.14.5": "", "v1.14": "", "latest": "", "v1.14.5 extra": "", "v1.x.0": "",
	} {
		if got := minorOf(version); got != want {
			t.Errorf("minorOf(%q) = %q, want %q", version, got, want)
		}
	}
}
