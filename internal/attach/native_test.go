package attach

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	machineapi "github.com/siderolabs/talos/pkg/machinery/api/machine"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/generate"
	machinetype "github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"github.com/siderolabs/talos/pkg/machinery/resources/kubeaccess"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// fakeKube is a model of kubeAPI: objects by "resource/namespace/name", and
// what was asked of it.
type fakeKube struct {
	objs     map[string]map[string]any
	calls    []string
	applied  [][]byte
	applyErr func(name string, body []byte) error
}

var nativeKinds = map[string]kres{
	"secrets":     {gvr: schema.GroupVersionResource{Version: "v1", Resource: "secrets"}, kind: "Secret", namespaced: true},
	"configmaps":  {gvr: schema.GroupVersionResource{Version: "v1", Resource: "configmaps"}, kind: "ConfigMap", namespaced: true},
	"deployments": {gvr: schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}, kind: "Deployment", namespaced: true},
	"customresourcedefinitions": {gvr: schema.GroupVersionResource{Group: "apiextensions.k8s.io", Version: "v1", Resource: "customresourcedefinitions"},
		kind: "CustomResourceDefinition"},
	"namespaces": {gvr: schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}, kind: "Namespace"},
}

func (k *fakeKube) resolve(arg string) (kres, error) {
	full, gr := schema.ParseResourceArg(arg)
	name := gr.Resource
	if full != nil {
		name = full.Resource
	}
	if r, ok := nativeKinds[name]; ok {
		return r, nil
	}
	return kres{}, errNoType{arg: name}
}

func (k *fakeKube) forKind(apiVersion, kind string) (kres, error) {
	for _, r := range nativeKinds {
		if r.kind == kind && r.gvr.GroupVersion().String() == apiVersion {
			return r, nil
		}
	}
	return kres{}, errNoType{arg: kind}
}

func (k *fakeKube) key(r kres, ns, name string) string { return r.gvr.Resource + "/" + ns + "/" + name }

func notFound(r kres, name string) error {
	return apierrors.NewNotFound(r.gvr.GroupResource(), name)
}

func (k *fakeKube) get(_ context.Context, r kres, ns, name string) (map[string]any, error) {
	k.calls = append(k.calls, "get "+k.key(r, ns, name))
	o, ok := k.objs[k.key(r, ns, name)]
	if !ok {
		return nil, notFound(r, name)
	}
	b, _ := json.Marshal(o)
	var c map[string]any
	_ = json.Unmarshal(b, &c)
	return c, nil
}

func (k *fakeKube) list(_ context.Context, r kres, ns string, _ metav1.ListOptions) ([]map[string]any, error) {
	k.calls = append(k.calls, "list "+r.gvr.Resource+"/"+ns)
	var out []map[string]any
	for key, o := range k.objs {
		if strings.HasPrefix(key, r.gvr.Resource+"/"+ns+"/") {
			b, _ := json.Marshal(o)
			var c map[string]any
			_ = json.Unmarshal(b, &c)
			delete(c, "kind") // as a list's items come
			out = append(out, c)
		}
	}
	return out, nil
}

func (k *fakeKube) metaGet(ctx context.Context, r kres, ns, name string) (map[string]any, error) {
	o, err := k.get(ctx, r, ns, name)
	if err != nil {
		return nil, err
	}
	return o["metadata"].(map[string]any), nil
}

func (k *fakeKube) metaList(ctx context.Context, r kres, ns string) ([]map[string]any, error) {
	all, err := k.list(ctx, r, ns, metav1.ListOptions{})
	var out []map[string]any
	for _, o := range all {
		out = append(out, o["metadata"].(map[string]any))
	}
	return out, err
}

