package compare

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	cfgdoc "github.com/siderolabs/talos/pkg/machinery/config/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/encoder"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"
	"go.yaml.in/yaml/v3"
	"google.golang.org/protobuf/proto"

	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/link/linkv1alpha1"
	"github.com/minosfleet/minosd/internal/talostest"
)

var contracts = map[string]*config.VersionContract{
	"1.13": config.TalosVersion1_13,
	"1.14": config.TalosVersion1_14,
}

var tags = map[string]string{"1.13": "v1.13.12", "1.14": "v1.14.5"}

// node is a generated machine configuration of a line, with a patch of
// the node's own on top (what an owner set by hand).
func node(t *testing.T, line string, mt machine.Type, own string) []byte {
	t.Helper()
	in, err := talostest.NewInput("minosd-compare", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, contracts[line])
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(mt)
	if err != nil {
		t.Fatal(err)
	}
	var cfg config.Provider = p
	if own != "" {
		patch, err := configpatcher.LoadPatch([]byte(own))
		if err != nil {
			t.Fatal(err)
		}
		if cfg, err = apply(cfg, patch); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := cfg.EncodeBytes(encoder.WithComments(encoder.CommentsDisabled))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func leaves(t *testing.T, text string) []intent.Leaf {
	t.Helper()
	l, err := intent.Leaves(text)
	if err != nil {
		paths, refused := intent.Check(text)
		t.Fatalf("the intent is refused: %v %v", paths, refused)
	}
	return l
}

type want struct {
	path  string
	state linkclient.PathState
	msg   string
}

func check(t *testing.T, got []linkclient.PathResult, wants []want) {
	t.Helper()
	if len(got) != len(wants) {
		t.Fatalf("got %d results, want %d: %+v", len(got), len(wants), got)
	}
	for i, w := range wants {
		g := got[i]
		if g.Document+" "+g.Path != w.path || g.State != w.state || (w.msg != "" && g.Message != w.msg) || (w.msg == "" && g.Message != "" && w.state != linkclient.Invalid) {
			t.Errorf("result %d: got %s %s %s %q; want %s %s %q", i, g.Document, g.Path, g.State, g.Message, w.path, w.state, w.msg)
		}
	}
}

// The rules of the comparison on generated machines of both lines: a value
// that is there matches, another value differs, a field the machine lacks
// is absent (an explicit default too), a list is judged by whether the
// intent's elements are in it, never by merging it again.
func TestTheStatesOfAMachine(t *testing.T) {
	own := "machine:\n  certSANs:\n    - a.example\n    - b.example\n  install:\n    disk: /dev/sda\n  sysctls:\n    vm.max_map_count: \"262144\"\n"
	text := `machine:
  certSANs:
    - b.example
  install:
    disk: /dev/sda
  sysctls:
    vm.max_map_count: "262144"
    net.core.somaxconn: 4096
cluster:
  allowSchedulingOnControlPlanes: false
`
	other := `machine:
  certSANs:
    - c.example
  install:
    disk: /dev/sdb
  sysctls:
    vm.max_map_count: 1
`
	for _, line := range []string{"1.13", "1.14"} {
		t.Run(line, func(t *testing.T) {
			raw := node(t, line, machine.TypeWorker, own)
			got, err := Machine(raw, tags[line], leaves(t, text))
			if err != nil {
				t.Fatal(err)
			}
			// An explicit default is absent on 1.13; on 1.14 a document
			// of its own holds the field, and the v1alpha1 one is refused.
			scheduling := want{path: "v1alpha1 cluster.allowSchedulingOnControlPlanes", state: linkclient.Absent}
			if line == "1.14" {
				scheduling = want{path: "v1alpha1 cluster.allowSchedulingOnControlPlanes", state: linkclient.Invalid,
					msg: "the patched configuration fails Talos validation at cluster.allowSchedulingOnControlPlanes"}
			}
			check(t, got, []want{
				{path: "v1alpha1 machine.certSANs", state: linkclient.Matches},
				{path: "v1alpha1 machine.install.disk", state: linkclient.Matches},
				{path: `v1alpha1 machine.sysctls."vm.max_map_count"`, state: linkclient.Matches},
				{path: `v1alpha1 machine.sysctls."net.core.somaxconn"`, state: linkclient.Absent},
				scheduling,
			})
			got, err = Machine(raw, tags[line], leaves(t, other))
			if err != nil {
				t.Fatal(err)
			}
			check(t, got, []want{
				{path: "v1alpha1 machine.certSANs", state: linkclient.Differs},
				{path: "v1alpha1 machine.install.disk", state: linkclient.Differs},
				{path: `v1alpha1 machine.sysctls."vm.max_map_count"`, state: linkclient.Differs},
			})
		})
	}
}

// A document kind is judged by the machine's line, not by the agent's
// machinery: SysctlConfig is loaded by this build and is unknown to 1.13.
func TestAKindTheMachinesLineDoesNotKnow(t *testing.T) {
	text := "apiVersion: v1alpha1\nkind: SysctlConfig\nparams:\n  net.core.somaxconn: \"4096\"\n"
	got, err := Machine(node(t, "1.13", machine.TypeWorker, ""), "v1.13.12", leaves(t, text))
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []want{{path: `SysctlConfig params."net.core.somaxconn"`, state: linkclient.Invalid,
		msg: "the machine's Talos 1.13 does not know the document kind SysctlConfig"}})
	got, err = Machine(node(t, "1.14", machine.TypeWorker, ""), "v1.14.5", leaves(t, text))
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []want{{path: `SysctlConfig params."net.core.somaxconn"`, state: linkclient.Absent}})
}

