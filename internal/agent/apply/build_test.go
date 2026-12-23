package apply

import (
	"bytes"
	"encoding/base64"
	"fmt"
	"maps"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config"
	"github.com/siderolabs/talos/pkg/machinery/config/configpatcher"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"
	"github.com/siderolabs/talos/pkg/machinery/constants"

	"github.com/minosfleet/minosd/internal/agent/compare"
	"github.com/minosfleet/minosd/internal/agent/livelist"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/link/linkclient"
	"github.com/minosfleet/minosd/internal/talostest"
)

var contracts = map[string]*config.VersionContract{
	"1.13": config.TalosVersion1_13,
	"1.14": config.TalosVersion1_14,
}

var tags = map[string]string{"1.13": "v1.13.12", "1.14": "v1.14.5"}

// node is a generated machine configuration of a line, with a patch of the
// owner's own on top.
func node(t *testing.T, line string, mt machine.Type, own string) []byte {
	t.Helper()
	in, err := talostest.NewInput("minosd-apply", "https://10.255.0.1:6443", constants.DefaultKubernetesVersion, contracts[line])
	if err != nil {
		t.Fatal(err)
	}
	p, err := in.Config(mt)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := p.EncodeBytes()
	if err != nil {
		t.Fatal(err)
	}
	if own == "" {
		return raw
	}
	return patched(t, raw, own)
}

func patched(t *testing.T, raw []byte, patch string) []byte {
	t.Helper()
	p, err := configpatcher.LoadPatch([]byte(patch))
	if err != nil {
		t.Fatal(err)
	}
	o, err := configpatcher.Apply(configpatcher.WithBytes(raw), []configpatcher.Patch{p})
	if err != nil {
		t.Fatal(err)
	}
	b, err := o.Bytes()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func leaves(t *testing.T, text string) []intent.Leaf {
	t.Helper()
	l, err := intent.Leaves(text)
	if err != nil {
		t.Fatalf("the intent is refused by the hub's checks: %q", text)
	}
	return l
}

// labels is the harmless intent of each line: a node label, in the
// document the line keeps labels in.
var labels = map[string]string{
	"1.13": "machine:\n  nodeLabels:\n    minosd.io/apply-test: \"1\"\n",
	"1.14": "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/apply-test: \"1\"\n",
}

// cutFor is the intent the stand trial takes a worker off its network
// with: on its one physical link, still by DHCP, the two halves of its own
// /24 routed through an address of that /24 that no machine holds. Each
// half is more specific than the link's own route, so every answer the
// worker sends, to the control plane and to the host alike, goes to a
// gateway that never answers. (A static address with DHCP off, tried
// first, did not cut a 1.13 worker within the gates' time: the engine
// confirmed it.)
func cutFor(worker netip.Addr) string {
	b := worker.As4()
	net := fmt.Sprintf("%d.%d.%d", b[0], b[1], b[2])
	return fmt.Sprintf(`machine:
  network:
    interfaces:
      - deviceSelector:
          physical: true
        dhcp: true
        routes:
          - network: %[1]s.0/25
            gateway: %[1]s.250
          - network: %[1]s.128/25
            gateway: %[1]s.250
`, net)
}

// cutByAddress is the intent the end-to-end stand run (internal/attach,
// standapply_test.go) cuts the worker off with through the API: the stand
// trial's two routes, on the link of the worker's hardware address only. A
// control plane has no such link: the patch changes its configuration and
// nothing it does, and it is confirmed; the worker is cut off and its try
// window takes it back.
func cutByAddress(worker netip.Addr, mac string) string {
	b := worker.As4()
	net := fmt.Sprintf("%d.%d.%d", b[0], b[1], b[2])
	return fmt.Sprintf(`machine:
  network:
    interfaces:
      - deviceSelector:
          hardwareAddr: %[2]s
        dhcp: true
        routes:
          - network: %[1]s.0/25
            gateway: %[1]s.250
          - network: %[1]s.128/25
            gateway: %[1]s.250
`, net, mac)
}

// The end-to-end run's breaking intent passes every check of Build on both
// kinds of machine and both lines: what stops it is the gates alone.
func TestTheEndToEndBreakingIntentIsBuilt(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			if _, why := Build(node(t, line, mt, ""), tags[line], leaves(t, cutByAddress(netip.MustParseAddr("10.99.0.3"), "52:54:00:12:34:56")), livelist.Words); why != "" {
				t.Errorf("%s %s: refused: %s", line, mt, why)
			}
		}
	}
}

// The stand trial's breaking intent passes every check of Build: what
// stops it on a stand is the gates alone.
func TestTheStandsBreakingIntentIsBuilt(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		if _, why := Build(node(t, line, machine.TypeWorker, ""), tags[line], leaves(t, cutFor(netip.MustParseAddr("10.99.0.3"))), livelist.Words); why != "" {
			t.Errorf("%s: the cut is refused: %s", line, why)
		}
	}
}