func (k *fakeKube) secretShape(_ context.Context, ns, name string) (int, bool, error) {
	k.calls = append(k.calls, "shape "+name)
	o, ok := k.objs["secrets/"+ns+"/"+name]
	if !ok {
		return 0, false, notFound(nativeKinds["secrets"], name)
	}
	data, _ := o["data"].(map[string]any)
	imm, _ := o["immutable"].(bool)
	return len(data), imm, nil
}

func (k *fakeKube) create(_ context.Context, r kres, _ string, obj map[string]any) (map[string]any, error) {
	k.calls = append(k.calls, "create "+r.kind)
	return obj, nil
}

func (k *fakeKube) apply(_ context.Context, r kres, ns, name string, body []byte, manager string, force bool) error {
	k.calls = append(k.calls, "apply "+k.key(r, ns, name)+" "+manager)
	k.applied = append(k.applied, bytes.Clone(body))
	if k.applyErr != nil {
		return k.applyErr(name, body)
	}
	return nil
}

func (k *fakeKube) mergePatch(_ context.Context, r kres, ns, name string, patch []byte, _ string) error {
	k.calls = append(k.calls, "patch "+k.key(r, ns, name)+" "+string(patch))
	return nil
}

func (k *fakeKube) delete(_ context.Context, r kres, ns, name string, foreground bool) error {
	k.calls = append(k.calls, "delete "+k.key(r, ns, name))
	if _, ok := k.objs[k.key(r, ns, name)]; !ok {
		return notFound(r, name)
	}
	delete(k.objs, k.key(r, ns, name))
	return nil
}

func (k *fakeKube) listable(context.Context) ([]string, error) {
	return []string{"configmaps", "deployments.apps"}, nil
}

func nativeWith(k *fakeKube, tal *fakeTalos) *NativeRunner {
	return &NativeRunner{
		openKube: func(string, string) (kubeAPI, error) { return k, nil },
		openTalos: func(context.Context, string, string) (talosAPI, error) {
			if tal == nil {
				return nil, errors.New("no Talos in this test")
			}
			return tal, nil
		},
	}
}

func kc(args ...string) []string {
	return append([]string{"--kubeconfig", "/k", "--context", "admin@x", "--request-timeout", "30s"}, args...)
}

// TestNativeRunnerRefusesWhatItDoesNotKnow: a command of another form is
// refused before any client is opened or any request is made.
func TestNativeRunnerRefusesWhatItDoesNotKnow(t *testing.T) {
	k := &fakeKube{objs: map[string]map[string]any{}}
	r := nativeWith(k, &fakeTalos{})
	for _, args := range [][]string{
		kc("exec", "deploy/x", "--", "sh"),
		kc("get", "secrets.v1.", "x", "--namespace", "ns"), // no -o
		kc("get", "secrets.v1.", "x", "--namespace", "ns", "-o", "yaml"),
		kc("delete", "secrets.v1.", "x", "--namespace", "ns"), // waits
		kc("apply", "-f", "-"),                                // client-side
		kc("get", "secrets.v1.", "--namespace", "ns", "-o", "json", "--watch"),
		{"--kubeconfig", "/k", "--context", "", "--request-timeout", "30s", "get", "nodes", "-o", "json"},
		{"--talosconfig", "/t", "--nodes", "10.0.0.1", "get", "version", "-o", "json"}, // no context
		{"--talosconfig", "/t", "--context", "c", "--nodes", "10.0.0.1", "reset"},
		{"--talosconfig", "/t", "--context", "c", "--nodes", "10.0.0.1", "patch", "machineconfig", "--patch", "@/p", "--mode=reboot"},
		{"--talosconfig", "/t", "--context", "c", "--nodes", "10.0.0.1,10.0.0.2", "patch", "machineconfig", "--patch", "@/p", "--mode=no-reboot"},
		{"--talosconfig", "/t", "--context", "c", "get", "version", "-o", "json"}, // no node
		{"version"},
		// What a Secret holds is never asked for.
		kc("get", "secrets.v1.", "x", "--namespace", "ns", "-o", "json"),
		kc("get", "secrets.v1.,configmaps.v1.", "--namespace", "ns", "-o", "json"),
		kc("get", "secrets", "--namespace", "ns", "-o", "json"),
	} {
		if _, err := r.Run(context.Background(), "x", args, nil); err == nil {
			t.Errorf("taken: %s", strings.Join(args, " "))
		}
	}
	if len(k.calls) != 0 {
		t.Errorf("requests were made: %v", k.calls)
	}
}