// Talos 1.14 refuses a v1alpha1 field that one of its documents replaces:
// the part is invalid, its message names the field and nothing else, and
// the other parts are judged as they are.
func TestAPartTheMachineWouldRefuse(t *testing.T) {
	raw := node(t, "1.14", machine.TypeControlPlane, "machine:\n  install:\n    disk: /dev/sda\n")
	if !strings.Contains(string(raw), "kind: KubeNodeConfig") {
		t.Skip("the 1.14 contract of this machinery generates no KubeNodeConfig")
	}
	text := "machine:\n  nodeLabels:\n    minosd.io/test: \"yes\"\n  install:\n    disk: /dev/sda\n"
	got, err := Machine(raw, "v1.14.5", leaves(t, text))
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []want{
		{path: `v1alpha1 machine.nodeLabels."minosd.io/test"`, state: linkclient.Invalid, msg: "the patched configuration fails Talos validation at machine.nodeLabels"},
		{path: "v1alpha1 machine.install.disk", state: linkclient.Matches},
	})
}

// Two parts that Talos takes only together: a host name set where the
// machine has its host name made (HostnameConfig's auto and hostname are
// exclusive). Each alone is refused; the text, which turns auto off and
// sets the name, is valid, and Talos takes it. The parts are judged by
// their values, not as invalid, in either order.
func TestPartsValidOnlyTogether(t *testing.T) {
	raw := node(t, "1.14", machine.TypeWorker, "")
	if !strings.Contains(string(raw), "kind: HostnameConfig") {
		t.Fatal("the 1.14 contract of this machinery generates no HostnameConfig: the test would prove nothing")
	}
	for _, text := range []string{
		"apiVersion: v1alpha1\nkind: HostnameConfig\nauto: off\nhostname: worker-1\n",
		"apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: worker-1\nauto: off\n",
	} {
		got, err := Machine(raw, "v1.14.5", leaves(t, text))
		if err != nil {
			t.Fatal(err)
		}
		var wants []want
		for _, l := range leaves(t, text) {
			w := want{path: l.Document + " " + l.Path.Path, state: linkclient.Differs}
			if l.Path.Path == "hostname" {
				w.state = linkclient.Absent
			}
			wants = append(wants, w)
		}
		check(t, got, wants)
	}
	// Still invalid when the whole is: a name beside a stable name.
	got, err := Machine(raw, "v1.14.5", leaves(t, "apiVersion: v1alpha1\nkind: HostnameConfig\nhostname: worker-1\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].State != linkclient.Invalid {
		t.Errorf("a name beside a stable name: %+v, want invalid", got)
	}
}

// A machine that cannot be judged gets no report: a version that is not
// one, a line older than the table, a configuration that is not one.
func TestWhatCannotBeDecided(t *testing.T) {
	l := leaves(t, "machine:\n  install:\n    disk: /dev/sda\n")
	raw := node(t, "1.14", machine.TypeWorker, "")
	for name, c := range map[string]struct {
		raw []byte
		tag string
	}{
		"no version":    {raw, ""},
		"not a version": {raw, "1.14.5"},
		"an old line":   {raw, "v1.12.9"},
		"a newer line":  {raw, "v1.15.0"},
		"a new major":   {raw, "v2.0.0"},
		"not a config":  {[]byte("machine: [\n"), "v1.14.5"},
	} {
		if got, err := Machine(c.raw, c.tag, l); err == nil {
			t.Errorf("%s: compared: %+v", name, got)
		}
	}
	if _, err := Machine(raw, "v1.14.5", nil); err == nil {
		t.Error("an intent without paths was compared")
	}
}

// The leak probe, on what goes on the wire: every value
// the redaction changes on the machine, and a marker planted in every
// string the owner set by hand, is searched in the encoded reports of many
// intents, including ones that touch the places of those values. None may
// be there.
func TestNoValueOfTheMachineLeavesInAReport(t *testing.T) {
	own := `machine:
  nodeLabels:
    minosd.io/probe: MARKER-LABEL-7f3a
  kubelet:
    extraArgs:
      node-ip: MARKER-ARG-1c9e
  certSANs:
    - marker-san-5d2b.example
  sysctls:
    kernel.domainname: MARKER-SYSCTL-88aa
  install:
    image: registry.example/marker-image-3b1f:v1
`
	markers := []string{"MARKER-LABEL-7f3a", "MARKER-ARG-1c9e", "marker-san-5d2b", "MARKER-SYSCTL-88aa", "marker-image-3b1f"}
	intents := []string{
		"machine:\n  nodeLabels:\n    minosd.io/probe: other\n",
		"machine:\n  kubelet:\n    extraArgs:\n      node-ip: 10.0.0.1\n",
		"machine:\n  certSANs:\n    - other.example\n",
		"machine:\n  sysctls:\n    kernel.domainname: other\n",
		"machine:\n  install:\n    image: registry.example/other:v1\n",
		"machine:\n  network:\n    hostname: other\n",
		"cluster:\n  clusterName: other\n  network:\n    dnsDomain: other.local\n",
		"apiVersion: v1alpha1\nkind: SysctlConfig\nparams:\n  kernel.domainname: other\n",
		"apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/probe: other\n",
		"apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  node-ip: 10.0.0.2\n",
	}
	for _, line := range []string{"1.13", "1.14"} {
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			raw := node(t, line, mt, ownFor(line, own))
			secrets := secretValues(t, raw)
			if mt == machine.TypeControlPlane && len(secrets) < 5 {
				t.Fatalf("%s %s: only %d values are redacted; the probe would prove little", line, mt, len(secrets))
			}
			for _, m := range markers {
				if line == "1.13" && !bytes.Contains(raw, []byte(m)) {
					t.Fatalf("%s: the marker %s was not planted", line, m)
				}
			}
			ran := 0
			defer func() {
				if ran != len(intents) {
					t.Errorf("%s %s: %d of %d intents of the probe were compared", line, mt, ran, len(intents))
				}
			}()
			for _, text := range intents {
				l, err := intent.Leaves(text)
				if err != nil {
					t.Errorf("an intent of the probe is refused: %q", text)
					continue
				}
				ran++
				got, err := Machine(raw, tags[line], l)
				if err != nil {
					t.Fatalf("%s %s: %q: %v", line, mt, text, err)
				}
				wire := encoded(t, got)
				for _, s := range secrets {
					if bytes.Contains(wire, []byte(s.value)) {
						t.Errorf("%s %s: the value at %s left in a report of %q", line, mt, s.path, text)
					}
				}
				for _, m := range markers {
					if bytes.Contains(wire, []byte(m)) {
						t.Errorf("%s %s: the marker %s left in a report of %q", line, mt, m, text)
					}
				}
			}
		}
	}
}