func TestBuildAppliesTheIntentAndKeepsTheRest(t *testing.T) {
	for _, line := range []string{"1.13", "1.14"} {
		for _, mt := range []machine.Type{machine.TypeControlPlane, machine.TypeWorker} {
			raw := node(t, line, mt, "")
			l := leaves(t, labels[line])
			out, why := Build(raw, tags[line], l, nil)
			if why != "" {
				t.Fatalf("%s %s: refused: %s", line, mt, why)
			}
			before, _ := loadQuiet(raw)
			after, _ := loadQuiet(out)
			fb, _ := flatten(before)
			fa, _ := flatten(after)
			ch := changes(fb, fa)
			if len(ch) != 1 || !strings.HasSuffix(ch[0], "minosd.io/apply-test") {
				t.Errorf("%s %s: the result changes %q, want the one label", line, mt, ch)
			}
			// What is built is met: built again, nothing changes.
			if _, why := Build(out, tags[line], l, nil); why != ReasonNoChange {
				t.Errorf("%s %s: the result built again gives %q, want %q", line, mt, why, ReasonNoChange)
			}
		}
	}
}

func TestBuildRefuses(t *testing.T) {
	cases := []struct {
		name, line, own, intent string
		controlPlane            bool
		widenRegistries         bool
		tag                     string
		raw                     func([]byte) []byte
		leaf                    *intent.Leaf
		want                    Reason
	}{
		{name: "a line before 1.13", line: "1.13", tag: "v1.12.9", intent: labels["1.13"], want: ReasonLine},
		{name: "a line after 1.14", line: "1.14", tag: "v1.15.0", intent: labels["1.14"], want: ReasonLine},
		{name: "a version that is no Talos version", line: "1.14", tag: "1.14.5", intent: labels["1.14"], want: ReasonLine},
		{name: "what the machine meets already", line: "1.13", own: labels["1.13"], intent: labels["1.13"], want: ReasonNoChange},
		{name: "the legacy labels on 1.14", line: "1.14", intent: labels["1.13"], want: ReasonInvalid},
		// Talos changes machine.env only at boot: applied for the next
		// boot on 1.14, refused on 1.13.
		{name: "machine.env on 1.14", line: "1.14", leaf: legacyLeaf([]string{"machine", "env", "MINOSD_TEST"}, "1"), want: ""},
		{name: "machine.env on 1.13", line: "1.13", leaf: legacyLeaf([]string{"machine", "env", "MINOSD_TEST"}, "1"), want: ReasonNotLive},
		{name: "machine.files", line: "1.14", leaf: legacyLeaf([]string{"machine", "files"},
			[]any{map[string]any{"path": "/var/minosd-test", "op": "create", "content": "x", "permissions": 0o644}}), want: ""},
		{name: "machine.install", line: "1.13", intent: "machine:\n  install:\n    wipe: true\n", want: ""},
		{name: "etcd's arguments", line: "1.13", controlPlane: true, intent: "cluster:\n  etcd:\n    extraArgs:\n      log-level: info\n", want: ""},
		{name: "the cluster's network", line: "1.13", intent: "cluster:\n  network:\n    dnsDomain: other.local\n", want: ReasonNotLive},
		{name: "the cluster's name", line: "1.13", intent: "cluster:\n  clusterName: other\n", want: ReasonNotLive},
		{name: "the agent's own access", line: "1.13", intent: "machine:\n  features:\n    kubernetesTalosAPIAccess:\n      enabled: false\n", want: ReasonNotLive},
		{name: "another 1.14 document", line: "1.14", intent: "apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  v: \"2\"\n", want: ""},
		{name: "a 1.13 document", line: "1.13", intent: "apiVersion: v1alpha1\nkind: TimeSyncConfig\nenabled: false\n", want: ""},
		{name: "the marker in the machine's text", line: "1.13", intent: labels["1.13"], own: "machine:\n  nodeAnnotations:\n    note: REDACTED\n", want: ReasonRedaction},
		{name: "the marker in a value of bytes", line: "1.13", intent: labels["1.13"],
			own: "machine:\n  nodeAnnotations:\n    note: " + base64.StdEncoding.EncodeToString([]byte("..REDACTED..")) + "\n", want: ReasonRedaction},
		// The machine's own marker, even where the intent writes over it.
		{name: "the marker under the intent's path", line: "1.13", intent: labels["1.13"],
			own: "machine:\n  nodeLabels:\n    minosd.io/apply-test: REDACTED\n", want: ReasonRedaction},
		{name: "the marker set by the intent", line: "1.13", intent: "machine:\n  nodeLabels:\n    minosd.io/apply-test: REDACTED\n", want: ReasonRedaction},
		{name: "a configuration the machinery cannot read", line: "1.13", intent: labels["1.13"],
			raw: func([]byte) []byte { return []byte("version: v1alpha1\nmachine:\n  notAField: 1\n") }, want: ReasonUnreadable},
		{name: "a secret changed through an allowed field", line: "1.13",
			leaf:            legacyLeaf([]string{"machine", "registries", "config", "example.com", "auth", "password"}, "hunter2"),
			widenRegistries: true, want: ReasonSecret},
		{name: "a taint on a control plane on 1.13", line: "1.13", controlPlane: true, intent: "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n", want: ""},
		{name: "a taint on a control plane on 1.14", line: "1.14", controlPlane: true, intent: "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/t: v:NoSchedule\n", want: ""},
		// Talos writes a worker's Node with the kubelet's credentials,
		// which may not change taints: the update fails whole.
		{name: "a taint on a worker on 1.13", line: "1.13", intent: "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n", want: ReasonWorkerTaint},
		{name: "a taint on a worker on 1.14", line: "1.14", intent: "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/t: v:NoSchedule\n", want: ReasonWorkerTaint},
		{name: "a taint of no value on a worker", line: "1.14", intent: "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/t: NoSchedule\n", want: ReasonWorkerTaint},
		// Talos takes "join" and an empty type for a worker's: only a
		// type it takes for a control plane's may set a taint.
		{name: "a taint on a worker of the old type join", line: "1.13", intent: "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n",
			raw: setType("join"), want: ReasonWorkerTaint},
		{name: "a taint on a worker of an empty type", line: "1.13", intent: "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n",
			raw: setType(""), want: ReasonWorkerTaint},
		{name: "a taint on an init machine", line: "1.13", controlPlane: true, intent: "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n",
			raw: setType("init"), want: ""},
		{name: "a worker's taint changed", line: "1.13", own: "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n",
			intent: "machine:\n  nodeTaints:\n    minosd.io/t: v:NoExecute\n", want: ReasonWorkerTaint},
		{name: "a label beside a worker's taint it keeps", line: "1.13", own: "machine:\n  nodeTaints:\n    minosd.io/t: v:NoSchedule\n",
			intent: labels["1.13"], want: ""},
		{name: "a worker's taint removed", line: "1.14", own: "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/t: v:NoSchedule\n",
			intent: "apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/t:\n    $patch: delete\n", want: ""},
		// A new document whose only field Talos's encoder leaves out shows
		// nothing but its identity: added like any other document.
		{name: "a new route of an empty metric on 1.14", line: "1.14", intent: "apiVersion: v1alpha1\nkind: BlackholeRouteConfig\nname: 10.96.0.0/12\nmetric: 0\n", want: ""},
		{name: "a new route of an empty metric on 1.13", line: "1.13", intent: "apiVersion: v1alpha1\nkind: BlackholeRouteConfig\nname: 10.96.0.0/12\nmetric: 0\n", want: ""},
		{name: "a new kernel module of no parameters on 1.14", line: "1.14", intent: "apiVersion: v1alpha1\nkind: KernelModuleConfig\nname: nbd\nparameters: []\n", want: ""},
		{name: "a time sync of a zero timeout on 1.13", line: "1.13", intent: "apiVersion: v1alpha1\nkind: TimeSyncConfig\nbootTimeout: 0s\n", want: ""},
		// Two parts each refused alone and valid together (the stand's
		// apply matrix): a host name with auto turned off.
		{name: "a host name with auto off on 1.14", line: "1.14", intent: "apiVersion: v1alpha1\nkind: HostnameConfig\nauto: off\nhostname: worker-1\n", want: ""},
		{name: "a firewall rule on 1.14", line: "1.14", intent: "apiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: r\nportSelector:\n  ports:\n    - 9999\n  protocol: tcp\ningress:\n  - subnet: 10.0.0.0/24\n", want: ""},
		{name: "a firewall rule on 1.13", line: "1.13", intent: "apiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: r\nportSelector:\n  ports:\n    - 9999\n  protocol: tcp\ningress:\n  - subnet: 10.0.0.0/24\n", want: ""},
		{name: "a node config onto a 1.14 machine without one", line: "1.14", raw: dropDocument("KubeNodeConfig"), intent: "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  team: x\n", want: ""},
		{name: "a CRI fragment on 1.13", line: "1.13", intent: "apiVersion: v1alpha1\nkind: CRICustomizationConfig\nname: spegel\ncontent: |\n  [plugins.\"io.containerd.cri.v1.images\"]\n    discard_unpacked_layers = false\n", want: ReasonInvalid},
		{name: "a CRI fragment on 1.14", line: "1.14", intent: "apiVersion: v1alpha1\nkind: CRICustomizationConfig\nname: spegel\ncontent: |\n  [plugins.\"io.containerd.cri.v1.images\"]\n    discard_unpacked_layers = false\n", want: ""},
		{name: "the legacy annotations on 1.14", line: "1.14", intent: "machine:\n  nodeAnnotations:\n    a: b\n", want: ReasonInvalid},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			mt := machine.TypeWorker
			if c.controlPlane {
				mt = machine.TypeControlPlane
			}
			raw := node(t, c.line, mt, c.own)
			if c.raw != nil {
				raw = c.raw(raw)
			}
			tag := c.tag
			if tag == "" {
				tag = tags[c.line]
			}
			var l []intent.Leaf
			if c.leaf != nil {
				l = []intent.Leaf{*c.leaf}
			} else {
				l = leaves(t, c.intent)
			}
			if c.widenRegistries {
				// The backstop behind the lists: registry credentials
				// let through by a wider list are still refused.
				widen(t, f(legacy, "machine", "registries"))
				unrefuse(t, f(legacy, "machine", "registries", "config"))
			}
			out, why := Build(raw, tag, l, livelist.Words)
			if why != c.want {
				t.Errorf("Build gives %q, want %q", why, c.want)
			}
			if why != "" && out != nil {
				t.Error("a refusal returned a configuration")
			}
		})
	}
}