// TestNativeGetAnswersAsKubectl: the forms of get this package reads come
// back as kubectl prints them.
func TestNativeGetAnswersAsKubectl(t *testing.T) {
	k := &fakeKube{objs: map[string]map[string]any{
		"secrets/ns/s1": {"apiVersion": "v1", "kind": "Secret", "metadata": map[string]any{"name": "s1", "namespace": "ns", "managedFields": []any{"x"}},
			"data": map[string]any{"a": "VALUE-MARKER", "b": "VALUE-MARKER"}, "immutable": true},
		"configmaps/ns/c1": {"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "c1", "namespace": "ns", "managedFields": []any{"x"}}},
	}}
	r := nativeWith(k, nil)
	run := func(args ...string) string {
		t.Helper()
		out, err := r.Run(context.Background(), "kubectl", kc(args...), nil)
		if err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		return string(out)
	}
	if got := run("get", "secrets.v1.", "s1", "--namespace", "ns", "--ignore-not-found", "-o", "name"); got != "secret/s1\n" {
		t.Errorf("-o name: %q", got)
	}
	if got := run("get", "secrets.v1.", "gone", "--namespace", "ns", "--ignore-not-found", "-o", "name"); got != "" {
		t.Errorf("--ignore-not-found: %q", got)
	}
	if got := run("get", "customresourcedefinitions.v1.apiextensions.k8s.io", "gone", "--ignore-not-found", "-o", "name"); got != "" {
		t.Errorf("a kind of the whole cluster: %q", got)
	}
	if got := run("get", secretsResource, "s1", "--namespace", "ns", "--ignore-not-found", "-o", secretShape); got != "xxi" {
		t.Errorf("the shape: %q", got)
	}
	if got := run("get", secretsResource, "--namespace", "ns", "-o", metaPath); strings.Contains(got, "VALUE-MARKER") || !strings.Contains(got, `"name":"s1"`) {
		t.Errorf("the metadata of Secrets: %q", got)
	}
	got := run("get", "configmaps.v1.", "--namespace", "ns", "-o", "json")
	var list struct {
		Kind  string `json:"kind"`
		Items []struct {
			APIVersion string         `json:"apiVersion"`
			Kind       string         `json:"kind"`
			Metadata   map[string]any `json:"metadata"`
		} `json:"items"`
	}
	if err := json.Unmarshal([]byte(got), &list); err != nil || list.Kind != "List" || len(list.Items) != 1 || list.Items[0].Kind != "ConfigMap" || list.Items[0].APIVersion != "v1" {
		t.Errorf("a list: %v %s", err, got)
	}
	if _, ok := list.Items[0].Metadata["managedFields"]; ok {
		t.Error("the managed fields are printed, which kubectl does not")
	}
	if _, err := r.Run(context.Background(), "kubectl", kc("get", "ipaddresses.v1.networking.k8s.io", "-o", "json"), nil); err == nil ||
		!strings.Contains(err.(*ToolError).Stderr, "doesn't have a resource type") {
		t.Errorf("a kind the cluster does not serve: %v", err)
	}
}

// TestNativeApplyGoesOnAndNamesEachRefusal: as kubectl, a refused object
// does not stop the next, and the command fails at the end, naming each.
func TestNativeApplyGoesOnAndNamesEachRefusal(t *testing.T) {
	k := &fakeKube{objs: map[string]map[string]any{}, applyErr: func(name string, _ []byte) error {
		if name == "a" {
			return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, name, errors.New(`conflict with "someone": .data.k`))
		}
		return nil
	}}
	r := nativeWith(k, nil)
	manifest := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n  namespace: ns\n---\napiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: b\n  namespace: ns\n"
	_, err := r.Run(context.Background(), "kubectl", kc("apply", "--server-side", "--field-manager=minosctl", "-f", "-"), []byte(manifest))
	if err == nil || !strings.Contains(err.Error(), "ConfigMap ns/a") || !strings.Contains(err.Error(), ".data.k") {
		t.Fatalf("%v", err)
	}
	if len(k.applied) != 2 || !strings.Contains(strings.Join(k.calls, "\n"), "apply configmaps/ns/b minosctl") {
		t.Errorf("the second object was not applied: %v", k.calls)
	}
	// A namespaced object without its namespace is refused, not put into a
	// default one.
	_, err = r.Run(context.Background(), "kubectl", kc("apply", "--server-side", "--field-manager=minosctl", "-f", "-"), []byte("apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: c\n"))
	if err == nil || len(k.applied) != 2 {
		t.Errorf("an object without a namespace: %v", err)
	}
}

