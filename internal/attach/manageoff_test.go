package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

// TestTheWayBackIsOneManifest: with a manage image, attach also writes
// manage-off.yaml: the six objects of manage.yaml under the same kinds,
// names, namespaces, labels and role references, with no rule and no
// subject, rights first; then the Deployment exactly as agent.yaml writes
// it. Nothing else. Without a manage image there is no such file.
func TestTheWayBackIsOneManifest(t *testing.T) {
	const manageImage = "registry.example/minosd/minosd-agent-manage:v1@sha256:" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	for _, line := range Lines {
		plain, err := render(testParams(t, line), testNow)
		if err != nil {
			t.Fatal(err)
		}
		if plain.file(FileManageOff) != nil {
			t.Errorf("%s: manage-off.yaml is written without a manage image", line)
		}
		p := testParams(t, line)
		p.AgentManageImage = manageImage
		m, err := render(p, testNow)
		if err != nil {
			t.Fatal(err)
		}
		var agentDeployment map[string]any
		for _, d := range documents(t, m.file(FileAgent)) {
			if d["kind"] == "Deployment" {
				agentDeployment = d
			}
		}
		var manageRBAC []map[string]any
		for _, d := range documents(t, m.file(FileManage)) {
			if d["kind"] != "Deployment" {
				manageRBAC = append(manageRBAC, d)
			}
		}
		off := documents(t, m.file(FileManageOff))
		if len(manageRBAC) != 6 || len(off) != len(manageRBAC)+1 {
			t.Fatalf("%s: manage-off.yaml holds %d documents, manage.yaml %d rights: want those rights and one Deployment", line, len(off), len(manageRBAC))
		}
		for i, want := range manageRBAC {
			got := off[i]
			if got["apiVersion"] != want["apiVersion"] || got["kind"] != want["kind"] ||
				!reflect.DeepEqual(got["metadata"], want["metadata"]) || !reflect.DeepEqual(got["roleRef"], want["roleRef"]) {
				t.Errorf("%s: document %d of manage-off.yaml is %v %v %v, manage.yaml's is %v %v %v", line, i,
					got["kind"], got["metadata"], got["roleRef"], want["kind"], want["metadata"], want["roleRef"])
			}
			kind := got["kind"].(string)
			field := "rules"
			if strings.HasSuffix(kind, "Binding") {
				field = "subjects"
			}
			if list, ok := got[field].([]any); !ok || len(list) != 0 {
				t.Errorf("%s: the %s of manage-off.yaml has %s %v: want an empty list, which an apply writes over the whole list", line, kind, field, got[field])
			}
			for k := range got {
				switch k {
				case "apiVersion", "kind", "metadata", "roleRef", field:
				default:
					t.Errorf("%s: the %s of manage-off.yaml also sets %s", line, kind, k)
				}
			}
			e := Entry{Kind: kind, Labels: map[string]string{}, Body: map[string]json.RawMessage{}}
			for k, v := range got["metadata"].(map[string]any)["labels"].(map[string]any) {
				e.Labels[k] = v.(string)
			}
			for k, v := range got {
				b, _ := json.Marshal(v)
				e.Body[k] = b
			}
			if !e.takenBack() {
				t.Errorf("%s: the %s of manage-off.yaml does not read as taken back", line, kind)
			}
		}
		if !reflect.DeepEqual(off[len(off)-1], agentDeployment) {
			t.Errorf("%s: the Deployment of manage-off.yaml is not agent.yaml's", line)
		}
	}
}

