package allowlist

import (
	"crypto/sha256"
	"fmt"
	"net/netip"
	"reflect"
	"strings"
	"testing"
	"time"
)

type inner struct {
	Text string         `yaml:"text"`
	Skip string         `yaml:"-"`
	Tags map[string]int `yaml:"tags,omitempty"`
	Self *inner         `yaml:"self,omitempty"`
}

type meta struct {
	Kind string `yaml:"kind"`
}

type doc struct {
	meta    `yaml:",inline"`
	On      bool            `yaml:"on"`
	Count   *uint32         `yaml:"count,omitempty"`
	Wait    time.Duration   `yaml:"wait,omitempty"`
	Addr    netip.Addr      `yaml:"addr,omitempty"`
	Blob    []byte          `yaml:"blob,omitempty"`
	Free    map[string]any  `yaml:"free,omitempty"`
	Items   []inner         `yaml:"items,omitempty"`
	ByName  map[string]bool `yaml:"byName,omitempty"`
	Untaged string
	hidden  string
}

func paths(t *testing.T, typ reflect.Type) map[string]Shape {
	t.Helper()
	leaves, err := TypeLeaves(typ)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]Shape{}
	for _, l := range leaves {
		out[l.Path] = l.Shape
	}
	return out
}

func TestTypeLeaves(t *testing.T) {
	got := paths(t, reflect.TypeFor[*doc]())
	want := map[string]Shape{
		"kind": ShapeString, "on": ShapeBool, "count": ShapeUint, "wait": ShapeDuration, "addr": ShapeCustom,
		"blob": ShapeBytes, "free{}": ShapeAny, "free{}~key": ShapeMapKey,
		"items[].text": ShapeString, "items[].tags{}": ShapeInt, "items[].tags{}~key": ShapeMapKey,
		"items[].self": ShapeRecursive,
		"byName{}":     ShapeBool, "byName{}~key": ShapeMapKey, "untaged": ShapeString,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("leaves:\n got %v\nwant %v", got, want)
	}
}

func TestTypeLeavesRefusesKindsWithoutRule(t *testing.T) {
	type bad struct {
		C chan int `yaml:"c"`
	}
	if _, err := TypeLeaves(reflect.TypeFor[bad]()); err == nil {
		t.Fatal("a channel field was walked without an error")
	}
}

// Every leaf the value walk reports is a leaf of the type walk, with the
// same shape: a list made from the types fits the values.
func TestWalkValueAgreesWithTypeLeaves(t *testing.T) {
	n := uint32(3)
	d := &doc{
		meta: meta{Kind: "K"}, Count: &n, Wait: time.Second, Addr: netip.MustParseAddr("10.0.0.1"), Blob: []byte("b"),
		Free:   map[string]any{"z": 1, "a": []any{"x"}},
		Items:  []inner{{Text: "t", Tags: map[string]int{"k": 1}, Self: &inner{Text: "deep"}}, {}},
		ByName: map[string]bool{"b": true, "a": false},
	}
	want := paths(t, reflect.TypeFor[*doc]())
	var got []string
	err := WalkValue(reflect.ValueOf(d), func(l ValueLeaf) {
		if s, ok := want[l.Template]; !ok || s != l.Shape {
			t.Errorf("value leaf %s (%s) is not a leaf of the type", l.Template, l.Shape)
		}
		got = append(got, l.Template)
	})
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := "kind on count wait addr blob free{} free{} items[].text items[].tags{} items[].self items[].text byName{} byName{} untaged"
	if strings.Join(got, " ") != wantOrder {
		t.Fatalf("order:\n got %s\nwant %s", strings.Join(got, " "), wantOrder)
	}
}

