package main

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/attach"
)

const tokenMarker = "MARKER-join-token-must-never-appear"

// countingRunner fails every command and counts them: these tests run no
// tool.
type countingRunner struct{ calls int }

func (r *countingRunner) Run(context.Context, string, []string, []byte) ([]byte, error) {
	r.calls++
	return nil, os.ErrNotExist
}

func (r *countingRunner) Pipe(context.Context, string, []string, []string) error {
	r.calls++
	return os.ErrNotExist
}

func withRunner(t *testing.T) *countingRunner {
	t.Helper()
	r := &countingRunner{}
	old := newRunner
	newRunner = func() attach.Runner { return r }
	t.Cleanup(func() { newRunner = old })
	return r
}

func minosctl(args ...string) (code int, stdout, stderr string) {
	var out, errOut bytes.Buffer
	code = run(context.Background(), args, &out, &errOut)
	return code, out.String(), errOut.String()
}

// testAgentImage is the agent image of attachArgs, named also as the
// owner's own, so that --apply does not read a registry for it.
var testAgentImage = "registry.example/minosd-agent@sha256:" + strings.Repeat("ab", 32)

// attachArgs returns a complete command line; the join token file cannot
// be opened.
func attachArgs(t *testing.T) (args []string, out string) {
	t.Helper()
	dir := t.TempDir()
	token := filepath.Join(dir, "join-token")
	if err := os.WriteFile(token, []byte(tokenMarker), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(token, 0); err != nil {
		t.Fatal(err)
	}
	out = filepath.Join(dir, "out")
	return []string{"attach", "--cluster-id", "cl-" + strings.Repeat("7f", 12), "--hub-url", "https://hub.example",
		"--hub-ca-file", "../../internal/attach/testdata/hub-ca.pem", "--join-token-file", token,
		"--agent-image", testAgentImage, "--trust-agent-image", testAgentImage,
		"--talos-line", "1.14", "--out", out}, out
}

// applyArgs is attachArgs for a run that changes the cluster or plans to
// (--apply, --dry-run): those read the token file once and check its form,
// so it is readable and holds a value of a join token's form.
func applyArgs(t *testing.T) (args []string, out string) {
	t.Helper()
	args, out = attachArgs(t)
	for i, a := range args {
		if a == "--join-token-file" {
			if err := os.Chmod(args[i+1], 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(args[i+1], []byte(applyTokenMarker+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	return args, out
}

// applyTokenMarker has the form of a join token, so that a run with
// --apply takes it; no hub issued it.
const applyTokenMarker = "minosd_join_MARKERjoinTOKENmustNEVERappear0123456789abc"

// TestAttachWritesAndAppliesNothing: without --apply no tool is run, five
// files are written, and the token is in none of them nor in what is
// printed. The command ends with one line; --verbose names the files on
// standard error.
func TestAttachWritesAndAppliesNothing(t *testing.T) {
	r := withRunner(t)
	args, out := attachArgs(t)
	code, stdout, stderr := minosctl(append(args, "--verbose")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if r.calls != 0 {
		t.Errorf("%d tools were run without --apply", r.calls)
	}
	entries, err := os.ReadDir(out)
	if err != nil || len(entries) != 5 {
		t.Fatalf("%d files written: %v", len(entries), err)
	}
	all := stdout + stderr
	for _, e := range entries {
		b, err := os.ReadFile(filepath.Join(out, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		all += string(b)
		if !strings.Contains(stderr, "  "+e.Name()+"\n") {
			t.Errorf("%s is not named in the report", e.Name())
		}
	}
	if strings.Contains(all, tokenMarker) {
		t.Error("the join token is in a file or in the output")
	}
	if want := "✓ Wrote the attach material for Talos 1.14 to " + out + ". Nothing was applied: " + filepath.Join(out, "STEPS.md") + " says how; read the files first.\n"; stdout != want {
		t.Errorf("stdout is not the one last line:\n%s\nwant:\n%s", stdout, want)
	}
	fi, _ := os.Stat(out)
	if fi.Mode().Perm() != 0o700 {
		t.Errorf("the output directory has mode %04o", fi.Mode().Perm())
	}
}

func TestUsageErrors(t *testing.T) {
	r := withRunner(t)
	full, _ := attachArgs(t)
	without := func(flag string) []string {
		var out []string
		for i := 0; i < len(full); i++ {
			if full[i] == flag {
				i++
				continue
			}
			out = append(out, full[i])
		}
		return out
	}
	cases := []struct {
		name string
		args []string
		code int
		says string
	}{
		{"no command", nil, 2, "Usage:"},
		{"unknown command", []string{"destroy"}, 2, "unknown command"},
		{"attach with an empty --out", append(without("--out"), "--out="), 2, "--out names no directory"},
		{"attach without a join token", without("--join-token-file"), 2, "no join token: give --join-token-file FILE"},
		{"attach with a token file and a value", append(full, "--join-token", "-"), 2, "given more than one way (--join-token-file and --join-token)"},
		{"attach with a token by value without --apply", append(without("--join-token-file"), "--join-token", "-"), 2, "taken only with --apply"},
		{"attach without a line or cluster files", without("--talos-line"), 2, "--talos-line"},
		{"attach --apply without cluster files", append(full, "--apply"), 2, "--apply and --dry-run need"},
		{"attach with an argument", append(full, "extra"), 2, "unexpected argument"},
		{"attach with an unknown line", append(without("--talos-line"), "--talos-line", "1.12"), 2, "not supported"},
		{"attach with a tag instead of a digest", append(without("--agent-image"), "--agent-image", "registry.example/minosd-agent:latest"), 1, "pinned by digest"},
		{"attach with half of the cluster files", append(full, "--kubeconfig", "../../internal/attach/testdata/hub-ca.pem"), 2, "--kube-context"},
		{"attach without the Talos context", append(full, "--kubeconfig", "kc", "--kube-context", "admin@fake", "--talosconfig", "tc", "--apply", "--yes"), 2, "--talos-context are both required"},
		{"detach without cluster files", []string{"detach", "--dry-run"}, 2, "--kubeconfig and --kube-context are both required"},
		{"detach without the Talos context", []string{"detach", "--dry-run", "--kubeconfig", "kc", "--kube-context", "admin@fake", "--talosconfig", "tc"}, 2, "--talos-context are both required"},
		{"detach with the old --talosctl", []string{"detach", "--talosctl", "talosctl"}, 2, "flag provided but not defined: -talosctl"},
		{"attach --link with a value of its own", []string{"attach", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--link", "https://hub.example/attach/minosd_attach_" + strings.Repeat("A", 43), "--hub-url", "https://x"}, 2, "--hub-url is not given with --link"},
		{"attach --link that is not a link", []string{"attach", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--link", "https://hub.example/attach/minosd_attach_short?x=1"}, 2, "is not an attach link"},
		{"attach --link with a pin of another form", []string{"attach", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--link", "https://hub.example/attach/minosd_attach_" + strings.Repeat("A", 43), "--pin", "md5//x"}, 2, "not a pin of the form"},
		{"manage without on or off", []string{"manage"}, 2, "give on or off"},
		{"manage on without an image", []string{"manage", "on", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", "kc", "--kube-context", "admin@fake"}, 2, "--agent-manage-image: the agent image must be pinned by digest"},
		{"manage off with a tag", []string{"manage", "off", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", "kc", "--kube-context", "admin@fake", "--agent-image", "registry.example/minosd-agent:latest"}, 2, "pinned by digest"},
		{"manage on without a context", []string{"manage", "on", "--cluster-id", "cl-7f7f7f7f7f7f7f7f7f7f7f7f", "--kubeconfig", "kc", "--agent-manage-image", "registry.example/minosd-agent-manage@sha256:" + strings.Repeat("a", 64)}, 2, "--kube-context are both required"},
		{"detach with an argument", []string{"detach", "now"}, 2, "unexpected argument"},
		{"detach with a cluster id not of the hub's form", []string{"detach", "--cluster-id", "../x", "--kubeconfig", "../../internal/attach/testdata/hub-ca.pem", "--kube-context", "admin@fake", "--talosconfig", "../../internal/attach/testdata/hub-ca.pem", "--talos-context", "fake"}, 2, "is not a cluster id of the hub"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, stdout, stderr := minosctl(c.args...)
			if code != c.code || !strings.Contains(stderr, c.says) {
				t.Errorf("exit %d, want %d; stderr %q, want it to say %q", code, c.code, stderr, c.says)
			}
			if strings.Contains(stdout+stderr, tokenMarker) {
				t.Error("the output carries the join token")
			}
		})
	}
	if r.calls != 0 {
		t.Errorf("%d tools were run", r.calls)
	}
}

// TestDetachSaysWhenNothingWasChanged: a detach that cannot read the
// cluster says that it changed nothing.
func TestDetachSaysWhenNothingWasChanged(t *testing.T) {
	r := withRunner(t)
	dir := t.TempDir()
	kc, tc := filepath.Join(dir, "kubeconfig"), filepath.Join(dir, "talosconfig")
	for _, p := range []string{kc, tc} {
		if err := os.WriteFile(p, []byte("fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	code, _, stderr := minosctl("detach", "--kubeconfig", kc, "--kube-context", "admin@fake", "--talosconfig", tc, "--talos-context", "fake", "--yes")
	if code != 1 || !strings.Contains(stderr, "nothing was changed") {
		t.Errorf("exit %d: %s", code, stderr)
	}
	if r.calls != 1 {
		t.Errorf("%d tools were run after the first failed", r.calls)
	}
}

func TestVersion(t *testing.T) {
	code, stdout, _ := minosctl("version")
	if code != 0 || !strings.HasPrefix(stdout, version+"\nTalos client library v1.") {
		t.Errorf("exit %d, %q", code, stdout)
	}
}

// configMarker stands in for the keys of a machine configuration, which
// passes through the command when it reads the form of the feature.
const configMarker = "MARKER-machine-configuration-secret-must-never-appear"

// scripted answers the reading commands of detach for a cluster of one
// control plane machine and one worker that is attached: the feature is on
// as attach writes it and, unless noRecord is set, the record of attach
// says that it was not in the configuration before. A detach that is not a
// dry run then has a patch to apply. It keeps every command it was given.
type scripted struct {
	t          *testing.T
	noRootCA   bool   // kube-root-ca.crt cannot be read
	version    string // of the control plane machine and of talosctl
	noRecord   bool   // the cluster was attached by hand: there is no record
	disabled   bool   // the feature reads as off once it was patched
	recordGone bool   // the record was deleted
	trying     bool   // the machine runs a change it has not kept
	// held puts one more object into the agent's namespace: a Secret of
	// someone else that carries the label attach uses, is not named by the
	// inventory, and has a finalizer. It is not attach's.
	held bool
	// heldGoing says that its delete was asked for, and namespaceGone that
	// the namespace was deleted.
	heldGoing, namespaceGone bool
	// stuck puts the agent's Secret for the hub into the namespace, and the
	// API server refuses to delete it.
	stuck bool
	// unlabelled takes the label of attach off the namespace.
	unlabelled bool
	// agentID is the --cluster-id of the agent's Deployment; none when
	// empty.
	agentID string
	// components puts attach's Role and RoleBinding into kube-system, with
	// attach's mark, until their delete is asked for (bindingGone and
	// roleGone); componentsRefused makes the API server refuse the delete
	// of the Role.
	components, componentsRefused bool
	bindingGone, roleGone         bool
	cmds                          []string
	stdins                        [][]byte
	pipes                         int
}

func (s *scripted) Pipe(context.Context, string, []string, []string) error {
	s.pipes++
	return nil
}

func (s *scripted) Run(_ context.Context, bin string, args []string, stdin []byte) ([]byte, error) {
	cmd := filepath.Base(bin) + " " + strings.Join(args, " ")
	s.cmds = append(s.cmds, cmd)
	s.stdins = append(s.stdins, stdin)
	has := func(part string) bool { return strings.Contains(cmd, part) }
	switch {
	case has("get nodes -o json"):
		return []byte(`{"items":[
			{"metadata":{"name":"cp-1","labels":{"node-role.kubernetes.io/control-plane":""}},"status":{"addresses":[{"type":"InternalIP","address":"10.6.0.2"}]}},
			{"metadata":{"name":"worker-1","labels":{}},"status":{"addresses":[{"type":"InternalIP","address":"10.6.0.3"}]}}]}`), nil
	case has("version --client --short"):
		return []byte("Talos " + s.version + "\n"), nil
	case has("--nodes 10.6.0.2 get nodename -o json"):
		return []byte(`{"node":"10.6.0.2","spec":{"nodename":"cp-1"}}`), nil
	case has("--nodes 10.6.0.2,10.6.0.3 get version -o json"):
		return []byte(`{"node":"10.6.0.2","spec":{"version":"` + s.version + `"}}` + "\n" + `{"node":"10.6.0.3","spec":{"version":"` + s.version + `"}}`), nil
	case has("--nodes 10.6.0.2 get version -o json"):
		return []byte(`{"node":"10.6.0.2","spec":{"version":"` + s.version + `"}}`), nil
	case has("--nodes 10.6.0.2 get kubernetesaccessconfig -o json"):
		if s.disabled {
			return []byte(`{"node":"10.6.0.2","spec":{"enabled":false,"allowedAPIRoles":[],"allowedKubernetesNamespaces":[]}}`), nil
		}
		return []byte(`{"node":"10.6.0.2","spec":{"enabled":true,"allowedAPIRoles":["os:admin"],"allowedKubernetesNamespaces":["minosd-system"]}}`), nil
	case has("--nodes 10.6.0.2 get machineconfig v1alpha1 -o json"):
		config := "version: v1alpha1\nmachine:\n  token: " + configMarker + "\n"
		if !s.disabled {
			config += "---\napiVersion: v1alpha1\nkind: KubeTalosAPIAccessConfig\nallowedRoles:\n  - os:admin\nallowedKubernetesNamespaces:\n  - minosd-system\n"
		}
		b, _ := json.Marshal(map[string]any{"node": "10.6.0.2", "metadata": map[string]string{"id": "v1alpha1", "type": "MachineConfigs.config.talos.dev"}, "spec": config})
		return b, nil
	case has("--nodes 10.6.0.2 patch machineconfig"):
		if s.trying {
			return nil, &attach.NotKeptError{Node: "10.6.0.2", Why: "runs a change on trial"}
		}
		s.disabled = true
		return nil, nil
	case has("kubectl "):
		return s.kubectl(cmd)
	}
	s.t.Errorf("a command the test does not expect: %s", cmd)
	return nil, os.ErrInvalid
}

// object writes an object of the agent's namespace as the API server
// returns it. What kubectl prints about objects is JSON written by
// encoding/json, here as there.
func object(apiVersion, kind, name string, more map[string]any, body map[string]any) map[string]any {
	meta := map[string]any{"name": name, "namespace": "minosd-system", "uid": "uid-" + name, "resourceVersion": "7"}
	for k, v := range more {
		meta[k] = v
	}
	o := map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}
	for k, v := range body {
		o[k] = v
	}
	return o
}

const recordJSON = `{"version":1,"machines":[{"name":"cp-1","address":"10.6.0.2","talos":"v1.14.5","prior":{"form":"absent"},"wrote":"document"}]}`

// kubectl answers for the agent's namespace: it is there with the label of
// attach until it is deleted, and holds the record and, with held, the
// Secret that does not go.
func (s *scripted) kubectl(cmd string) ([]byte, error) {
	has := func(part string) bool { return strings.Contains(cmd, part) }
	marshal := func(v any) ([]byte, error) { return json.MarshalIndent(v, "", "    ") }
	list := func(items ...any) ([]byte, error) {
		if items == nil {
			items = []any{}
		}
		return marshal(map[string]any{"apiVersion": "v1", "kind": "List", "items": items})
	}
	labels := map[string]any{"labels": map[string]string{"app.kubernetes.io/part-of": "minosd"}}
	record := object("v1", "ConfigMap", "minosd-attach-record", labels, map[string]any{"data": map[string]string{"record.json": recordJSON}})
	heldMeta := map[string]any{"labels": labels["labels"], "finalizers": []string{"example.com/theirs"}}
	if s.heldGoing {
		heldMeta["deletionTimestamp"] = "2026-11-22T10:00:00Z"
	}
	held := object("v1", "Secret", "minosd-agent-old", heldMeta, nil)
	stuck := object("v1", "Secret", "minosd-agent-link", labels, nil)
	recordThere := !s.noRecord && !s.recordGone
	inNamespace := " --namespace minosd-system"
	switch {
	case has(" get configmaps.v1. kube-root-ca.crt --namespace kube-system --ignore-not-found -o json"):
		if s.noRootCA {
			return nil, errors.New("forbidden")
		}
		return marshal(object("v1", "ConfigMap", "kube-root-ca.crt", nil, map[string]any{"data": map[string]string{"ca.crt": string(rootCA("fake"))}}))
	case has(" get namespaces.v1. minosd-system --ignore-not-found -o json"):
		if s.namespaceGone {
			return nil, nil
		}
		o := object("v1", "Namespace", "minosd-system", labels, nil)
		if s.unlabelled {
			o = object("v1", "Namespace", "minosd-system", nil, nil)
		}
		delete(o["metadata"].(map[string]any), "namespace")
		return marshal(o)
	case has(" get namespaces.v1. minosd-system --ignore-not-found -o name"):
		if s.namespaceGone {
			return nil, nil
		}
		return []byte("namespace/minosd-system\n"), nil
	case has(" api-resources "):
		return []byte("configmaps\nsecrets\n"), nil
	case has(" get configmaps" + inNamespace + " -o json"):
		if s.namespaceGone || !recordThere {
			return list()
		}
		return list(record)
	case has(" get secrets.v1." + inNamespace + " -o jsonpath={range .items[*]}{.metadata}{end}"):
		if s.held && !s.namespaceGone {
			return json.Marshal(held["metadata"])
		}
		if s.stuck && !s.namespaceGone {
			return json.Marshal(stuck["metadata"])
		}
		return nil, nil
	case s.stuck && has(" get secrets.v1. minosd-agent-link"+inNamespace+" --ignore-not-found -o jsonpath={.metadata}"):
		return json.Marshal(stuck["metadata"])
	case s.stuck && has(" delete secrets.v1. minosd-agent-link"+inNamespace+" --ignore-not-found --wait=false"):
		return nil, errors.New(`secrets "minosd-agent-link" is forbidden`)
	case has(" get secrets.v1. minosd-agent-old" + inNamespace + " --ignore-not-found -o jsonpath={.metadata}"):
		return json.Marshal(held["metadata"])
	case has(" get configmaps.v1. minosd-attach-record" + inNamespace + " --ignore-not-found -o jsonpath={.metadata}"):
		if !recordThere {
			return nil, nil
		}
		return json.Marshal(record["metadata"])
	case has(" get configmaps.v1. minosd-attach-record" + inNamespace + " --ignore-not-found -o json"):
		if !recordThere {
			return nil, nil
		}
		return marshal(record)
	case has(" delete configmaps.v1. minosd-attach-record" + inNamespace + " --ignore-not-found --wait=false"):
		s.recordGone = true
		return nil, nil
	case s.held && has(" delete secrets.v1. minosd-agent-old"+inNamespace+" --ignore-not-found --wait=false"):
		s.heldGoing = true
		return nil, nil
	case has(" delete namespaces.v1. minosd-system --ignore-not-found --wait=false"):
		s.namespaceGone = true
		return nil, nil
	case has(" get roles.v1.rbac.authorization.k8s.io,rolebindings.v1.rbac.authorization.k8s.io --namespace kube-system --field-selector metadata.name=minosd-agent-components -o json"):
		var items []map[string]any
		if s.components {
			for _, kind := range []string{"Role", "RoleBinding"} {
				if (kind == "Role" && s.roleGone) || (kind == "RoleBinding" && s.bindingGone) {
					continue
				}
				items = append(items, map[string]any{"apiVersion": "rbac.authorization.k8s.io/v1", "kind": kind,
					"metadata": map[string]any{"name": "minosd-agent-components", "namespace": "kube-system",
						"labels": map[string]any{"app.kubernetes.io/part-of": "minosd", "app.kubernetes.io/managed-by": "minosctl"}}})
			}
		}
		return marshal(map[string]any{"kind": "List", "apiVersion": "v1", "items": items})
	case has(" delete roles.v1.rbac.authorization.k8s.io minosd-agent-components --namespace kube-system --ignore-not-found --wait=false"):
		if s.componentsRefused {
			return nil, errors.New("Error from server (Forbidden): roles are forbidden")
		}
		s.roleGone = true
		return nil, nil
	case has(" delete rolebindings.v1.rbac.authorization.k8s.io minosd-agent-components --namespace kube-system --ignore-not-found --wait=false"):
		s.bindingGone = true
		return nil, nil
	case has(" get clusterroles.v1.rbac.authorization.k8s.io,clusterrolebindings.v1.rbac.authorization.k8s.io --field-selector metadata.name=minosd-agent-nodes -o json"):
		// An attach of an earlier version: no right to list Nodes.
		return list()
	case has(" get clusterroles.v1.rbac.authorization.k8s.io,clusterrolebindings.v1.rbac.authorization.k8s.io --field-selector metadata.name=minosd-agent-manage -o json"),
		has(" get roles.v1.rbac.authorization.k8s.io,rolebindings.v1.rbac.authorization.k8s.io --namespace kube-system --field-selector metadata.name=minosd-agent-manage -o json"):
		// No manage mode: nothing of it outside the namespace.
		return list()
	case has(" get endpointslices.v1.discovery.k8s.io "), has(" get ipaddresses.v1.networking.k8s.io "):
		// Nothing of Talos's Service; no Role of attach's in kube-system (an
		// attach of an earlier version).
		return list()
	case has(" get deployments.v1.apps minosd-agent" + inNamespace + " --ignore-not-found -o json"):
		if s.agentID == "" {
			return nil, nil
		}
		d := object("apps/v1", "Deployment", "minosd-agent", map[string]any{"labels": map[string]string{"app.kubernetes.io/managed-by": "minosctl"}},
			map[string]any{"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
				map[string]any{"name": "agent", "args": []string{"--hub-url=https://hub.example", "--cluster-id=" + s.agentID}}}}}}})
		return marshal(d)
	case has(" get ") && has(" --ignore-not-found "):
		// No kind of Talos, nothing Talos left.
		return nil, nil
	}
	s.t.Errorf("a command the test does not expect: %s", cmd)
	return nil, os.ErrInvalid
}

// changes returns the commands that are not plain reads.
func (s *scripted) changes() []string {
	var out []string
	for i, cmd := range s.cmds {
		read := strings.Contains(cmd, " get ") || strings.Contains(cmd, " api-resources ") || strings.HasSuffix(cmd, "version --client --short")
		if !read || s.stdins[i] != nil {
			out = append(out, cmd)
		}
	}
	return out
}

// rootCA is the bundle of one CA certificate, as kube-root-ca.crt holds it.
func rootCA(name string) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte(name)})
}

func withScript(t *testing.T, version string, noRecord bool) (*scripted, []string) {
	t.Helper()
	s := &scripted{t: t, version: version, noRecord: noRecord}
	old := newRunner
	newRunner = func() attach.Runner { return s }
	t.Cleanup(func() { newRunner = old })
	dir := t.TempDir()
	kc, tc := filepath.Join(dir, "kubeconfig"), filepath.Join(dir, "talosconfig")
	for _, p := range []string{kc, tc} {
		if err := os.WriteFile(p, []byte("fixture\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	args := []string{"detach", "--kubeconfig", kc, "--kube-context", "admin@fake", "--talosconfig", tc, "--talos-context", "fake", "--yes"}
	if !noRecord {
		// The owner's own copy of the record, as "attach --apply" wrote it.
		args = append(args, "--record-file", recordFile(t, recordJSON))
	}
	return s, args
}

// recordFile writes a record as the file attach-record.yaml holds it.
func recordFile(t *testing.T, record string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), attach.FileRecord)
	manifest := "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: minosd-attach-record\n  namespace: minosd-system\ndata:\n  record.json: |\n    " + record + "\n"
	if err := os.WriteFile(p, []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// withoutRecordFile takes --record-file and its value out of the arguments.
func withoutRecordFile(args []string) []string {
	var out []string
	for i := 0; i < len(args); i++ {
		if args[i] == "--record-file" {
			i++
			continue
		}
		out = append(out, args[i])
	}
	return out
}

// TestDetachChangesNoMachineWithoutTheRecordFile: the record in the cluster
// can be edited in the cluster. Without the owner's own copy, or with one
// that says something else, detach applies no patch, does not say
// "Detached", keeps the record and the namespace, names --record-file and
// exits with 1.
func TestDetachChangesNoMachineWithoutTheRecordFile(t *testing.T) {
	other := strings.Replace(recordJSON, `"prior":{"form":"absent"},"wrote":"document"`, `"prior":{"form":"field","enabled":false},"wrote":"document"`, 1)
	if other == recordJSON {
		t.Fatal("the other record is the same record: the test tests nothing")
	}
	cases := map[string]struct {
		file string // the record the file holds; none when empty
		says string
	}{
		"no file":                        {"", "no record file was given"},
		"a file that says another thing": {other, "says something else of this machine than the record in the cluster"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			s, args := withScript(t, "v1.14.5", false)
			args = withoutRecordFile(args)
			if c.file != "" {
				args = append(args, "--record-file", recordFile(t, c.file))
			}
			code, stdout, stderr := minosctl(append(args, "--dry-run")...)
			if code != 0 || !strings.Contains(stdout, "NOT CHANGED BACK by this command") || !strings.Contains(stdout, c.says) || !strings.Contains(stdout, "$patch: delete") {
				t.Errorf("the dry run, exit %d:\n%s\n%s", code, stdout, stderr)
			}
			code, stdout, stderr = minosctl(args...)
			if code != 1 || strings.Contains(stdout, "✓ Detached") {
				t.Fatalf("exit %d:\n%s\n%s", code, stdout, stderr)
			}
			for _, cmd := range s.changes() {
				if strings.Contains(cmd, "patch machineconfig") || strings.Contains(cmd, "minosd-attach-record") || strings.Contains(cmd, "delete namespaces") {
					t.Errorf("detach ran %s", cmd)
				}
			}
			for _, want := range []string{"was not changed back on: 10.6.0.2 (cp-1, Talos v1.14.5)", c.says, "--record-file", "minosctl detach: not finished.", "$patch: delete"} {
				if !strings.Contains(stderr, want) {
					t.Errorf("stderr does not say %q:\n%s", want, stderr)
				}
			}
			if !strings.Contains(stderr, "left the record of attach") {
				t.Errorf("what detach did is not shown when it failed:\n%s", stderr)
			}
			if !strings.HasSuffix(stderr, "✗ Failed: detach is not finished. Do what is said above, then run \"minosctl detach\" again: it goes on from what is left.\n") {
				t.Errorf("stderr does not end with the failure line:\n%s", stderr)
			}
		})
	}
}

// TestAttachSaysWhichRecordFilesToKeep: after "attach --apply" a line
// names the file this run wrote, only when it wrote one, and how detach
// takes every file of the cluster: by --cluster-id when the run wrote into
// the default directory, by --record-file otherwise.
func TestAttachSaysWhichRecordFilesToKeep(t *testing.T) {
	t.Setenv("XDG_STATE_HOME", t.TempDir())
	id := "cl-" + strings.Repeat("7f", 12)
	def, err := attach.NewOutDir(id, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other, without := t.TempDir(), t.TempDir()
	for _, d := range []string{def, other} {
		if err := os.WriteFile(filepath.Join(d, attach.FileRecord), []byte("fixture\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	byID := "\"minosctl detach --cluster-id " + id + "\" finds every attach-record.yaml in " + filepath.Dir(def) + "."
	byFile := "\"minosctl detach --record-file FILE\" needs every attach-record.yaml of this cluster."
	for _, c := range []struct{ out, want string }{
		{def, "Keep " + filepath.Join(def, attach.FileRecord) + ": " + byID},
		{other, "Keep " + filepath.Join(other, attach.FileRecord) + ": " + byFile},
		{without, "This run wrote no attach-record.yaml (no machine needed it); keep those of earlier runs: " + byFile},
	} {
		if got := keepRecordFiles(c.out, id); got != c.want {
			t.Errorf("%s:\n%s\nwant:\n%s", c.out, got, c.want)
		}
	}
}

// TestDetachTakesEveryRecordFile: --record-file is given once for every
// file attach wrote. Files that agree are put together; two that say
// different things of one machine stop detach before it asks the cluster
// anything, with the two paths and nothing the files hold.
func TestDetachTakesEveryRecordFile(t *testing.T) {
	s, args := withScript(t, "v1.14.5", false)
	code, stdout, stderr := minosctl(append(args, "--record-file", recordFile(t, recordJSON))...)
	if code != 0 || !strings.Contains(stdout, "✓ Detached") {
		t.Fatalf("two files that agree: exit %d\n%s\n%s", code, stdout, stderr)
	}

	s, args = withScript(t, "v1.14.5", false)
	other := recordFile(t, strings.Replace(recordJSON, `"prior":{"form":"absent"}`, `"prior":{"form":"field","enabled":false,"allowedRoles":["os:reader"]}`, 1))
	code, stdout, stderr = minosctl(append(args, "--record-file", other)...)
	if code != 1 || len(s.cmds) != 0 || strings.Contains(stdout, "✓ Detached") {
		t.Errorf("two files that differ: exit %d after %d commands\n%s", code, len(s.cmds), stdout)
	}
	if !strings.Contains(stderr, other) || !strings.Contains(stderr, "say different things of the machine \"cp-1\"") ||
		!strings.Contains(stderr, "minosctl detach: nothing was changed.") || strings.Contains(stderr, "os:reader") {
		t.Errorf("stderr:\n%s", stderr)
	}
}

// TestDetachRefusesARecordFileItCannotUse: a file that is given and is not
// the record is not "no file". Detach stops before it asks the cluster
// anything, and repeats nothing of what the file holds.
func TestDetachRefusesARecordFileItCannotUse(t *testing.T) {
	s, args := withScript(t, "v1.14.5", false)
	args = withoutRecordFile(args)
	wrong := filepath.Join(t.TempDir(), "talosconfig")
	if err := os.WriteFile(wrong, []byte("context: admin\nkey: "+configMarker+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{wrong, filepath.Join(t.TempDir(), "none.yaml")} {
		code, stdout, stderr := minosctl(append(args, "--record-file", file)...)
		if code != 1 || len(s.cmds) != 0 || strings.Contains(stdout, "✓ Detached") {
			t.Errorf("exit %d after %d commands:\n%s", code, len(s.cmds), stdout)
		}
		if !strings.Contains(stderr, "the record file "+file+" cannot be used") || !strings.Contains(stderr, "minosctl detach: nothing was changed.") || strings.Contains(stdout+stderr, configMarker) {
			t.Errorf("stderr:\n%s", stderr)
		}
	}
}

// TestDetachDryRunChangesNothing: with --dry-run the command lists what it
// would do and runs nothing but reads, on a cluster where the same command
// without --dry-run does change the Talos configuration.
func TestDetachDryRunChangesNothing(t *testing.T) {
	s, args := withScript(t, "v1.14.5", false)
	code, stdout, stderr := minosctl(append(args, "--dry-run")...)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, stderr)
	}
	if got := s.changes(); len(got) != 0 || s.pipes != 0 {
		t.Errorf("the dry run ran commands that are not reads: %v (pipes: %d)", got, s.pipes)
	}
	for _, want := range []string{"10.6.0.2 (cp-1, Talos v1.14.5): would put it back to what it was before attach, without a reboot",
		"before attach: not in the configuration", "Dry run: nothing was changed."} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the dry run does not say %q:\n%s", want, stdout)
		}
	}
	if len(s.cmds) < 8 {
		t.Errorf("only %d commands were run: the dry run did not read the cluster", len(s.cmds))
	}
	if strings.Contains(stdout+stderr, configMarker) {
		t.Error("the dry run printed something of the machine configuration")
	}

	// The same cluster without --dry-run: the test above would be empty if
	// there were nothing to change.
	s, args = withScript(t, "v1.14.5", false)
	code, stdout, stderr = minosctl(args...)
	if code != 0 || !strings.Contains(stdout, "✓ Detached") {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	got := s.changes()
	if len(got) != 3 || !strings.Contains(got[0], "patch machineconfig --patch @") || strings.Count(got[0], "--patch") != 1 ||
		!strings.HasSuffix(got[0], "--mode=no-reboot") || !strings.Contains(got[1], " delete configmaps.v1. minosd-attach-record --namespace minosd-system ") ||
		!strings.Contains(got[2], " delete namespaces.v1. minosd-system ") || !s.recordGone || !s.namespaceGone {
		t.Errorf("detach ran %v, want one patch that removes the document, then the removal of the record and of the namespace", got)
	}
	if strings.Contains(stdout+stderr+strings.Join(s.cmds, " "), configMarker) {
		t.Error("detach printed, or gave to a tool, something of the machine configuration")
	}
}

// TestDetachWorksOnATalosLineItWasNotTriedOn: detach does not refuse a
// Talos version outside the supported lines. It says what it could not
// verify and does its work.
func TestDetachWorksOnATalosLineItWasNotTriedOn(t *testing.T) {
	s, args := withScript(t, "v1.15.1", false)
	code, stdout, stderr := minosctl(args...)
	if code != 0 || !strings.Contains(stdout, "✓ Detached") {
		t.Fatalf("exit %d: %s\n%s", code, stderr, stdout)
	}
	if !strings.Contains(stderr, "note: 10.6.0.2 (cp-1, Talos v1.15.1): Talos v1.15.1 is not a line this minosctl was tried on (1.13 and 1.14). Not verified:") {
		t.Errorf("the command does not say what it could not verify:\n%s", stderr)
	}
	if got := s.changes(); len(got) != 3 || !s.disabled {
		t.Errorf("detach ran %v", got)
	}
}

// TestDetachSaysWhatItDidNotChangeBack: on a cluster that was attached by
// hand there is no record. The command removes what is attach's, leaves the
// Talos configuration, exits with 1 and prints how to finish by hand.
func TestDetachSaysWhatItDidNotChangeBack(t *testing.T) {
	s, args := withScript(t, "v1.14.5", true)
	code, stdout, stderr := minosctl(append(args, "--dry-run")...)
	if code != 0 || !strings.Contains(stdout, "NOT CHANGED BACK") || !strings.Contains(stdout, "No record of attach") || !strings.Contains(stdout, "$patch: delete") {
		t.Errorf("the dry run: exit %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = minosctl(args...)
	if code != 1 || strings.Contains(stdout, "✓ Detached") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	for _, want := range []string{"was not changed back on: 10.6.0.2 (cp-1, Talos v1.14.5)", "detach does not switch off what it cannot prove it switched on",
		"What could be removed is removed", "kind: KubeTalosAPIAccessConfig", "kubernetesTalosAPIAccess:"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the command does not say %q:\n%s", want, stderr)
		}
	}
	// Nothing of attach's is in the namespace, which goes; no machine is
	// touched.
	if got := s.changes(); len(got) != 1 || !s.namespaceGone || s.disabled {
		t.Errorf("ran %v", got)
	}
}

// TestDetachDuringATrySaysToWait: a machine that runs a change it has not
// kept is not patched, the record stays, and no command is printed that
// would keep the change.
func TestDetachDuringATrySaysToWait(t *testing.T) {
	s, args := withScript(t, "v1.14.5", false)
	s.trying = true
	code, stdout, stderr := minosctl(args...)
	if code != 1 || strings.Contains(stdout, "✓ Detached") || s.disabled || s.recordGone || s.namespaceGone {
		t.Errorf("exit %d, patched %v, the record gone %v, the namespace gone %v\n%s", code, s.disabled, s.recordGone, s.namespaceGone, stdout)
	}
	for _, want := range []string{"10.6.0.2 runs a change on trial. Nothing was sent to the machine", "Do not patch them by hand", "run detach again"} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the command does not say %q:\n%s", want, stderr)
		}
	}
	for _, not := range []string{"patch machineconfig", "$patch: delete"} {
		if strings.Contains(stdout+stderr, not) {
			t.Errorf("the command prints %q, which would keep the change:\n%s%s", not, stdout, stderr)
		}
	}
}

// TestDetachSaysWhatIsLeft: when an object of attach does not go, the
// command still puts the Talos configuration back, exits with 1, names the
// object and prints the commands that show what holds it and let it go.
func TestDetachSaysWhatIsLeft(t *testing.T) {
	s, args := withScript(t, "v1.14.5", false)
	s.stuck = true
	code, stdout, stderr := minosctl(append(args, "--dry-run")...)
	if code != 0 || !strings.Contains(stdout, "Would remove (created by attach, or by Talos for the agent):\n  Secret minosd-system/minosd-agent-link\n") {
		t.Errorf("the dry run: exit %d\n%s%s", code, stdout, stderr)
	}
	if got := s.changes(); len(got) != 0 {
		t.Fatalf("the dry run ran %v", got)
	}
	code, stdout, stderr = minosctl(args...)
	if code != 1 || strings.Contains(stdout, "✓ Detached") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	if !s.disabled || !s.recordGone {
		t.Errorf("the Talos configuration was not put back (%v), or the record was not removed (%v), although one object did not go:\n%s", s.disabled, s.recordGone, stdout)
	}
	for _, want := range []string{
		"still in the cluster: Secret minosd-system/minosd-agent-link",
		"not finished. Objects of attach are still in the cluster",
		" --context admin@fake get secrets.v1. minosd-agent-link --namespace minosd-system -o 'jsonpath={.metadata.deletionTimestamp} {.metadata.finalizers}'\n",
		` --context admin@fake patch secrets.v1. minosd-agent-link --namespace minosd-system --type=merge -p '{"metadata":{"finalizers":null}}'` + "\n",
		" --context admin@fake delete secrets.v1. minosd-agent-link --namespace minosd-system\n",
		"    kubectl --kubeconfig " + args[2] + " --context admin@fake get ",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the command does not say %q:\n%s", want, stderr)
		}
	}
	if s.namespaceGone {
		t.Error("the namespace was deleted with an object of attach in it")
	}
}

// TestDetachIsNotDoneWhileTheNamespaceStays: an object of someone else in
// the agent's namespace, labelled as the hub's chart labels its own, is not
// asked to go and keeps the namespace. The command removes what is
// attach's, puts the Talos configuration back, exits with 1, does not say
// "Detached", and prints why the namespace is kept and the command that
// takes attach's labels off it, with the files of this run.
func TestDetachIsNotDoneWhileTheNamespaceStays(t *testing.T) {
	s, args := withScript(t, "v1.14.5", false)
	s.held = true
	code, stdout, stderr := minosctl(append(args, "--dry-run")...)
	if code != 0 || !strings.Contains(stdout, "Not created by attach, left alone:\n  Secret minosd-system/minosd-agent-old (it carries the label app.kubernetes.io/part-of=minosd, and the attach inventory does not name it)\n") ||
		!strings.Contains(stdout, "The namespace minosd-system stays: it holds objects that attach did not create.\nWhile it stays, detach is not done") {
		t.Errorf("the dry run: exit %d\n%s%s", code, stdout, stderr)
	}
	if got := s.changes(); len(got) != 0 {
		t.Fatalf("the dry run ran %v", got)
	}
	code, stdout, stderr = minosctl(args...)
	if code != 1 || strings.Contains(stdout, "✓ Detached") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	if !s.disabled || !s.recordGone || s.heldGoing || s.namespaceGone {
		t.Errorf("the Talos configuration is back: %v; the record is gone: %v; the object of someone else was asked to go: %v; the namespace is gone: %v\n%s",
			s.disabled, s.recordGone, s.heldGoing, s.namespaceGone, stdout)
	}
	for _, cmd := range s.changes() {
		if strings.Contains(cmd, "minosd-agent-old") || (strings.Contains(cmd, " patch ") && !strings.Contains(cmd, " patch machineconfig ")) {
			t.Errorf("detach changed an object the inventory does not name: %s", cmd)
		}
	}
	for _, want := range []string{
		"the namespace minosd-system, which attach created, is kept: it holds objects that are not attach's (Secret minosd-system/minosd-agent-old (finalizers: example.com/theirs))",
		"the cluster is not as it was before attach",
		"not finished. The namespace attach created is still in the cluster.",
		"\n  kubectl --kubeconfig " + args[2] + " --context admin@fake label namespaces.v1. minosd-system app.kubernetes.io/part-of- app.kubernetes.io/managed-by-\n",
		"\n  kubectl --kubeconfig " + args[2] + " --context admin@fake label namespaces.v1. minosd-system pod-security.kubernetes.io/enforce-\n",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the command does not say %q:\n%s", want, stderr)
		}
	}
}

// TestDetachInANamespaceThatIsNotAttachs: the namespace is there without
// the label of attach. The command changes nothing, also not the Talos
// configuration the record in it speaks of, exits with 1 and names the way
// out with the files of this run.
func TestDetachInANamespaceThatIsNotAttachs(t *testing.T) {
	s, args := withScript(t, "v1.14.5", false)
	s.unlabelled, s.held = true, true
	code, stdout, stderr := minosctl(append(args, "--dry-run")...)
	if code != 0 || !strings.Contains(stdout, "THE NAMESPACE minosd-system IS NOT ATTACH'S") || strings.Contains(stdout, "would put it back") {
		t.Errorf("the dry run: exit %d\n%s%s", code, stdout, stderr)
	}
	code, stdout, stderr = minosctl(args...)
	if code != 1 || strings.Contains(stdout, "✓ Detached") {
		t.Errorf("exit %d\n%s", code, stdout)
	}
	if got := s.changes(); len(got) != 0 || s.disabled || s.recordGone || s.heldGoing || s.namespaceGone {
		t.Errorf("detach changed a cluster whose namespace is not attach's: %v", got)
	}
	for _, want := range []string{
		"does not carry the label app.kubernetes.io/part-of=minosd",
		"minosctl detach: nothing was changed.",
		"  kubectl --kubeconfig " + args[2] + " --context admin@fake label namespaces.v1. minosd-system app.kubernetes.io/part-of=minosd\n",
		"kind: KubeTalosAPIAccessConfig",
	} {
		if !strings.Contains(stderr, want) {
			t.Errorf("the command does not say %q:\n%s", want, stderr)
		}
	}
}

// TestAttachRefusesAClusterIDNotOfTheHubsForm: a name or any other string
// in --cluster-id is refused before a tool is run or a file is read, and
// the message says the form and where the id is found.
func TestAttachRefusesAClusterIDNotOfTheHubsForm(t *testing.T) {
	for _, id := range []string{"test12", "c-1", "CL-" + strings.Repeat("7f", 12), "cl-" + strings.Repeat("7f", 11)} {
		r := withRunner(t)
		args, out := attachArgs(t)
		args[2] = id
		args = append(args, "--kubeconfig", "kc", "--kube-context", "admin@fake", "--talosconfig", "tc", "--talos-context", "fake", "--apply", "--yes")
		code, _, stderr := minosctl(args...)
		if code != 2 {
			t.Errorf("%q: exit %d, want 2: %s", id, code, stderr)
		}
		if r.calls != 0 {
			t.Errorf("%q: %d tools were run", id, r.calls)
		}
		for _, want := range []string{strconv.Quote(id), `"cl-" followed by 24 lower-case hexadecimal digits`, "console", "/api/v1alpha1/clusters"} {
			if !strings.Contains(stderr, want) {
				t.Errorf("%q: the message does not say %s: %s", id, want, stderr)
			}
		}
		if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%q: %s was made (%v)", id, out, err)
		}
	}
}

// `--cluster-id "$ID"` with ID unset asks for a check and names no
// cluster: detach refuses it, as attach and manage do, and does not go on
// as if the flag were not there.
func TestDetachRefusesAnEmptyClusterID(t *testing.T) {
	s, args := withScript(t, "v1.14.7", false)
	code, _, errOut := minosctl(append(args, "--cluster-id", "")...)
	if code != 2 || !strings.Contains(errOut, "is not a cluster id of the hub") || len(s.changes()) != 0 {
		t.Errorf("exit %d, changes %v: %s", code, s.changes(), errOut)
	}
}