func TestWhatGrantsNothing(t *testing.T) {
	raw := func(s string) json.RawMessage { return json.RawMessage(s) }
	for _, c := range []struct {
		name string
		kind string
		body map[string]json.RawMessage
		want bool
	}{
		{"a role with rules null", "Role", map[string]json.RawMessage{"rules": raw("null")}, true},
		{"a role with no rules field", "ClusterRole", map[string]json.RawMessage{}, true},
		{"a role with an empty list", "ClusterRole", map[string]json.RawMessage{"rules": raw("[]")}, true},
		{"a role with a rule", "Role", map[string]json.RawMessage{"rules": raw(`[{"verbs":["get"]}]`)}, false},
		{"a cluster role with a rule", "ClusterRole", map[string]json.RawMessage{"rules": raw(`[{"verbs":["get"]}]`)}, false},
		{"a body that was not read", "ClusterRole", nil, false},
		{"a cluster role that aggregates", "ClusterRole", map[string]json.RawMessage{"rules": raw("[]"), "aggregationRule": raw(`{"clusterRoleSelectors":[]}`)}, false},
		{"a cluster role with aggregationRule null", "ClusterRole", map[string]json.RawMessage{"rules": raw("[]"), "aggregationRule": raw("null")}, true},
		{"rules that cannot be read", "Role", map[string]json.RawMessage{"rules": raw(`{"x":1}`)}, false},
		{"a binding with no subject", "RoleBinding", map[string]json.RawMessage{"roleRef": raw(`{}`)}, true},
		{"a binding with an empty list", "ClusterRoleBinding", map[string]json.RawMessage{"subjects": raw("[]")}, true},
		{"a binding with a subject", "ClusterRoleBinding", map[string]json.RawMessage{"subjects": raw(`[{"kind":"Group","name":"x"}]`)}, false},
		{"another kind", "ConfigMap", map[string]json.RawMessage{}, false},
	} {
		if got := (Entry{Kind: c.kind, Body: c.body}).grantsNothing(); got != c.want {
			t.Errorf("%s: grantsNothing %v, want %v", c.name, got, c.want)
		}
	}
	empty := Entry{Kind: "Role", Body: map[string]json.RawMessage{}}
	if empty.takenBack() {
		t.Error("an empty role without attach's mark reads as attach's, taken back")
	}
}

// ownerAppliesManageOff empties the manage mode's six objects as the
// owner's apply of manage-off.yaml does: no rule, no subject.
func ownerAppliesManageOff(f *fakeCluster) {
	empty := func(objs []obj) {
		for i := range objs {
			o := &objs[i]
			if o.Name != ManageRBAC {
				continue
			}
			body := map[string]any{}
			for k, v := range o.Body {
				body[k] = v
			}
			if strings.HasSuffix(o.Kind, "Binding") {
				body["subjects"] = []any{}
			} else {
				body["rules"] = nil
			}
			o.Body = body
		}
	}
	empty(f.entries)
	empty(f.clusterObjs)
}

// After the owner applied manage-off.yaml, attach again goes ahead over
// the emptied objects; one of them that still grants refuses it.
func TestAttachAgainAfterManageOffGoesAhead(t *testing.T) {
	f, a, m, _ := attached(t, "v1.14.5")
	ownerSwitchesToManage(f)
	ownerAppliesManageOff(f)
	if out, err := applyAgain(t, f, a, m); err != nil {
		t.Fatalf("attach again after manage-off.yaml: %v\n%s", err, out)
	}

	// The ClusterRoleBinding names the agent again: the mode is not taken
	// back, and attach refuses.
	for i := range f.clusterObjs {
		if f.clusterObjs[i].Kind == "ClusterRoleBinding" {
			f.clusterObjs[i].Body["subjects"] = []any{map[string]any{"kind": "ServiceAccount", "name": AgentName, "namespace": Namespace}}
		}
	}
	f.mutations = nil
	out, err := applyAgain(t, f, a, m)
	if err == nil || !strings.Contains(err.Error(), "ClusterRoleBinding.rbac.authorization.k8s.io "+ManageRBAC+" is in the cluster") {
		t.Fatalf("attach again over a ClusterRoleBinding that still grants: %v\n%s", err, out)
	}
	for _, mu := range f.mutations {
		if !strings.HasPrefix(mu, "get ") {
			t.Errorf("attach changed the cluster before it refused: %s", mu)
		}
	}

	// Each of the other objects outside the namespace that grants again
	// refuses it the same way: the ClusterRole with a rule, the Role in
	// kube-system with a rule, the RoleBinding there with a subject.
	for i := range f.clusterObjs {
		if f.clusterObjs[i].Kind == "ClusterRoleBinding" {
			f.clusterObjs[i].Body["subjects"] = []any{}
		}
	}
	for _, c := range []struct{ kind, ns, field string }{
		{"ClusterRole", "", "rules"},
		{"Role", OutsideNamespace, "rules"},
		{"RoleBinding", OutsideNamespace, "subjects"},
	} {
		var o *obj
		for i := range f.clusterObjs {
			if f.clusterObjs[i].Kind == c.kind && f.clusterObjs[i].InNamespace == c.ns {
				o = &f.clusterObjs[i]
			}
		}
		if o == nil {
			t.Fatalf("no %s %q in the fake", c.kind, c.ns)
		}
		was := o.Body[c.field]
		o.Body[c.field] = []any{map[string]any{"kind": "ServiceAccount", "name": AgentName, "namespace": Namespace, "verbs": []any{"get"}}}
		out, err := applyAgain(t, f, a, m)
		ref := c.kind + ".rbac.authorization.k8s.io " + ManageRBAC
		if c.ns != "" {
			ref = c.kind + ".rbac.authorization.k8s.io " + c.ns + "/" + ManageRBAC
		}
		if err == nil || !strings.Contains(err.Error(), ref+" is in the cluster") {
			t.Errorf("attach again over a %s %q that grants: %v\n%s", c.kind, c.ns, err, out)
		}
		o.Body[c.field] = was
	}

	// The Role in the namespace has a rule again: refused as the manage
	// mode.
	for i := range f.entries {
		if f.entries[i].Kind == "Role" && f.entries[i].Name == ManageRBAC {
			f.entries[i].Body["rules"] = []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"events"}, "verbs": []any{"create"}}}
		}
	}
	if out, err := applyAgain(t, f, a, m); err == nil || !strings.Contains(err.Error(), "the agent is in the manage mode") {
		t.Fatalf("attach again over a Role that still grants: %v\n%s", err, out)
	}
}