func TestClassify(t *testing.T) {
	reviewed := Reviewed{{"K", "name"}: FormatName}
	cases := []struct {
		leaf   TypeLeaf
		class  Class
		format Format
	}{
		{TypeLeaf{"on", ShapeBool, "bool"}, Clear, FormatBool},
		{TypeLeaf{"n", ShapeUint, "uint32"}, Clear, FormatUint},
		{TypeLeaf{"mode", ShapeEnum, "nethelpers.BondMode"}, Clear, FormatEnum},
		{TypeLeaf{"a", ShapeCustom, "meta.Addr"}, Clear, FormatAddr},
		{TypeLeaf{"u", ShapeCustom, "meta.URL"}, Digest, ""},
		{TypeLeaf{"name", ShapeString, "string"}, Clear, FormatName},
		{TypeLeaf{"other", ShapeString, "string"}, Digest, ""},
		{TypeLeaf{"free{}", ShapeAny, "interface {}"}, Digest, ""},
		{TypeLeaf{"m{}~key", ShapeMapKey, "string"}, Digest, ""},
		{TypeLeaf{"b", ShapeBytes, "[]uint8"}, Digest, ""},
	}
	for _, c := range cases {
		e, err := Classify("K", c.leaf, reviewed)
		if err != nil {
			t.Fatalf("%s: %v", c.leaf.Path, err)
		}
		if e.Class != c.class || e.Format != c.format {
			t.Errorf("%s: %s %q, want %s %q", c.leaf.Path, e.Class, e.Format, c.class, c.format)
		}
	}
}

// The generator must stop at what nobody has classified.
func TestClassifyRefuses(t *testing.T) {
	if _, err := Classify("K", TypeLeaf{"x", ShapeCustom, "future.NewType"}, nil); err == nil {
		t.Error("an unknown self-writing type was classified")
	}
	if _, err := Classify("K", TypeLeaf{"x", Shape("new"), "T"}, nil); err == nil {
		t.Error("an unknown shape was classified")
	}
	if _, err := Classify("K", TypeLeaf{"on", ShapeBool, "bool"}, Reviewed{{"K", "on"}: FormatName}); err == nil {
		t.Error("a reviewed string entry on a boolean was accepted")
	}
}

func TestStringForms(t *testing.T) {
	cases := []struct {
		f    Format
		ok   []string
		fail []string
	}{
		{FormatName, []string{"eth0", "data", "docker.io", "nvidia_uvm"}, []string{"", "Eth0", "a b", "-a", "a/b", strings.Repeat("a", 64), "pass:word"}},
		{FormatKeyword, []string{"controlplane", "nftables", "RBAC"}, []string{"", "hunter2", "Controlplane", "worker "}},
		{FormatVersion, []string{"v1.14.5", "1.37.1", "v1.15.0-beta.0", "v1.15.0-alpha.2-37-g0123abcd", "v1.14.5-dirty"},
			[]string{"", "v1", "latest", "1.2.3; rm", "v1.2.3 ", "v1.2.3-OwnerText", "v1.2.3+OwnerText", "v1.2.3-beta.0.OwnerText"}},
		{FormatImage, []string{"ghcr.io/siderolabs/kubelet:v1.37.1", "registry.k8s.io/pause:3.10", "localhost:5000/a/b@sha256:" + strings.Repeat("a", 64)},
			[]string{"", "busybox", "user:pass@host/img", "ghcr.io/A/b", "https://ghcr.io/a/b", "ghcr.io/a b", "word"}},
		{FormatIP, []string{"10.0.0.1", "fd00::1"}, []string{"", "10.0.0", "host", "10.0.0.1/24", "fe80::1%eth0"}},
		{FormatCIDR, []string{"10.244.0.0/16", "fd00::/64"}, []string{"", "10.0.0.1", "!10.0.0.0/8", "a/b"}},
		{FormatHostname, []string{"cp-1", "a", "10a", "1.example.com", "node-17.example.com", strings.Repeat("a", 63), longHost(253)},
			[]string{"", "CP-1", "Cp-1", "cp_1", "cp 1", "cp-1.", ".cp-1", "-a", "a-", "a..b", "a.-b", strings.Repeat("a", 64), longHost(254),
				"a/b", "user:pass", "a=b", "x\n", "\u00e9t\u00e9", "-----BEGIN",
				// The form of an address: it could name another machine.
				"10", "10.0.0.2", "192.168.1.10", "10.1", "cp-1.10"}},
		{FormatKernelParam, []string{"net.core.somaxconn", "net.ipv4.conf.eth0/100.rp_filter", "vm.nr_hugepages", "kernel.sched-x", "devices.system.cpu.cpu0.cpufreq.scaling_governor", "bus.pci.devices.0000:00:1f.2.power.control", strings.Repeat("a", 253)},
			[]string{"", "Net.core", "net core", "net..core", ".net", "net.", "net/", "a=b", "net.core.x=1", "https://example.com", "user:pass@host", "a\nb", "-----BEGIN", "LS0tLS1CRUdJTi", "a+b", "a%2f", "\u00e9t\u00e9", strings.Repeat("a", 254)}},
		{FormatRegistryHost, []string{"*", "docker.io", "registry.k8s.io", "ghcr.io", "registry:5000", "mirror.example.com:443", "localhost"},
			[]string{"", "**", "*.io", "Docker.io", "docker.io/library", "https://docker.io", "user:pass@docker.io", "docker.io:", "docker.io:0", "docker.io:65536", "docker.io:050", "docker.io:1:2", "10.0.0.1", "10.0.0.1:5000", "a b", "-----BEGIN"}},
		{FormatKind, []string{"KubeletConfig", "HostnameConfig"}, []string{"", "a b", "a.b", "1a", "v1alpha1", "kubeletconfig", "OwnerSecretToken1234567890abcdefXYZ"}},
		{FormatAPIVersion, []string{"v1alpha1"}, []string{"", "v1alpha2", "V1alpha1", "v1alpha1 ", "OwnerSecretToken1234567890abcdefXYZ"}},
	}
	for _, c := range cases {
		for _, s := range c.ok {
			if _, ok := Render(c.f, ShapeString, reflect.ValueOf(s)); !ok {
				t.Errorf("%s refuses %q", c.f, s)
			}
		}
		for _, s := range c.fail {
			if _, ok := Render(c.f, ShapeString, reflect.ValueOf(s)); ok {
				t.Errorf("%s accepts %q", c.f, s)
			}
		}
	}
}