// legacyLeaf is a leaf of the machine configuration made by hand, past the
// hub's checks.
func legacyLeaf(names []string, v any) *intent.Leaf {
	return &intent.Leaf{Path: intent.Path{Path: strings.Join(names, ".")}, Names: names, Value: v,
		Identity: map[string]string{"version": "v1alpha1"}}
}

// A change of an argument that would cut the owner or the agent off, or
// break the cluster's identity, is refused for each such argument, of each
// component: set, and removed.
func TestBuildRefusesWhatLocksOut(t *testing.T) {
	raw := node(t, "1.13", machine.TypeControlPlane, "")
	for _, x := range lockOut {
		comp, flag := x.path[1], x.path[3]
		// Made by hand: the hub's own checks refuse some of these names
		// already, and the engine must refuse each on its own.
		l := []intent.Leaf{*legacyLeaf(x.path, "x")}
		if _, why := Build(raw, "v1.13.12", l, nil); why != ReasonLocksOut {
			t.Errorf("%s %s: Build gives %q, want %q", comp, flag, why, ReasonLocksOut)
		}
		// Already set by the owner: changing it is refused too.
		own := patched(t, raw, "cluster:\n  "+comp+":\n    extraArgs:\n      "+flag+": \"y\"\n")
		if _, why := Build(own, "v1.13.12", l, nil); why != ReasonLocksOut {
			t.Errorf("%s %s over the owner's value: Build gives %q, want %q", comp, flag, why, ReasonLocksOut)
		}
	}
	if len(lockOut) != 12 {
		t.Errorf("%d arguments lock out; the list was read with twelve", len(lockOut))
	}
	// Another argument of the same component is the owner's to set.
	if _, why := Build(raw, "v1.13.12", leaves(t, "cluster:\n  apiServer:\n    extraArgs:\n      v: \"2\"\n"), nil); why != "" {
		t.Errorf("an ordinary argument of the API server is refused: %s", why)
	}
}