// TestManageOnWritesTheWayBack: a switch to the manage mode given the
// observe image renders manage-off.yaml, byte for byte as attach writes it
// for the same cluster, hub and images, and hands it over after the
// owner's yes and before the first right is applied, also when the switch
// then fails; not when the owner declines, and never on the way back.
func TestManageOnWritesTheWayBack(t *testing.T) {
	fastRollout(t)
	const manageImage = "registry.example/minosd/minosd-agent-manage:v1@sha256:" +
		"bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	p := testParams(t, Line114)
	p.AgentManageImage = manageImage
	want, err := render(p, testNow)
	if err != nil {
		t.Fatal(err)
	}
	for _, fails := range []bool{false, true} {
		f, a, _, _ := attached(t, "v1.14.5")
		var got [][]byte
		var rightsThen int
		a.OffImage = testImage
		a.OffReady = func(off []byte) error { got, rightsThen = append(got, off), len(f.clusterObjs); return nil }

		a.Confirm = func(*ChangePlan) error { return ErrDeclined }
		if err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err == nil {
			t.Fatal("a declined switch went on")
		}
		if len(got) != 0 {
			t.Error("a declined switch gave manage-off.yaml: nothing was granted")
		}

		a.Confirm = func(*ChangePlan) error { return nil }
		f.oldPods, f.rolloutReads = 0, 0
		if fails {
			// The rollout never ends: the switch fails with the rights granted.
			f.oldPods, a.RolloutWait = -1, 30*time.Millisecond
		}
		err := a.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{})
		if (err != nil) != fails {
			t.Fatalf("fails %v: %v", fails, err)
		}
		if len(got) != 1 || !bytes.Equal(got[0], want.file(FileManageOff)) {
			t.Errorf("fails %v: manage on gave %d files of the way back, want one as attach writes it:\n%s\nwant\n%s", fails, len(got), bytes.Join(got, nil), want.file(FileManageOff))
		}
		if rightsThen != 0 || len(f.clusterObjs) == 0 {
			t.Errorf("fails %v: the way back came with %d of the manage mode's objects outside its namespace in the cluster, %d after: want it before the first", fails, rightsThen, len(f.clusterObjs))
		}
		if fails {
			continue
		}
		// A way back that cannot be written stops the switch before anything.
		f2, b, _, _ := attached(t, "v1.14.5")
		b.Confirm, b.OffImage = func(*ChangePlan) error { return nil }, testImage
		b.OffReady = func([]byte) error { return errors.New("the disk is full") }
		if err := b.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "the disk is full. Nothing was changed") {
			t.Errorf("a way back not written: %v", err)
		}
		if len(f2.clusterObjs) != 0 {
			t.Errorf("a way back not written, and %d of the manage mode's objects were applied", len(f2.clusterObjs))
		}
		got = nil
		if err := a.SwitchMode(context.Background(), false, "c-7f3a9d2e", testImage, &bytes.Buffer{}); err != nil {
			t.Fatal(err)
		}
		if len(got) != 0 {
			t.Error("manage off gave manage-off.yaml")
		}
	}
}