// TestNativeJoinTokenIsInNoError: the join token's Secret, from its file or
// given by value, goes into the request, and no error says what the API
// answered (an admission webhook can quote the object).
func TestNativeJoinTokenIsInNoError(t *testing.T) {
	const marker = "minosd_join_TOKEN-MARKER-must-never-appear"
	dir := t.TempDir()
	file := filepath.Join(dir, "token")
	if err := os.WriteFile(file, []byte(marker), 0o600); err != nil {
		t.Fatal(err)
	}
	echo := func(_ string, body []byte) error { return errors.New("webhook said: " + string(body)) }
	for _, refuse := range []bool{false, true} {
		k := &fakeKube{objs: map[string]map[string]any{}}
		if refuse {
			k.applyErr = echo
		}
		r := nativeWith(k, nil)
		from := kc("create", "secret", "generic", JoinTokenSecret, "--namespace", Namespace, "--from-file=token="+file, "--dry-run=client", "-o", "yaml")
		to := kc("apply", "--server-side", "--field-manager=minosctl", "-f", "-")
		err := r.Pipe(context.Background(), "kubectl", from, to)
		if (err != nil) != refuse {
			t.Fatalf("refuse=%v: %v", refuse, err)
		}
		if err != nil && (strings.Contains(err.Error(), "TOKEN-MARKER") || strings.Contains(err.Error(), base64.StdEncoding.EncodeToString([]byte(marker)))) {
			t.Errorf("the error carries the token: %v", err)
		}
		if len(k.applied) != 1 || !bytes.Contains(k.applied[0], []byte(base64.StdEncoding.EncodeToString([]byte(marker)))) {
			t.Errorf("the Secret sent: %q", k.applied)
		}
		var s struct {
			Metadata struct{ Name, Namespace string } `json:"metadata"`
		}
		if json.Unmarshal(k.applied[0], &s) != nil || s.Metadata.Name != JoinTokenSecret || s.Metadata.Namespace != Namespace {
			t.Errorf("the Secret is not the join token's: %s", k.applied[0])
		}
		err = r.Feed(context.Background(), "kubectl", to, kubectlJoinTokenSecret([]byte(marker)))
		if (err != nil) != refuse || (err != nil && strings.Contains(err.Error(), "TOKEN-MARKER")) {
			t.Errorf("by value, refuse=%v: %v", refuse, err)
		}
	}
}

// fakeTalos is a model of talosAPI for one or two machines.
type fakeTalos struct {
	configs map[string][]byte
	// stored is what Talos shows as kept: nothing after a boot, until an
	// apply that keeps. applied is how many applies came since the boot,
	// tries and their ends included.
	stored  map[string][]byte
	applied int
	// unread fails the read of the kept configuration ("stored") or of the
	// version ("version").
	unread string
	sent   map[string][]byte
}