// The check that the result meets the intent is its own: with a
// comparison that never finds the result met, Build refuses.
func TestBuildRefusesAResultTheComparisonDoesNotMeet(t *testing.T) {
	raw := node(t, "1.13", machine.TypeWorker, "")
	calls := 0
	saved := judge
	judge = func(raw []byte, tag string, l []intent.Leaf) (out []linkclient.PathResult, err error) {
		calls++
		out, err = saved(raw, tag, l)
		if calls == 2 {
			for i := range out {
				out[i].State = linkclient.Differs
			}
		}
		return out, err
	}
	defer func() { judge = saved }()
	if _, why := Build(raw, "v1.13.12", leaves(t, labels["1.13"]), nil); why != ReasonNotMatched {
		t.Errorf("Build gives %q, want %q", why, ReasonNotMatched)
	}
}

func TestMarkerFormsFindTheMarkerInsideBase64(t *testing.T) {
	for pad := range 3 {
		for tail := range 3 {
			v := append(append(bytes.Repeat([]byte{'x'}, pad), marker...), bytes.Repeat([]byte{'y'}, tail)...)
			for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding} {
				s := enc.EncodeToString(v)
				if !holdsMarker([]byte("key: " + s + "\n")) {
					t.Errorf("the marker after %d bytes and before %d is not found in %q", pad, tail, s)
				}
			}
		}
	}
	if holdsMarker([]byte("key: " + base64.StdEncoding.EncodeToString([]byte("REDACTEX")) + "\n")) {
		t.Error("a value that is not the marker is taken for it")
	}
}

