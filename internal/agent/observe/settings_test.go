package observe

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"

	"github.com/minosfleet/minosd/internal/agent/allowlist"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/link/content"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
)

// The tags the settings are made for, per line.
var settingsTags = map[string]string{"1.13": "v1.13.12", "1.14": "v1.14.5"}

// reClearKey is a map key that a setting's path carries in clear: the one
// place where owner text stands in clear by decision (a name).
var reClearKey = regexp.MustCompile(`\{=[^}]*\}`)

// settingsOutput is what of the settings leaves, as bytes to search, with
// the two kinds of owner text that stand in clear by decision cut out: a map
// key in the form of a name in a path, and the value of a node label or
// taint, which every reader of the Node object reads.
func settingsOutput(t *testing.T, objects []Object) []byte {
	t.Helper()
	cut := make([]Object, len(objects))
	for i, o := range objects {
		c := o
		c.Fields = nil
		for _, f := range o.Fields {
			f.Path = reClearKey.ReplaceAllString(f.Path, "{=}")
			if nodeMetaValue(o.Kind, f.Path) {
				f.Value.Clear = ""
			}
			c.Fields = append(c.Fields, f)
		}
		cut[i] = c
	}
	b, err := json.Marshal(cut)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// reNodeMeta are the paths of a node label's or taint's value: one key
// directly under the maps of node labels and taints. The cut of the leak
// test is made by place, never by the kind the pipeline gave.
var reNodeMeta = map[string]*regexp.Regexp{
	SettingsKindPrefix + "v1alpha1":       regexp.MustCompile(`^machine\.node(Labels|Taints)\{=[^}]*\}$`),
	SettingsKindPrefix + "KubeNodeConfig": regexp.MustCompile(`^(labels|taints)\{=[^}]*\}$`),
}

func nodeMetaValue(kind, path string) bool {
	re := reNodeMeta[kind]
	return re != nil && re.MatchString(path)
}

// leaked are the markers found in out, as they are or in base64.
func leaked(out []byte, markers []string) []string {
	var found []string
	for _, m := range markers {
		if bytes.Contains(out, []byte(m)) || bytes.Contains(out, []byte(base64.StdEncoding.EncodeToString([]byte(m)))) {
			found = append(found, m)
		}
	}
	return found
}

// where names the settings whose value holds one of the markers.
func where(objects []Object, markers []string) []string {
	var out []string
	for _, o := range objects {
		for _, f := range o.Fields {
			for _, m := range markers {
				if strings.Contains(f.Value.Clear, m) {
					out = append(out, o.Kind+" "+f.Path+" ("+f.Setting+")")
				}
			}
		}
	}
	return out
}

// TestSettingsLetNoMarkerOut plants a distinct marker in every place of
// every document that takes a string, as the marker test does, and holds
// that none leaves in the settings, except a map key in clear in a path and
// a node label's value.
func TestSettingsLetNoMarkerOut(t *testing.T) {
	for _, line := range allowlist.Lines {
		list, err := allowlist.Load(line)
		if err != nil {
			t.Fatal(err)
		}
		for _, src := range generated(t, line) {
			t.Run(line+"/"+src.name, func(t *testing.T) {
				m := &markers{form: freeText}
				raw, present := planted(t, line, src.raw, m)
				objects, _, err := SettingsObjects("10.0.0.1", raw, settingsTags[line], list, testKey(t))
				if err != nil {
					t.Fatal(err)
				}
				fields, digests := 0, 0
				for _, o := range objects {
					fields += len(o.Fields)
					for _, f := range o.Fields {
						if f.Value.Kind == KindDigest {
							digests++
						}
					}
				}
				// The planting must have reached the settings, or the search
				// below proves nothing.
				if fields < 35 || digests < 25 {
					t.Fatalf("only %d settings (%d digests) from a planted configuration", fields, digests)
				}
				if got := leaked(settingsOutput(t, objects), present); len(got) > 0 {
					t.Fatalf("%d markers leave in the settings, for example %v, at %v", len(got), got[:min(len(got), 8)], where(objects, got))
				}
				// The cut is no wider than the decision: the markers planted in
				// label values are found when it is not made.
				labels := 0
				for _, o := range objects {
					for _, f := range o.Fields {
						if nodeMetaValue(o.Kind, f.Path) && strings.HasPrefix(f.Value.Clear, "MinosdMarker") {
							labels++
						}
					}
				}
				if labels == 0 {
					t.Fatal("no marker planted in a node label's value is in the settings: the planting missed them")
				}
				checkedByTheHub(t, objects)
			})
		}
	}
}

// TestSettingsChecksSeeLeaks keeps the search above honest: a pipeline that
// sends every value in clear lets markers out, and the same search finds
// them.
func TestSettingsChecksSeeLeaks(t *testing.T) {
	line := "1.14"
	list, err := allowlist.Load(line)
	if err != nil {
		t.Fatal(err)
	}
	m := &markers{form: freeText}
	raw, present := planted(t, line, generated(t, line)[0].raw, m)
	l, _ := livelist.For(settingsTags[line])
	p := &settingsPipeline{line: l, list: list, key: testKey(t), decide: func(_ *settingsPipeline, _, _, _ string, u *unit) (string, Value) {
		var b strings.Builder
		for _, x := range u.leaves {
			c, _ := allowlist.Canonical(x.Shape, x.Value)
			b.Write(c)
		}
		return SettingText, Value{Kind: KindClear, Clear: b.String()}
	}}
	objects, _, err := p.objects("10.0.0.1", raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := leaked(settingsOutput(t, objects), present); len(got) < 20 {
		t.Fatalf("a pipeline that sends values in clear lets markers out, and the search found only %d", len(got))
	}
}

// secretLike is a value with the form of a credential, planted in each kind
// of free text.
const secretLike = "ghp_S3cr3tT0kenValue0123456789abcdefABCD"

// pemLike is the base64 text of a PEM header: a name and a label value by
// form, key material by the hub's rule.
const pemLike = "LS0tLS1CRUdJTiBQUklWQVRFIEtFWS0tLS0t"

// theSecretPatch puts secretLike into each place an owner writes free text,
// and values of every kind safe by type.
const theSecretPatch = `machine:
  kubelet:
    extraArgs:
      max-pods: "110"
      node-labels: "` + secretLike + `"
  env:
    TOKEN: "` + secretLike + `"
  files:
    - path: /var/secret.txt
      op: create
      permissions: 0o600
      content: "` + secretLike + `"
  nodeLabels:
    team: payments
    pem: ` + pemLike + `
  nodeTaints:
    dedicated: "gpu:NoSchedule"
  nodeAnnotations:
    example.com/token: "` + secretLike + `"
  sysctls:
    net.core.somaxconn: "65535"
    ` + pemLike + `: "1"
  time:
    servers: [time.example.com, 10.0.0.53]
    bootTimeout: 2m30s
  features:
    kubePrism:
      enabled: true
      port: 7445
  registries:
    config:
      registry.example.com:5000:
        auth:
          username: "` + secretLike + `-user"
          password: "` + secretLike + `"
cluster:
  apiServer:
    extraArgs:
      feature-gates: "` + secretLike + `"
      etcd-servers: https://10.0.0.9:2379
      bind-address: 0.0.0.0
`

func patched(t *testing.T, raw []byte, patch string) []byte {
	t.Helper()
	p, err := configpatcher.LoadPatch([]byte(patch))
	if err != nil {
		t.Fatal(err)
	}
	out, err := configpatcher.Apply(configpatcher.WithBytes(raw), []configpatcher.Patch{p})
	if err != nil {
		t.Fatal(err)
	}
	b, err := out.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func settingsOf(t *testing.T, line string, raw []byte, key *Key) map[string]Field {
	t.Helper()
	list, err := allowlist.Load(line)
	if err != nil {
		t.Fatal(err)
	}
	objects, _, err := SettingsObjects("10.0.0.1", raw, settingsTags[line], list, key)
	if err != nil {
		t.Fatal(err)
	}
	checkedByTheHub(t, objects)
	out := map[string]Field{}
	for _, o := range objects {
		for _, f := range o.Fields {
			out[strings.TrimPrefix(o.Kind, SettingsKindPrefix)+" "+f.Path] = f
		}
	}
	return out
}

// TestSettingsByType holds the kinds: safe by type in clear, every free
// text as a digest, a secret withheld, and nothing the manage mode may not
// change.
func TestSettingsByType(t *testing.T) {
	for _, line := range allowlist.Lines {
		t.Run(line, func(t *testing.T) {
			raw := generated(t, line)[0].raw
			raw = patched(t, raw, theSecretPatch)
			if line == "1.14" {
				node := "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  zone: a\nannotations:\n  example.com/note: \"" + secretLike + "\"\ntaints:\n  gpu: \":NoExecute\"\n"
				if bytes.Contains(raw, []byte("kind: KubeNodeConfig")) {
					raw = patched(t, raw, node)
				} else {
					raw = append(raw, []byte("---\n"+node)...)
				}
			}
			got := settingsOf(t, line, raw, testKey(t))
			if out, _ := json.Marshal(got); bytes.Contains(out, []byte(secretLike)) || bytes.Contains(out, []byte("S3cr3t")) || bytes.Contains(out, []byte(pemLike)) {
				t.Fatalf("the planted secret leaves in the settings: %s", out)
			}
			want := map[string]struct{ setting, clear string }{
				"v1alpha1 machine.nodeLabels{=team}": {SettingLabel, "payments"},
				// A label value that looks like key material is a digest.
				"v1alpha1 machine.nodeLabels{=pem}":                                            {SettingText, ""},
				"v1alpha1 machine.nodeTaints{=dedicated}":                                      {SettingTaint, "gpu:NoSchedule"},
				"v1alpha1 machine.nodeAnnotations{=example.com/token}":                         {SettingText, ""},
				"v1alpha1 machine.kubelet.extraArgs{=node-labels}":                             {SettingText, ""},
				"v1alpha1 machine.kubelet.extraArgs{=max-pods}":                                {SettingText, ""},
				"v1alpha1 machine.sysctls{=net.core.somaxconn}":                                {SettingText, ""},
				"v1alpha1 machine.time.servers":                                                {SettingList, ""},
				"v1alpha1 machine.time.bootTimeout":                                            {SettingDuration, "2m30s"},
				"v1alpha1 machine.features.kubePrism.enabled":                                  {SettingBool, "true"},
				"v1alpha1 machine.features.kubePrism.port":                                     {SettingNumber, "7445"},
				"v1alpha1 machine.registries.config{=registry.example.com:5000}.auth.username": {SettingText, ""},
				"v1alpha1 machine.registries.config{=registry.example.com:5000}.auth.password": {SettingSecret, ""},
				"v1alpha1 cluster.apiServer.extraArgs{=feature-gates}":                         {SettingText, ""},
			}
			if line == "1.14" {
				want["KubeNodeConfig labels{=zone}"] = struct{ setting, clear string }{SettingLabel, "a"}
				want["KubeNodeConfig taints{=gpu}"] = struct{ setting, clear string }{SettingTaint, ":NoExecute"}
				want["KubeNodeConfig annotations{=example.com/note}"] = struct{ setting, clear string }{SettingText, ""}
			}
			for path, w := range want {
				f, ok := got[path]
				switch {
				case !ok:
					t.Errorf("%s: not in the settings", path)
				case f.Setting != w.setting:
					t.Errorf("%s: a %s, want a %s", path, f.Setting, w.setting)
				case w.clear != "" && (f.Value.Kind != KindClear || f.Value.Clear != w.clear):
					t.Errorf("%s: %+v, want %q in clear", path, f.Value, w.clear)
				case w.clear == "" && f.Value.Kind == KindClear:
					t.Errorf("%s: in clear, want no value", path)
				case (w.setting == SettingText || w.setting == SettingList) && f.Value.Kind != KindDigest:
					t.Errorf("%s: %+v, want a digest", path, f.Value)
				case w.setting == SettingSecret && (f.Value.Kind != KindWithheld || f.Value.Withheld != WithheldSecret):
					t.Errorf("%s: %+v, want withheld as a secret", path, f.Value)
				}
			}
			// What the manage mode never changes is not a setting: an
			// argument Talos denies, one that locks the owner out, files and
			// the environment, the cluster's secrets and identity.
			for path := range got {
				for _, never := range []string{"{=etcd-servers}", "{=bind-address}", "machine.env", "machine.files", "cluster.secret", "cluster.token", "cluster.ca", "machine.ca", "machine.install", "cluster.network", "cluster.etcd"} {
					if strings.Contains(path, never) {
						t.Errorf("%s: a setting the manage mode may not change", path)
					}
				}
			}
		})
	}
}

// TestSettingsDigestsTellSameFromDiffers: one value at one path of two
// machines gives one digest; another value gives another; the same value at
// another path gives another.
func TestSettingsDigestsTellSameFromDiffers(t *testing.T) {
	key := testKey(t)
	base := generated(t, "1.14")[1].raw
	arg := func(v string) string {
		return "machine:\n  kubelet:\n    extraArgs:\n      a: \"" + v + "\"\n      b: \"" + v + "\"\n"
	}
	one := settingsOf(t, "1.14", patched(t, base, arg("x1")), key)
	two := settingsOf(t, "1.14", patched(t, base, arg("x1")), key)
	other := settingsOf(t, "1.14", patched(t, base, arg("x2")), key)
	a, b := "v1alpha1 machine.kubelet.extraArgs{=a}", "v1alpha1 machine.kubelet.extraArgs{=b}"
	if one[a].Value.Kind != KindDigest || one[a].Value != two[a].Value {
		t.Errorf("the same value on two machines: %+v and %+v, want one digest", one[a].Value, two[a].Value)
	}
	if one[a].Value == other[a].Value {
		t.Error("two values give one digest")
	}
	if one[a].Value == one[b].Value {
		t.Error("one value at two paths gives one digest: the path is not in what is digested")
	}
	if other2 := settingsOf(t, "1.14", patched(t, base, arg("x1")), testKey(t)); other2[a].Value == one[a].Value {
		t.Error("two keys give one digest")
	}
}

// TestSettingsKindsAreTheHubs holds the agent's names to the hub's.
func TestSettingsKindsAreTheHubs(t *testing.T) {
	if SettingsKindPrefix != content.SettingsKindPrefix || WhatSettings != content.WhatSettings || MaxSettings != content.MaxSettingsFields {
		t.Error("the settings' names or bound differ between the agent and the hub")
	}
	for _, k := range []string{SettingBool, SettingNumber, SettingEnum, SettingDuration, SettingAddress, SettingPrefix, SettingLabel, SettingTaint, SettingText, SettingList, SettingSecret} {
		if !content.SettingKind(k) {
			t.Errorf("the hub does not know the kind %q", k)
		}
	}
}

// TestSettingsOnALineWithoutAList: a line the manage mode does not manage
// has no settings.
func TestSettingsOnALineWithoutAList(t *testing.T) {
	list, _ := allowlist.Load("1.14")
	if _, _, err := SettingsObjects("10.0.0.1", generated(t, "1.14")[0].raw, "v1.15.0", list, testKey(t)); err != ErrLineNotManaged {
		t.Fatalf("a 1.15 machine: %v, want ErrLineNotManaged", err)
	}
}

// checkedByTheHub runs the settings through the hub's check of a chunk.
func checkedByTheHub(t *testing.T, objects []Object) {
	t.Helper()
	var w []*linkv1alpha1.ObservedObject
	for _, o := range objects {
		wo := &linkv1alpha1.ObservedObject{Machine: o.Machine, Kind: o.Kind}
		for _, f := range o.Fields {
			v := &linkv1alpha1.ObservedValue{}
			switch f.Value.Kind {
			case KindClear:
				v.Form = &linkv1alpha1.ObservedValue_Clear{Clear: f.Value.Clear}
			case KindDigest:
				v.Form = &linkv1alpha1.ObservedValue_Digest{Digest: f.Value.Digest[:]}
			case KindWithheld:
				r := linkv1alpha1.Withheld_WITHHELD_UNREADABLE
				if f.Value.Withheld == WithheldSecret {
					r = linkv1alpha1.Withheld_WITHHELD_SECRET
				}
				v.Form = &linkv1alpha1.ObservedValue_Withheld{Withheld: r}
			}
			wo.Fields = append(wo.Fields, &linkv1alpha1.ObservedField{Path: f.Path, Value: v, Setting: f.Setting})
		}
		w = append(w, wo)
	}
	if err := content.Check(w, nil); err != nil {
		t.Fatalf("the hub refuses the settings the agent made: %v", err)
	}
}