// longHost returns a host name of n characters (n >= 63) in labels of at
// most 63.
func longHost(n int) string {
	var b strings.Builder
	for b.Len() < n {
		if b.Len() > 0 {
			b.WriteByte('.')
		}
		b.WriteString(strings.Repeat("h", min(63, n-b.Len())))
	}
	return b.String()
}

// A form is tied to the shape it was listed for: a string is never rendered
// by a rule for numbers or typed addresses, whatever it holds.
func TestRenderHoldsShapeAndForm(t *testing.T) {
	text := reflect.ValueOf("10.0.0.1")
	for _, f := range []Format{FormatBool, FormatInt, FormatUint, FormatFloat, FormatDuration, FormatEnum, FormatAddr, FormatPrefix, FormatAddrPort, FormatMAC, FormatPortRange, FormatSize, Format("unknown"), ""} {
		for _, shape := range []Shape{ShapeString, ShapeCustom, ShapeEnum, ShapeAny, ShapeBytes} {
			if s, ok := Render(f, shape, text); ok {
				t.Errorf("form %q with shape %s rendered a string as %q", f, shape, s)
			}
		}
	}
	if _, ok := Render(FormatName, ShapeString, reflect.ValueOf(strings.Repeat("a", MaxClear+1))); ok {
		t.Error("a text longer than MaxClear was rendered")
	}
	if s, ok := Render(FormatAddr, ShapeCustom, reflect.ValueOf(netip.MustParseAddr("10.0.0.1"))); !ok || s != "10.0.0.1" {
		t.Errorf("a typed address: %q %v", s, ok)
	}
	if s, ok := Render(FormatDuration, ShapeDuration, reflect.ValueOf(90*time.Second)); !ok || s != "1m30s" {
		t.Errorf("a duration: %q %v", s, ok)
	}
}