// sameSecrets sees a secret changed, added and removed, and lets a change
// of anything else pass.
func TestSameSecrets(t *testing.T) {
	raw := node(t, "1.13", machine.TypeControlPlane, "")
	for _, c := range []struct {
		patch string
		same  bool
	}{
		{"machine:\n  nodeLabels:\n    a: b\n", true},
		{"machine:\n  token: abcdef.0123456789abcdef\n", false},
		{"cluster:\n  secretboxEncryptionSecret: c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0c2VjcmV0MTI=\n", false},
		{"machine:\n  registries:\n    config:\n      example.com:\n        auth:\n          password: hunter2\n", false},
	} {
		out := patched(t, raw, c.patch)
		b, _ := loadQuiet(raw)
		a, _ := loadQuiet(out)
		fb, _ := flatten(b)
		fa, _ := flatten(a)
		got, err := sameSecrets(b, a, fb, fa)
		if err != nil || got != c.same {
			t.Errorf("%q: sameSecrets = %v, %v; want %v", c.patch, got, err, c.same)
		}
		// Removed: the same pair the other way round.
		if got, _ := sameSecrets(a, b, fa, fb); got != c.same {
			t.Errorf("%q, the other way round: sameSecrets = %v; want %v", c.patch, got, c.same)
		}
	}
}

func TestSameConfigIsParsed(t *testing.T) {
	raw := node(t, "1.14", machine.TypeWorker, "")
	p, _ := loadQuiet(raw)
	again, err := p.EncodeBytes()
	if err != nil {
		t.Fatal(err)
	}
	if !sameConfig(raw, again) {
		t.Error("a configuration encoded again is not the same")
	}
	if sameConfig(raw, patched(t, raw, labels["1.14"])) {
		t.Error("a changed configuration is the same")
	}
	if sameConfig(raw, nil) || sameConfig(raw, []byte("not: [a config")) {
		t.Error("a configuration equals one that cannot be read")
	}
}

// The decoded check finds the marker inside a value of bytes, which a
// configuration writes as base64, and nothing in a clean configuration.
func TestLeafHoldsMarker(t *testing.T) {
	clean := node(t, "1.13", machine.TypeWorker, "")
	p, _ := loadQuiet(clean)
	if leafHoldsMarker(p) {
		t.Error("a clean configuration holds the marker")
	}
	enc := base64.StdEncoding.EncodeToString([]byte("..." + marker + "..."))
	p, _ = loadQuiet(patched(t, clean, "machine:\n  nodeAnnotations:\n    note: "+enc+"\n"))
	if !leafHoldsMarker(p) {
		t.Error("the marker inside a base64 value is not found")
	}
	p, _ = loadQuiet(patched(t, clean, "machine:\n  nodeAnnotations:\n    note: x-"+marker+"-x\n"))
	if !leafHoldsMarker(p) {
		t.Error("the marker in a value is not found")
	}
}

// Every argument Talos denies is refused, set and over the owner's value,
// with its own reason; on 1.14 also tls-min-version and
// authentication-config.
func TestBuildRefusesWhatTalosDenies(t *testing.T) {
	for _, x := range lines["1.13"].denied {
		mt := machine.TypeControlPlane
		if x.path[1] == "kubelet" {
			mt = machine.TypeWorker
		}
		raw := node(t, "1.13", mt, "")
		l := []intent.Leaf{*legacyLeaf(x.path, "x")}
		if _, why := Build(raw, "v1.13.12", l, nil); why != ReasonDeniedByTalos {
			t.Errorf("%s: Build gives %q, want %q", strings.Join(x.path, "."), why, ReasonDeniedByTalos)
		}
	}
	want := map[string]int{"1.13": 32, "1.14": 34}
	for line, n := range want {
		if got := len(lines[line].denied); got != n {
			t.Errorf("%s denies %d arguments; the sources read deny %d", line, got, n)
		}
	}
	for _, flag := range []string{"tls-min-version", "authentication-config"} {
		p := []string{"cluster", "apiServer", "extraArgs", flag}
		if !lines["1.14"].deniedBy(legacy, p) || lines["1.13"].deniedBy(legacy, p) {
			t.Errorf("%s is denied on 1.14 only", flag)
		}
	}
}