func (f *fakeTalos) version(_ context.Context, n string) (string, error) { return "v1.14.5", nil }
func (f *fakeTalos) nodename(_ context.Context, n string) (string, error) {
	return "name-" + n, nil
}
func (f *fakeTalos) access(_ context.Context, n string) (kubeaccess.ConfigSpec, error) {
	return kubeaccess.ConfigSpec{Enabled: true, AllowedAPIRoles: []string{"os:admin"}, AllowedKubernetesNamespaces: []string{Namespace}}, nil
}
func (f *fakeTalos) machineConfig(_ context.Context, n string) ([]byte, error) {
	c, ok := f.configs[n]
	if !ok {
		return nil, errors.New("Talos says: " + configMarker)
	}
	return bytes.Clone(c), nil
}
func (f *fakeTalos) storedConfig(_ context.Context, n string) ([]byte, bool, error) {
	if f.unread == "stored" {
		return nil, false, errors.New("Talos says: " + configMarker)
	}
	c, ok := f.stored[n]
	return bytes.Clone(c), ok, nil
}
func (f *fakeTalos) activeVersion(_ context.Context, _ string) (uint64, error) {
	if f.unread == "version" {
		return 0, errors.New("Talos says: " + configMarker)
	}
	return 1 + uint64(f.applied), nil
}
func (f *fakeTalos) applyNoReboot(_ context.Context, n string, cfg []byte) error {
	if f.sent == nil {
		f.sent = map[string][]byte{}
	}
	f.sent[n] = bytes.Clone(cfg)
	return nil
}
func (f *fakeTalos) close() error { return nil }

func tc(args ...string) []string {
	return append([]string{"--talosconfig", "/t", "--context", "c"}, args...)
}