func TestCanonicalTellsShapesApart(t *testing.T) {
	a, _ := Canonical(ShapeString, reflect.ValueOf("1"))
	b, _ := Canonical(ShapeInt, reflect.ValueOf(1))
	c, _ := Canonical(ShapeAny, reflect.ValueOf(any(map[string]any{"a": []any{"b", 1}})))
	d, _ := Canonical(ShapeAny, reflect.ValueOf(any(map[string]any{"a": []any{"b", "1"}})))
	if string(a) == string(b) || string(c) == string(d) {
		t.Fatal("different values have the same canonical bytes")
	}
	e, _ := Canonical(ShapeAny, reflect.ValueOf(any(map[string]any{"x": 1, "a": 2})))
	f, _ := Canonical(ShapeAny, reflect.ValueOf(any(map[string]any{"a": 2, "x": 1})))
	if string(e) != string(f) {
		t.Fatal("map order changes the canonical bytes")
	}
}

func TestParseRefuses(t *testing.T) {
	for name, data := range map[string]string{
		"too few fields":     "K\tp\tstring\tstring\tdigest\t-\n",
		"unknown class":      "K\tp\tstring\tstring\tmaybe\t-\tdefault\n",
		"clear without form": "K\tp\tstring\tstring\tclear\t-\treviewed\n",
		"unknown form":       "K\tp\tstring\tstring\tclear\tanything\treviewed\n",
		"digest with form":   "K\tp\tstring\tstring\tdigest\tname\tdefault\n",
		"listed twice":       "K\tp\tbool\tbool\tclear\tbool\ttype\nK\tp\tbool\tbool\tclear\tbool\ttype\n",
	} {
		if _, err := Parse([]byte(data)); err == nil {
			t.Errorf("%s: parsed without an error", name)
		}
	}
}

// The committed lists: each loads, has no clear string outside the reviewed
// list, and the lines agree on every path they share.
func TestCommittedLists(t *testing.T) {
	reviewed, err := ParseReviewed(ReviewedData())
	if err != nil {
		t.Fatal(err)
	}
	if got := fmt.Sprintf("%x", sha256.Sum256(ReviewedData())); got != reviewedSHA256 {
		t.Errorf("data/reviewed.tsv has the sha256 %s, and the one that was read row by row is %s: read the change, then put the new sum into reviewedSHA256", got, reviewedSHA256)
	}
	used := map[[2]string]bool{}
	byLine := map[string]*List{}
	for _, line := range Lines {
		l, err := Load(line)
		if err != nil {
			t.Fatal(err)
		}
		byLine[line] = l
		if len(l.Entries()) < 500 {
			t.Fatalf("the list of %s has %d entries", line, len(l.Entries()))
		}
		for _, e := range l.Entries() {
			key := [2]string{e.Kind, e.Path}
			f, isReviewed := reviewed[key]
			if isReviewed {
				used[key] = true
			}
			if e.Class == Clear && (e.Shape == ShapeString || e.Shape == ShapeMapKey) {
				if why := NeverClear(e.Kind, e.Path, e.Format); why != "" {
					t.Errorf("%s: %s %s is in clear, and %s", line, e.Kind, e.Path, why)
				}
			}
			switch e.Shape {
			case ShapeString, ShapeMapKey:
				if (e.Class == Clear) != isReviewed || (isReviewed && (e.Format != f || e.Rule != RuleReviewed)) {
					t.Errorf("%s: %s %s is %s %q (%s) and the reviewed list says %q, %v", line, e.Kind, e.Path, e.Class, e.Format, e.Rule, f, isReviewed)
				}
			case ShapeAny, ShapeBytes, ShapeRecursive:
				if e.Class != Digest {
					t.Errorf("%s: %s %s is a %s in clear", line, e.Kind, e.Path, e.Shape)
				}
			}
			if strings.Contains(e.Path, "{}") && e.Shape == ShapeAny && e.Class != Digest {
				t.Errorf("%s: a free-form subtree is in clear at %s %s", line, e.Kind, e.Path)
			}
		}
	}
	for key := range reviewed {
		if !used[key] {
			t.Errorf("the reviewed list names %s %s, which no line has", key[0], key[1])
		}
	}
	old, cur := byLine["1.13"], byLine["1.14"]
	for _, e := range old.Entries() {
		n, ok := cur.Lookup(e.Kind, e.Path)
		if !ok {
			t.Errorf("%s %s is in 1.13 and not in 1.14", e.Kind, e.Path)
			continue
		}
		if n.Class != e.Class || n.Format != e.Format || n.Shape != e.Shape {
			t.Errorf("%s %s: 1.13 says %s %s %q, 1.14 says %s %s %q", e.Kind, e.Path, e.Shape, e.Class, e.Format, n.Shape, n.Class, n.Format)
		}
	}
	if _, err := Load("1.15"); err == nil {
		t.Error("a line without a list was loaded")
	}
	if _, ok := (*List)(nil).Lookup("K", "p"); ok {
		t.Error("a missing list allows a path")
	}
}