// ownFor is the owner's hand-set values for a line: on 1.14 the kubelet's
// arguments and the labels live in their own documents.
func ownFor(line, own string) string {
	if line == "1.13" {
		return own
	}
	return strings.Replace(strings.Replace(own, "  nodeLabels:\n    minosd.io/probe: MARKER-LABEL-7f3a\n", "", 1),
		"  kubelet:\n    extraArgs:\n      node-ip: MARKER-ARG-1c9e\n", "", 1) +
		"---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/probe: MARKER-LABEL-7f3a\n" +
		"---\napiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  node-ip: MARKER-ARG-1c9e\n"
}

// encoded is what the link would carry for the results.
func encoded(t *testing.T, got []linkclient.PathResult) []byte {
	t.Helper()
	req := &linkv1alpha1.IntentReportRequest{Epoch: 1, Stream: "s", Machine: "10.0.0.1", IntentVersion: 1,
		IntentDigest: "sha256:" + strings.Repeat("0", 64), TalosVersion: "v1.14.5"}
	for _, p := range got {
		req.Paths = append(req.Paths, &linkv1alpha1.IntentPathResult{Document: p.Document, Path: p.Path,
			State: linkv1alpha1.IntentPathState(p.State), Message: p.Message})
	}
	b, err := proto.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	return append(b, []byte(fmt.Sprintf("%+v", got))...)
}