// TestNativeTalosReadsAreWhatAttachReads: what the runner prints for the
// Talos reads is what decodeResources and featureFromAnswer take.
func TestNativeTalosReadsAreWhatAttachReads(t *testing.T) {
	cfg := generated(t, config.TalosVersion1_14)
	tal := &fakeTalos{configs: map[string][]byte{"10.0.0.1": cfg}}
	r := nativeWith(&fakeKube{}, tal)
	out, err := r.Run(context.Background(), "talosctl", tc("--nodes", "10.0.0.1,10.0.0.2", "get", "nodename", "-o", "json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	rs, err := decodeResources(out)
	if err != nil || len(rs) != 2 || rs[1].Node != "10.0.0.2" || rs[1].Spec.Nodename != "name-10.0.0.2" {
		t.Errorf("nodename: %v %+v", err, rs)
	}
	out, err = r.Run(context.Background(), "talosctl", tc("--nodes", "10.0.0.1", "get", "kubernetesaccessconfig", "-o", "json"), nil)
	if rs, derr := decodeResources(out); err != nil || derr != nil || len(rs) != 1 || !rs[0].Spec.Enabled || rs[0].Spec.AllowedKubernetesNamespaces[0] != Namespace {
		t.Errorf("kubernetesaccessconfig: %v %v %s", err, derr, out)
	}
	out, err = r.Run(context.Background(), "talosctl", tc("--nodes", "10.0.0.1", "get", "machineconfig", "v1alpha1", "-o", "json"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if f, err := featureFromAnswer(out, "10.0.0.1"); err != nil || f.on() {
		t.Errorf("machineconfig: %v %v", f, err)
	}
	// A machine whose configuration cannot be read: Talos's words are not
	// passed on.
	_, err = r.Run(context.Background(), "talosctl", tc("--nodes", "10.0.0.9", "get", "machineconfig", "v1alpha1", "-o", "json"), nil)
	if err == nil || strings.Contains(err.Error(), configMarker) {
		t.Errorf("an unreadable configuration: %v", err)
	}
	if out, err := r.Run(context.Background(), "talosctl", []string{"version", "--client", "--short"}, nil); err != nil || clientVersionRE.FindString(string(out)) == "" {
		t.Errorf("the client version: %q %v", out, err)
	}
}

func generated(t *testing.T, contract *config.VersionContract) []byte {
	t.Helper()
	in, err := generate.NewInput("minosd-native", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, generate.WithVersionContract(contract))
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(machinetype.TypeControlPlane)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.EncodeBytes()
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestNativePatchChangesOnlyTheFeature: the patch is made with Talos's own
// patcher on this machine, and sent only when the result differs from the
// machine's configuration in the feature alone; then attach's and detach's
// patches go through on both lines, and a patch that changes anything else
// is refused with nothing sent.
func TestNativePatchChangesOnlyTheFeature(t *testing.T) {
	for _, c := range []struct {
		line     Line
		contract *config.VersionContract
	}{{Line113, config.TalosVersion1_13}, {Line114, config.TalosVersion1_14}} {
		t.Run(string(c.line), func(t *testing.T) {
			node := "10.0.0.1"
			tal := &fakeTalos{configs: map[string][]byte{node: generated(t, c.contract)}}
			r := nativeWith(&fakeKube{}, tal)
			dir := t.TempDir()
			patch := func(name string, body []byte) error {
				p := filepath.Join(dir, name)
				if err := os.WriteFile(p, body, 0o600); err != nil {
					t.Fatal(err)
				}
				_, err := r.Run(context.Background(), "talosctl", tc("--nodes", node, "patch", "machineconfig", "--patch", "@"+p, "--mode=no-reboot"), nil)
				return err
			}
			if err := patch("on.yaml", oursPatch(c.line)); err != nil {
				t.Fatalf("attach's patch: %v", err)
			}
			sent := tal.sent[node]
			f, err := featureOf(sent)
			if err != nil || !f.isOurs() {
				t.Fatalf("what was sent does not hold attach's form: %v %v", f, err)
			}
			// And back, with detach's patch, from what was sent.
			tal.configs[node], tal.sent = sent, nil
			form := FormDocument
			if c.line == Line113 {
				form = FormField
			}
			if err := patch("off.yaml", deletePatch(form)); err != nil {
				t.Fatalf("detach's patch: %v", err)
			}
			if f, err := featureOf(tal.sent[node]); err != nil || f.on() {
				t.Errorf("after detach's patch: %v %v", f, err)
			}
			// A patch that changes more than the feature.
			tal.sent = nil
			more := append(oursPatch(c.line), []byte("---\nmachine:\n  network:\n    hostname: changed-by-a-patch\n")...)
			if c.line == Line114 {
				more = []byte("machine:\n  network:\n    hostname: changed-by-a-patch\n")
			}
			err = patch("more.yaml", more)
			if !errors.Is(err, errBeyondTheFeature) && (err == nil || !strings.Contains(err.Error(), "would change more")) {
				t.Errorf("a patch beyond the feature: %v", err)
			}
			if tal.sent != nil {
				t.Error("a configuration was sent although it changes more than the feature")
			}
		})
	}
}

// TestNativePatchComparesWithWhatWasFound: the configuration the patch is
// made from must still hold the feature the patch was decided on, for
// attach's change and for detach's; another one is named, and nothing is
// sent.
func TestNativePatchComparesWithWhatWasFound(t *testing.T) {
	node := "10.0.0.1"
	off := generated(t, config.TalosVersion1_14)
	doc := func(role, namespace string) []byte {
		return append(bytes.Clone(off), "---\napiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\nallowedRoles: ["+role+"]\nallowedKubernetesNamespaces: ["+namespace+"]\n"...)
	}
	attachs, err := attachChange(absent(), Line114)
	if err != nil {
		t.Fatal(err)
	}
	detachs, err := restoreChange(ours(Line114), absent())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name   string
		change *change
		config []byte
		sent   bool
	}{
		{"attach, as found", attachs, off, true},
		{"attach, switched on since", attachs, doc("os:reader", "ci"), false},
		{"detach, as found", detachs, doc(TalosRole, Namespace), true},
		{"detach, another namespace since", detachs, doc(TalosRole, Namespace+", ci"), false},
		{"detach, switched off since", detachs, off, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			tal := &fakeTalos{configs: map[string][]byte{node: c.config}}
			a := &Access{Talosconfig: "/t", TalosContext: "c", Runner: nativeWith(&fakeKube{}, tal)}
			err := a.applyChange(context.Background(), node, c.change)
			var changed *featureChangedError
			if (tal.sent != nil) != c.sent || (err == nil) != c.sent || (!c.sent && !errors.As(err, &changed)) {
				t.Errorf("sent %v: %v", tal.sent != nil, err)
			}
		})
	}
}

// TestNativePatchKeepsNoTry: Talos keeps what a machine runs when any
// configuration is applied to it for good, a change it only tries included,
// which nothing takes back then. A configuration that waits for a reboot is
// lost the same way. So nothing is sent to a machine that runs another
// configuration than it keeps.
func TestNativePatchKeepsNoTry(t *testing.T) {
	node := "10.0.0.1"
	without := generated(t, config.TalosVersion1_14)
	kept := append(bytes.Clone(without), "---\napiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\nallowedRoles: ["+TalosRole+"]\nallowedKubernetesNamespaces: ["+Namespace+"]\n"...)
	tried := append(bytes.Clone(kept), "---\napiVersion: v1alpha1\nkind: KmsgLogConfig\nname: tried\nurl: tcp://10.9.9.9:514/\n"...)
	detachs, err := restoreChange(ours(Line114), absent())
	if err != nil {
		t.Fatal(err)
	}
	one := func(b []byte) map[string][]byte { return map[string][]byte{node: b} }
	for _, c := range []struct {
		name string
		tal  *fakeTalos
		// refused is what the refusal says, "" where the patch is sent.
		refused string
	}{
		{"a change on trial", &fakeTalos{configs: one(tried), stored: one(kept), applied: 2}, whyDiffers},
		{"a change that waits for a reboot", &fakeTalos{configs: one(kept), stored: one(tried), applied: 1}, whyDiffers},
		{"the feature itself waits for a reboot", &fakeTalos{configs: one(kept), stored: one(without), applied: 1}, whyDiffers},
		{"kept, with a comment", &fakeTalos{configs: one(kept), stored: one(append([]byte("# mine\n"), kept...)), applied: 1}, ""},
		{"booted, nothing applied since", &fakeTalos{configs: one(kept)}, ""},
		// Talos shows no kept configuration then, and a try makes none.
		{"booted, a change on trial", &fakeTalos{configs: one(tried), applied: 1}, whyUnknown},
		{"booted, a try taken back", &fakeTalos{configs: one(kept), applied: 2}, whyUnknown},
		{"the kept one not read", &fakeTalos{configs: one(kept), unread: "stored"}, whyUnread},
		{"the version not read", &fakeTalos{configs: one(kept), unread: "version"}, whyUnread},
		{"the kept one not a configuration", &fakeTalos{configs: one(kept), stored: one([]byte("not: [a configuration")), applied: 1}, "cannot be compared"},
	} {
		t.Run(c.name, func(t *testing.T) {
			a := &Access{Talosconfig: "/t", TalosContext: "c", Runner: nativeWith(&fakeKube{}, c.tal)}
			err := a.applyChange(context.Background(), node, detachs)
			if c.refused == "" {
				if err != nil || c.tal.sent == nil {
					t.Errorf("not sent: %v", err)
				}
				return
			}
			if c.tal.sent != nil {
				t.Error("a configuration was sent")
			}
			if err == nil || !strings.Contains(err.Error(), c.refused) {
				t.Fatalf("the refusal: %v, want %q", err, c.refused)
			}
			if c.refused == whyUnknown && !strings.Contains(err.Error(), "half an hour after") {
				t.Errorf("the way by hand is given without the wait: %v", err)
			}
			// Neither the command, which would keep the try, nor Talos's words.
			var notKept *NotKeptError
			if errors.As(err, &notKept) && strings.Contains(err.Error(), "machineconfig") || strings.Contains(err.Error(), configMarker) {
				t.Errorf("the refusal gives the command or Talos's own words: %v", err)
			}
		})
	}
}

// TestNativeNamesTheNamespaceOfWhatItChanges: a delete or a patch of
// an object of a namespaced kind without --namespace is refused, and no
// request is made: no namespace is taken from a default.
func TestNativeNamesTheNamespaceOfWhatItChanges(t *testing.T) {
	k := &fakeKube{objs: map[string]map[string]any{"secrets//x": {"metadata": map[string]any{"name": "x"}}}}
	r := nativeWith(k, nil)
	for _, args := range [][]string{
		kc("delete", "secrets.v1.", "x", "--ignore-not-found", "--wait=false"),
		kc("patch", "secrets.v1.", "x", "--type=merge", "-p", "{}"),
		kc("delete", "namespaces.v1.", "x", "--namespace", "ns", "--ignore-not-found", "--wait=false"),
	} {
		if _, err := r.Run(context.Background(), "kubectl", args, nil); err == nil {
			t.Errorf("taken: %s", strings.Join(args, " "))
		}
	}
	if len(k.calls) != 0 {
		t.Errorf("requests were made: %v", k.calls)
	}
	if _, err := r.Run(context.Background(), "kubectl", kc("delete", "secrets.v1.", "x", "--namespace", "ns", "--ignore-not-found", "--wait=false"), nil); err != nil {
		t.Errorf("with its namespace: %v", err)
	}
}

// TestTheOneTalosChangeIsNoReboot: the request that changes a machine
// applies the whole configuration in the mode NO_REBOOT, and nothing else:
// not staged, not tried, not a dry run.
func TestTheOneTalosChangeIsNoReboot(t *testing.T) {
	req := noRebootRequest([]byte("cfg"))
	if req.GetMode() != machineapi.ApplyConfigurationRequest_NO_REBOOT || req.GetDryRun() || req.GetTryModeTimeout() != nil || string(req.GetData()) != "cfg" {
		t.Errorf("%v", req)
	}
}

// TestTheClientsTakeOnlyANamedContextOfTheirFile: a context that is not in
// the kubeconfig or the talosconfig is refused; none is taken from the
// file's own current one.
func TestTheClientsTakeOnlyANamedContextOfTheirFile(t *testing.T) {
	dir := t.TempDir()
	kube := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(kube, []byte(`apiVersion: v1
kind: Config
current-context: theirs
clusters: [{name: c, cluster: {server: "https://127.0.0.1:1"}}]
users: [{name: u, user: {token: not-a-secret}}]
contexts: [{name: theirs, context: {cluster: c, user: u}}]
`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openKube(kube, "admin@minosd-x"); err == nil || !strings.Contains(err.Error(), "has no context") {
		t.Errorf("kubeconfig: %v", err)
	}
	if _, err := openKube(kube, ""); err == nil {
		t.Error("kubeconfig: no context taken")
	}
	if _, err := openKube(kube, "theirs"); err != nil {
		t.Errorf("the named context: %v", err)
	}
	talos := filepath.Join(dir, "talosconfig")
	if err := os.WriteFile(talos, []byte("context: theirs\ncontexts:\n  theirs:\n    endpoints: [127.0.0.1]\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"minosd-x", ""} {
		if _, err := openTalos(context.Background(), talos, c); err == nil || !strings.Contains(err.Error(), "has no context") {
			t.Errorf("talosconfig, context %q: %v", c, err)
		}
	}
}