// Where Talos's own sources of the versions read are in the module cache,
// the names denied there are the names denied here.
func TestTheDeniedArgumentsAreTalossOwn(t *testing.T) {
	out, err := exec.Command("go", "env", "GOMODCACHE").Output()
	if err != nil {
		t.Fatal(err)
	}
	cache := strings.TrimSpace(string(out))
	files := map[string][]string{
		"1.13": {"talos@v1.13.12/internal/app/machined/pkg/controllers/k8s/control_plane_static_pod.go", "talos@v1.13.12/internal/app/machined/pkg/controllers/k8s/kubelet_spec.go"},
		"1.14": {"talos@v1.14.5/internal/app/machined/pkg/controllers/k8s/control_plane_final.go", "talos@v1.14.5/internal/app/machined/pkg/controllers/k8s/kubelet_spec.go"},
	}
	re := regexp.MustCompile(`"([a-z0-9-]+)"\]?\s*[:=]\s*argsbuilder\.MergeDenied`)
	checked := 0
	for line, fs := range files {
		theirs := map[string]bool{}
		missing := false
		for _, f := range fs {
			b, err := os.ReadFile(filepath.Join(cache, "github.com/siderolabs", f))
			if err != nil {
				missing = true
				break
			}
			for _, m := range re.FindAllStringSubmatch(string(b), -1) {
				theirs[m[1]] = true
			}
		}
		if missing {
			t.Logf("%s: Talos's sources are not in the module cache; not compared", line)
			continue
		}
		checked++
		ours := map[string]bool{}
		for _, flags := range talosDenied[line] {
			for _, fl := range flags {
				ours[fl] = true
			}
		}
		if !maps.Equal(ours, theirs) {
			t.Errorf("%s: Talos denies %v, the engine %v", line, slices.Sorted(maps.Keys(theirs)), slices.Sorted(maps.Keys(ours)))
		}
	}
	t.Logf("%d of 2 lines compared with Talos's sources", checked)
}

// dropDocument takes the documents of a kind out of a machine's
// configuration: a machine that has none of them.
func dropDocument(kind string) func([]byte) []byte {
	return func(b []byte) []byte {
		var out []string
		for _, d := range strings.Split(string(b), "\n---\n") {
			if !strings.Contains(d, "kind: "+kind+"\n") {
				out = append(out, d)
			}
		}
		return []byte(strings.Join(out, "\n---\n"))
	}
}