// The owner's setting of config imports, changed by hand on the agent's
// Deployment, goes with a switch of the mode both ways: re-rendering the
// Deployment never allows what the owner forbade. A setting attach does
// not write stops the switch.
func TestTheSwitchKeepsTheConfigImportSetting(t *testing.T) {
	fastRollout(t)
	manageImage := strings.Replace(testImage, "minosd-agent@", "minosd-agent-manage@", 1)
	setting := func(v string) func(key string, doc map[string]any) {
		return func(key string, doc map[string]any) {
			if key != "Deployment/"+AgentName {
				return
			}
			c := doc["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
			args := c["args"].([]any)
			for i, a := range args {
				if strings.HasPrefix(a.(string), "--config-import=") {
					args[i] = "--config-import=" + v
				}
			}
		}
	}
	lastDeployment := func(f *fakeCluster) string {
		d := f.find("apps/v1", "Deployment", AgentName)
		if d == nil {
			t.Fatal("no Deployment in the fake cluster")
		}
		b, err := json.Marshal(d.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	f, a, _, _ := attachedWith(t, "v1.14.5", func(f *fakeCluster) { f.beforeStore = setting(ConfigImportForbidden) })
	if !strings.Contains(lastDeployment(f), "--config-import=forbidden") {
		t.Fatal("the hand-made setting did not reach the fake cluster")
	}
	f.beforeStore = nil
	a.Confirm = func(*ChangePlan) error { return nil }
	for _, on := range []bool{true, false} {
		image := testImage
		if on {
			image = manageImage
		}
		f.oldPods, f.rolloutReads = 0, 0
		if err := a.SwitchMode(context.Background(), on, "c-7f3a9d2e", image, &bytes.Buffer{}); err != nil {
			t.Fatalf("manage %v: %v", on, err)
		}
		if d := lastDeployment(f); !strings.Contains(d, "--config-import=forbidden") || strings.Contains(d, "--config-import=allowed") {
			t.Errorf("manage %v wrote the Deployment without the owner's forbidden:\n%s", on, d)
		}
	}

	g, b, _, _ := attachedWith(t, "v1.14.5", func(f *fakeCluster) { f.beforeStore = setting("sometimes") })
	g.beforeStore = nil
	b.Confirm = func(*ChangePlan) error { return nil }
	if err := b.SwitchMode(context.Background(), true, "c-7f3a9d2e", manageImage, &bytes.Buffer{}); err == nil || !strings.Contains(err.Error(), "config imports") {
		t.Errorf("a setting attach does not write: %v", err)
	}
}

// Attaching again keeps the owner's setting of config imports: a
// "forbidden" written by hand is not lifted by agent.yaml's default; a
// setting given to attach is written as given.
func TestAttachAgainKeepsTheConfigImportSetting(t *testing.T) {
	deployment := func(f *fakeCluster) string {
		d := f.find("apps/v1", "Deployment", AgentName)
		if d == nil {
			t.Fatal("no Deployment in the fake cluster")
		}
		b, err := json.Marshal(d.Body)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	f, a, m, _ := attachedWith(t, "v1.14.5", func(f *fakeCluster) {
		f.beforeStore = func(key string, doc map[string]any) {
			if key != "Deployment/"+AgentName {
				return
			}
			c := doc["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
			for i, arg := range c["args"].([]any) {
				if strings.HasPrefix(arg.(string), "--config-import=") {
					c["args"].([]any)[i] = "--config-import=" + ConfigImportForbidden
				}
			}
		}
	})
	f.beforeStore = nil
	// Again with a manage image: the directory also holds the owner's
	// two switches of the mode.
	p := testParams(t, Line114)
	p.AgentManageImage = "registry.example/minosd/minosd-agent-manage:v1@sha256:" + strings.Repeat("b", 64)
	withManage, err := render(p, testNow)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "again")
	if err := withManage.Write(dir); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := a.Apply(context.Background(), withManage, dir, &out); err != nil {
		t.Fatalf("attach again: %v\n%s", err, out.String())
	}
	if d := deployment(f); !strings.Contains(d, "--config-import=forbidden") || strings.Contains(d, "--config-import=allowed") {
		t.Errorf("attach again lifted the owner's forbidden:\n%s", d)
	}
	// The files the owner may apply by hand say what was applied.
	for _, name := range []string{FileAgent, FileManage, FileManageOff} {
		if file, err := os.ReadFile(filepath.Join(dir, name)); err != nil || !bytes.Contains(file, []byte(`"--config-import=forbidden"`)) || bytes.Contains(file, []byte(`"--config-import=allowed"`)) {
			t.Errorf("%s does not say forbidden: %v", name, err)
		}
	}
	a.ConfigImport = ConfigImportAllowed
	if out, err := applyAgain(t, f, a, m); err != nil {
		t.Fatalf("attach again with a setting: %v\n%s", err, out)
	}
	if d := deployment(f); !strings.Contains(d, "--config-import=allowed") {
		t.Errorf("attach again did not write the setting it was given:\n%s", d)
	}
}

func TestWithImportSetting(t *testing.T) {
	one := []byte("args:\n  - \"--mode=observe\"\n  - \"--config-import=allowed\"\n")
	got, err := withImportSetting(one, ConfigImportForbidden)
	if err != nil || !bytes.Contains(got, []byte(`- "--config-import=forbidden"`)) || bytes.Contains(got, []byte("allowed")) {
		t.Errorf("one setting: %s, %v", got, err)
	}
	for name, c := range map[string]struct {
		text, setting string
	}{
		"none":            {"args:\n  - \"--mode=observe\"\n", ConfigImportForbidden},
		"twice":           {string(one) + "  - \"--config-import=forbidden\"\n", ConfigImportForbidden},
		"twice the same":  {string(one) + "  - \"--config-import=allowed\"\n", ConfigImportForbidden},
		"an unknown word": {string(one), "sometimes"},
	} {
		if _, err := withImportSetting([]byte(c.text), c.setting); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

// The setting the owner gave with the material (minosctl's flag, or a
// link's forbidden) is written over the running agent's; a running agent
// that names it in a form attach does not write stops attach before any
// change, since read as unset it would be written over with allowed.
func TestAttachAgainTakesTheMaterialsSettingAndRefusesOtherForms(t *testing.T) {
	f, a, _, _ := attached(t, "v1.14.5")
	p := testParams(t, Line114)
	p.ConfigImport = ConfigImportForbidden
	m, err := render(p, testNow)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := applyAgain(t, f, a, m); err != nil {
		t.Fatalf("attach again: %v\n%s", err, out)
	}
	d := f.find("apps/v1", "Deployment", AgentName)
	b, _ := json.Marshal(d.Body)
	if !strings.Contains(string(b), "--config-import=forbidden") {
		t.Errorf("the material's forbidden was not written:\n%s", b)
	}
	for _, form := range [][]string{{"--config-import", "forbidden"}, {"-config-import=forbidden"}} {
		c := d.Body["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)["containers"].([]any)[0].(map[string]any)
		var args []any
		for _, arg := range c["args"].([]any) {
			if !strings.HasPrefix(arg.(string), "--config-import") && !strings.HasPrefix(arg.(string), "-config-import") && arg != "forbidden" {
				args = append(args, arg)
			}
		}
		for _, s := range form {
			args = append(args, s)
		}
		c["args"] = args
		m0, err := render(testParams(t, Line114), testNow)
		if err != nil {
			t.Fatal(err)
		}
		if out, err := applyAgain(t, f, a, m0); err == nil || !strings.Contains(err.Error(), "in a form attach does not write") {
			t.Errorf("%v: attach again went on: %v\n%s", form, err, out)
		}
	}
}