type secret struct{ path, value string }

// secretValues are the leaves of a configuration whose value the
// machinery's redaction changes, paired leaf by leaf (values of eight
// bytes or more, as in the trial).
func secretValues(t *testing.T, raw []byte) []secret {
	t.Helper()
	cfg, err := configloader.NewFromBytes(raw, configloader.WithNoValidation())
	if err != nil {
		t.Fatal(err)
	}
	red := cfg.RedactSecrets("REDACTED")
	od, rd := cfg.Documents(), red.Documents()
	if len(od) != len(rd) {
		t.Fatal("the redaction changed the number of documents")
	}
	var out []secret
	for i := range od {
		a, b := encodeAny(t, od[i]), encodeAny(t, rd[i])
		pair(a, b, od[i].Kind(), &out)
	}
	return out
}

func encodeAny(t *testing.T, d cfgdoc.Document) any {
	t.Helper()
	m, err := encode(d)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func pair(a, b any, path string, out *[]secret) {
	switch at := a.(type) {
	case map[string]any:
		bt, _ := b.(map[string]any)
		for k := range at {
			pair(at[k], bt[k], path+"."+k, out)
		}
	case []any:
		bt, _ := b.([]any)
		for i := range at {
			if i < len(bt) {
				pair(at[i], bt[i], fmt.Sprintf("%s[%d]", path, i), out)
			}
		}
	case string:
		if bs, _ := b.(string); bs != at && len(at) >= 8 {
			*out = append(*out, secret{path, at})
		}
	}
}

// The rules of holding a list, a map and a scalar.
func TestHolds(t *testing.T) {
	y := func(s string) any {
		var v any
		if err := yaml.Unmarshal([]byte(s), &v); err != nil {
			t.Fatal(err)
		}
		return v
	}
	for _, c := range []struct {
		have, want string
		ok         bool
	}{
		{"[a, b]", "[b]", true},
		{"[a, b]", "[b, a]", true},
		{"[a, b]", "[c]", false},
		{"[a]", "[a, a]", true},
		{"a", "[a]", false},
		{"[{interface: eth0, mtu: 9000, dhcp: true}]", "[{interface: eth0, mtu: 9000}]", true},
		{"[{interface: eth0, mtu: 1500}]", "[{interface: eth0, mtu: 9000}]", false},
		{"{a: 1}", "{}", true},
		{"x", "{}", false},
		{"\"4096\"", "\"4096\"", true},
		{"\"4096\"", "4096", false},
		{"true", "true", true},
	} {
		if got := holds(y(c.have), y(c.want)); got != c.ok {
			t.Errorf("holds(%s, %s) = %v, want %v", c.have, c.want, got, c.ok)
		}
	}
}

// The comparison runs on the redacted copy: a leaf on a path Talos redacts
// that carries the machine's true value is never found to match. The hub
// refuses such an intent; this leaf is built by hand to prove where the
// comparison looks.
func TestTheComparisonSeesOnlyTheRedactedCopy(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		raw := node(t, line, machine.TypeWorker, "")
		token := ""
		for _, s := range secretValues(t, raw) {
			if s.path == "v1alpha1.machine.token" {
				token = s.value
			}
		}
		if len(token) < 8 {
			t.Fatalf("%s: the generated machine has no token", line)
		}
		l := intent.Leaf{Path: intent.Path{Document: "v1alpha1", Path: "machine.token"}, Names: []string{"machine", "token"},
			Value: token, Identity: map[string]string{}}
		got, err := Machine(raw, tags[line], []intent.Leaf{l})
		if err != nil {
			t.Fatal(err)
		}
		if got[0].State == linkclient.Matches {
			t.Errorf("%s: the machine's own token matches: the comparison saw the unredacted configuration", line)
		}
	}
}