// The fields of the owner's free text are applied like any other, with
// their warnings acknowledged, on both lines, the code a machine runs
// included (static pods, manifests, files, extension services); on 1.13
// those Talos changes only at boot are refused.
func TestTheOwnersTextIsApplied(t *testing.T) {
	legacyTexts := map[string]string{
		"machine.files":       "machine:\n  files:\n    - content: x\n      path: /var/minosd-test\n      op: create\n      permissions: 420\n",
		"machine.env":         "machine:\n  env:\n    MINOSD_TEST: \"1\"\n",
		"machine.pods":        "machine:\n  pods:\n    - apiVersion: v1\n      kind: Pod\n      metadata: {name: minosd-test}\n      spec: {containers: [{name: c, image: registry.example/c:1}]}\n",
		"a registry's TLS":    "machine:\n  registries:\n    config:\n      r.example:\n        tls:\n          insecureSkipVerify: true\n",
		"a registry's auth":   "machine:\n  registries:\n    config:\n      r.example:\n        auth:\n          username: u\n",
		"machine.logging":     "machine:\n  logging:\n    destinations:\n      - endpoint: udp://u:p@127.0.0.1:12345/\n        format: json_lines\n",
		"credential provider": "machine:\n  kubelet:\n    credentialProviderConfig:\n      apiVersion: kubelet.config.k8s.io/v1\n      kind: CredentialProviderConfig\n      providers: []\n",
		"kubelet extraConfig": "machine:\n  kubelet:\n    extraConfig:\n      maxPods: 150\n",
		"runtime spec":        "machine:\n  baseRuntimeSpecOverrides:\n    process:\n      noNewPrivileges: true\n",
		"inline manifests":    "cluster:\n  inlineManifests:\n    - name: m\n      contents: \"apiVersion: v1\\nkind: Namespace\\nmetadata: {name: m}\\n\"\n",
		"extra manifests":     "cluster:\n  extraManifests: [\"https://u:p@x.example/m.yaml\"]\n",
		"manifest headers":    "cluster:\n  extraManifestHeaders:\n    Authorization: Bearer x\n",
		"API server env":      "cluster:\n  apiServer:\n    env:\n      X: y\n",
		"controller env":      "cluster:\n  controllerManager:\n    env:\n      X: y\n",
		"scheduler env":       "cluster:\n  scheduler:\n    env:\n      X: y\n",
		"scheduler config":    "cluster:\n  scheduler:\n    config:\n      apiVersion: kubescheduler.config.k8s.io/v1\n      kind: KubeSchedulerConfiguration\n",
		"authorization":       "cluster:\n  apiServer:\n    authorizationConfig:\n      - type: Node\n        name: node\n",
	}
	documents := map[string]string{
		"ExtensionServiceConfig":       "apiVersion: v1alpha1\nkind: ExtensionServiceConfig\nname: tailscale\nenvironment: [TS_AUTHKEY=x]\n",
		"KubeStaticPodConfig":          "apiVersion: v1alpha1\nkind: KubeStaticPodConfig\nname: p\npod:\n  apiVersion: v1\n  kind: Pod\n  metadata: {name: p}\n",
		"EtcFileConfig":                "apiVersion: v1alpha1\nkind: EtcFileConfig\nname: app.conf\ncontents: x\n",
		"RegistryTLSConfig":            "apiVersion: v1alpha1\nkind: RegistryTLSConfig\nname: r.example\ninsecureSkipVerify: true\n",
		"EnvironmentConfig":            "apiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n  X: y\n",
		"CRIBaseRuntimeSpecConfig":     "apiVersion: v1alpha1\nkind: CRIBaseRuntimeSpecConfig\noverrides:\n  process: {noNewPrivileges: true}\n",
		"KubeCredentialProviderConfig": "apiVersion: v1alpha1\nkind: KubeCredentialProviderConfig\nconfiguration:\n  apiVersion: kubelet.config.k8s.io/v1\n  kind: CredentialProviderConfig\n",
		"KubeInlineManifestConfig":     "apiVersion: v1alpha1\nkind: KubeInlineManifestConfig\nname: m\nmanifest: \"apiVersion: v1\\nkind: Namespace\\nmetadata: {name: m}\\n\"\n",
		"KubeExternalManifestConfig":   "apiVersion: v1alpha1\nkind: KubeExternalManifestConfig\nname: m\nurl: https://x.example/m.yaml\nheaders:\n  Authorization: Bearer x\n",
		"KubeAPIServerConfig env":      "apiVersion: v1alpha1\nkind: KubeAPIServerConfig\nenv:\n  X: y\n",
		"KubeControllerManagerConfig":  "apiVersion: v1alpha1\nkind: KubeControllerManagerConfig\nenv:\n  X: y\n",
		"KubeSchedulerConfig env":      "apiVersion: v1alpha1\nkind: KubeSchedulerConfig\nenv:\n  X: y\n",
		"KubeSchedulerConfig config":   "apiVersion: v1alpha1\nkind: KubeSchedulerConfig\nconfig:\n  apiVersion: kubescheduler.config.k8s.io/v1\n  kind: KubeSchedulerConfiguration\n",
		"KubeletConfig config":         "apiVersion: v1alpha1\nkind: KubeletConfig\nconfig:\n  maxPods: 150\n",
	}
	// Talos 1.14 refuses these v1alpha1 fields beside the documents that
	// replace them: the build is invalid before the list is read, and the
	// documents are refused as not live above.
	movedIn114 := map[string]bool{"API server env": true, "controller env": true, "scheduler env": true, "scheduler config": true,
		"kubelet extraConfig": true, "credential provider": true, "authorization": true}
	// run builds text on a machine whose configuration was made with the
	// contract of one line and that runs the Talos of another.
	run := func(name, contract, line, text string, want Reason) {
		t.Run(contract+" on "+line+" "+name, func(t *testing.T) {
			mt := machine.TypeWorker
			// The cluster's parts and the documents (several hold a
			// control-plane component's settings) on a control plane.
			if strings.HasPrefix(text, "cluster:") || strings.HasPrefix(text, "apiVersion:") {
				mt = machine.TypeControlPlane
			}
			if _, why := Build(node(t, contract, mt, ""), tags[line], leaves(t, text), livelist.Words); why != want {
				t.Errorf("Build gives %q, want %q", why, want)
			}
		})
	}
	// The headers manifests are fetched with: where credentials live.
	codeOfTheHub := map[string]bool{"manifest headers": true}
	// The comparison patches the intent on the built result again, and
	// Talos appends a list's elements a second time: the result reads
	// invalid, and nothing is changed.
	appended := map[string]bool{"inline manifests": true}
	// Talos 1.13 changes these only at boot.
	bootOnly113 := map[string]bool{"machine.files": true, "machine.env": true, "runtime spec": true}
	// legacyWant is what a legacy field builds to on a machine of a line.
	legacyWant := func(name, contract, line string) Reason {
		switch {
		case codeOfTheHub[name]:
			return ReasonNotLive
		case appended[name]:
			return ReasonNotMatched
		case line == "1.13" && bootOnly113[name]:
			return ReasonNotLive
		case contract == "1.14" && movedIn114[name]:
			return ReasonInvalid
		}
		return ""
	}
	for _, line := range []string{"1.13", "1.14"} {
		for name, text := range legacyTexts {
			run(name, line, line, text, legacyWant(name, line, line))
		}
	}
	// A machine upgraded to 1.14 that keeps the configuration of the 1.13
	// contract.
	for name, text := range legacyTexts {
		run(name, "1.13", "1.14", text, legacyWant(name, "1.13", "1.14"))
	}
	for name, text := range documents {
		var want Reason
		switch {
		case name == "KubeExternalManifestConfig":
			// Refused by the rule on its headers: the document is valid
			// as a whole, though each of its fields alone is not.
			want = ReasonNotLive
		case codeOfTheHub[name]:
			want = ReasonNotLive
		}
		run(name, "1.14", "1.14", text, want)
	}
}