// reviewedSHA256 pins data/reviewed.tsv. The list decides which of the
// owner's strings leave in clear, and no test can tell a well-chosen row
// from a badly chosen one: a row is right because someone read what the
// field holds. So a change of the list does not pass unnoticed: it fails
// here until the sum is replaced, in the same change, by whoever read it.
const reviewedSHA256 = "a83a04487b40c4e7ba17c0d6f3fc873a2e23b7c3d54b73f70b9580cd5fbd6843"

// The reviewed list cannot grow past the fixed rules: each of these rows is
// refused, alone, when it is added to the committed list.
func TestReviewedRefuses(t *testing.T) {
	for _, row := range []string{
		"v1alpha1\tmachine.network.hostname\tname\ta host name",
		"HostnameConfig\thostname\tname\ta host name",
		"v1alpha1\tcluster.clusterName\tname\tthe name of the cluster",
		"v1alpha1\tcluster.id\tname\tthe identifier of the cluster",
		"v1alpha1\tmachine.env{}\tname\tan environment value",
		"v1alpha1\tmachine.env{}~key\tname\tthe name of an environment variable",
		"v1alpha1\tmachine.files[].path\tname\tthe path of a file",
		"v1alpha1\tmachine.files[].content\tname\tthe content of a file",
		"v1alpha1\tcluster.apiServer.extraArgs{}\tname\tan argument",
		"v1alpha1\tcluster.controlPlane.endpoint\tname\tan endpoint",
		"v1alpha1\tcluster.extraManifests[]\timage\ta URL",
		"v1alpha1\tcluster.inlineManifests[].name\tname\ta name inside a document",
		"v1alpha1\tmachine.kernel.modules[].name\tname\ta name inside a document",
		"v1alpha1\tmachine.install.disk\timage\tnot an image",
		"v1alpha1\tmachine.install.image\tversion\tthe form of versions",
		"v1alpha1\tmachine.type\tkind\tnot a kind",
		"KubeletConfig\timage\tapiversion\tnot an API version",
		"RegistryMirrorConfig\tname\tname\tthe host name of a registry",
		"EtcFileConfig\tname\tname\tthe name of a file",
		"SideroLinkConfig\tapiUrl\tname\ta URL with a token",
		"WireguardConfig\tprivateKey\tname\ta key",
		"RegistryAuthConfig\tusername\tname\ta credential",
		// The host-name form is for what Talos reports of a member, never
		// for the configuration, even at a path without a "never" word.
		"KubeletConfig\tnodeIP.validSubnets[]\thostname\tnot a host name of a member",
		"HostnameConfig\thostname\thostname\ta host name in the configuration",
		// The named rows take only their own form, and their forms stand
		// nowhere else: not at another map's keys, not at a value.
		"v1alpha1\tmachine.sysctls{}~key\tname\ta kernel parameter in another form",
		"RegistryMirrorConfig\tname\tname\tthe host name of a registry",
		"v1alpha1\tmachine.sysctls{}\tkernelparam\tthe value of a kernel parameter",
		"SysctlConfig\tparams{}\tkernelparam\tthe value of a kernel parameter",
		"v1alpha1\tmachine.kubelet.extraArgs{}~key\tkernelparam\tthe name of an argument",
		"v1alpha1\tmachine.env{}~key\tkernelparam\tthe name of an environment variable",
		"v1alpha1\tmachine.nodeLabels{}~key\tkernelparam\tthe key of a label",
		"v1alpha1\tmachine.registries.config{}~key\tregistryhost\tthe registry of a credential",
		"RegistryAuthConfig\tname\tregistryhost\tthe registry of a credential",
		"RegistryTLSConfig\tname\tregistryhost\tthe registry of a client key",
		"v1alpha1\tmachine.registries.mirrors{}.endpoints[]\tregistryhost\ta URL",
	} {
		data := append(append([]byte{}, ReviewedData()...), []byte(row+"\n")...)
		if _, err := ParseReviewed(data); err == nil || !strings.Contains(err.Error(), "cannot be in clear") {
			t.Errorf("the reviewed list took the row %q (%v)", strings.ReplaceAll(row, "\t", " "), err)
		}
	}
	// And a committed list that holds such an entry does not load, so
	// nothing of that line is sent in clear.
	if _, err := Parse([]byte("v1alpha1\tmachine.network.hostname\tstring\tstring\tclear\tname\treviewed\n")); err == nil {
		t.Error("a list with a host name in clear was parsed")
	}
	if _, err := Parse([]byte("v1alpha1\tmachine.env{}~key\tmapkey\tstring\tclear\tname\treviewed\n")); err == nil {
		t.Error("a list with a map key in clear was parsed")
	}
}