// What changes nothing on the machine matches, whatever the value: an
// empty text over a field the machine has, which the merge leaves as it is. A map entry the machine
// lacks is added by Talos's patcher even with an empty value, so it is
// absent, never matches.
func TestWhatChangesNothingMatches(t *testing.T) {
	got, err := Machine(node(t, "1.14", machine.TypeWorker, "machine:\n  install:\n    disk: /dev/sda\n"), "v1.14.5",
		leaves(t, "machine:\n  install:\n    disk: \"\"\n  sysctls:\n    vm.review: \"\"\ncluster:\n  proxy:\n    extraArgs:\n      review-flag: \"\"\n"))
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []want{
		{path: "v1alpha1 machine.install.disk", state: linkclient.Matches},
		{path: `v1alpha1 machine.sysctls."vm.review"`, state: linkclient.Absent},
		{path: "v1alpha1 cluster.proxy.extraArgs.review-flag", state: linkclient.Absent},
	})
}

// The machine's own problems are not the intent's: a 1.14 worker that sets
// its labels in v1alpha1 beside a KubeNodeConfig is refused by Talos's
// conflict check, which only the patcher's load runs; an intent that does
// not touch the labels is still judged.
func TestTheMachinesOwnProblemsAreNotTheIntents(t *testing.T) {
	raw := node(t, "1.14", machine.TypeWorker, "machine:\n  nodeLabels:\n    own.io/x: y\n")
	got, err := Machine(raw, "v1.14.5", leaves(t, "machine:\n  sysctls:\n    vm.x: \"1\"\n---\napiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  a.io/b: c\n"))
	if err != nil {
		t.Fatal(err)
	}
	check(t, got, []want{
		{path: `v1alpha1 machine.sysctls."vm.x"`, state: linkclient.Absent},
		{path: `KubeNodeConfig labels."a.io/b"`, state: linkclient.Absent},
	})
}