// Any CRI fragment Talos accepts is applied on 1.14, and restarts
// containerd, which the request must say.
func TestBuildAppliesAnyFragment(t *testing.T) {
	doc := func(content string) string {
		return "apiVersion: v1alpha1\nkind: CRICustomizationConfig\nname: spegel\ncontent: |\n" + indented(content)
	}
	raw := node(t, "1.14", machine.TypeWorker, "")
	for name, content := range map[string]string{
		"reviewed keys":      "[plugins.\"io.containerd.cri.v1.images\"]\n  discard_unpacked_layers = false\n",
		"a sandbox image":    "[plugins.\"io.containerd.cri.v1.images\".pinned_images]\n  sandbox = \"registry.example/pause:1\"\n",
		"a stream processor": "[stream_processors.\"io.example\"]\n  path = \"/usr/bin/x\"\n",
	} {
		if _, why := Build(raw, tags["1.14"], leaves(t, doc(content)), []livelist.Word{livelist.RestartsContainerd}); why != "" {
			t.Errorf("%s, acknowledged: Build gives %q", name, why)
		}
		if _, why := Build(raw, tags["1.14"], leaves(t, doc(content)), nil); why != ReasonNotAcknowledged {
			t.Errorf("%s, not acknowledged: Build gives %q", name, why)
		}
	}
}

func indented(s string) string {
	lines := strings.Split(strings.TrimSuffix(s, "\n"), "\n")
	for i := range lines {
		lines[i] = "  " + lines[i]
	}
	return strings.Join(lines, "\n") + "\n"
}

// setType gives a configuration the machine type typ, as an older
// configuration may hold it.
func setType(typ string) func([]byte) []byte {
	return func(raw []byte) []byte {
		re := regexp.MustCompile(`(?m)^(\s+)type: (worker|controlplane)\b.*$`)
		if !re.Match(raw) {
			panic("setType: no machine type to replace")
		}
		return re.ReplaceAll(raw, []byte(`${1}type: "`+typ+`"`))
	}
}

// The fields the page on limits says an intent of patches cannot set: the
// apply is refused on a machine without the value, and a machine that holds
// it reads invalid, as Talos takes the patch once and not twice.
func TestAnIntentOfPatchesCannotSetTheseFields(t *testing.T) {
	for name, c := range map[string]struct{ line, text string }{
		"inline manifests":        {"1.14", "cluster:\n  inlineManifests:\n    - name: m\n      contents: \"apiVersion: v1\\nkind: Namespace\\nmetadata: {name: m}\\n\"\n"},
		"a volume's keys":         {"1.14", "apiVersion: v1alpha1\nkind: VolumeConfig\nname: STATE\nencryption:\n  provider: luks2\n  keys:\n    - slot: 0\n      nodeID: {}\n"},
		"the state's keys":        {"1.13", "machine:\n  systemDiskEncryption:\n    state:\n      provider: luks2\n      keys:\n        - slot: 0\n          nodeID: {}\n"},
		"the ephemeral's keys":    {"1.13", "machine:\n  systemDiskEncryption:\n    ephemeral:\n      provider: luks2\n      keys:\n        - slot: 0\n          nodeID: {}\n"},
		"the install disk's size": {"1.13", "machine:\n  install:\n    diskSelector:\n      size: \">= 100GB\"\n"},
	} {
		if _, why := Build(node(t, c.line, machine.TypeControlPlane, ""), tags[c.line], leaves(t, c.text), livelist.Words); why == "" || why == ReasonNoChange {
			t.Errorf("%s: the apply is not refused: %q", name, why)
		} else {
			t.Logf("%s: %s", name, why)
		}
		got, err := compare.Machine(node(t, c.line, machine.TypeControlPlane, c.text), tags[c.line], leaves(t, c.text))
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(got, func(r linkclient.PathResult) bool { return r.State == linkclient.Invalid }) {
			t.Errorf("%s: a machine that holds the value reads %+v", name, got)
		}
	}
}