// The named rows are the one place a map key, or a registry's name, leaves
// in clear. This pins them: a row added in code fails here until it is
// added below, in the same change, where a reviewer sees it. Every clear
// map key of a committed list is a named row in its form, and the value
// under each named key stays a digest.
func TestNamedRows(t *testing.T) {
	want := map[[2]string]Format{
		{LegacyKind, "machine.sysctls{}~key"}:            FormatKernelParam,
		{LegacyKind, "machine.sysfs{}~key"}:              FormatKernelParam,
		{"SysctlConfig", "params{}~key"}:                 FormatKernelParam,
		{"SysfsConfig", "params{}~key"}:                  FormatKernelParam,
		{LegacyKind, "machine.registries.mirrors{}~key"}: FormatRegistryHost,
		{"RegistryMirrorConfig", "name"}:                 FormatRegistryHost,
	}
	if got := NamedRows(); !reflect.DeepEqual(got, want) {
		t.Errorf("the named rows are %v, want %v", got, want)
	}
	for _, line := range Lines {
		l, err := Load(line)
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range l.Entries() {
			key := [2]string{e.Kind, e.Path}
			f, named := want[key]
			switch {
			case named && (e.Class != Clear || e.Format != f):
				t.Errorf("%s: the named row %s %s is %s %q, want clear %q", line, e.Kind, e.Path, e.Class, e.Format, f)
			case !named && e.Shape == ShapeMapKey && e.Class != Digest:
				t.Errorf("%s: the map key %s %s is in clear and is no named row", line, e.Kind, e.Path)
			case !named && HubMustTake(e.Format):
				t.Errorf("%s: %s %s has the form %q of a named row", line, e.Kind, e.Path, e.Format)
			}
		}
		// What stands under a named key is the value: every text there
		// stays a digest.
		for key := range want {
			value, isKey := strings.CutSuffix(key[1], KeySuffix)
			if !isKey {
				continue
			}
			under := 0
			for _, e := range l.Entries() {
				if e.Kind != key[0] || (e.Path != value && !strings.HasPrefix(e.Path, value+".") && !strings.HasPrefix(e.Path, value+"[")) {
					continue
				}
				under++
				switch e.Shape {
				case ShapeString, ShapeMapKey, ShapeAny, ShapeBytes, ShapeRecursive:
					if e.Class != Digest {
						t.Errorf("%s: %s %s, under a named key, is in clear", line, e.Kind, e.Path)
					}
				}
			}
			if _, ok := l.Lookup(key[0], key[1]); ok && under == 0 {
				t.Errorf("%s: the named key %s %s has no value in the list", line, key[0], key[1])
			}
		}
	}
	for k, f := range want {
		if !HubMustTake(f) {
			t.Errorf("the named row %s %s has the form %q, which an older hub takes", k[0], k[1], f)
		}
	}
}
