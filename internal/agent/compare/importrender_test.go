package compare

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// An import read while the cluster's intent is of the settings form also
// renders each machine read from it, as a comparison renders it: the
// parts that reach the machine over Talos's base, in the text's form,
// with the intent's version, and no secret of the cluster. Without a
// control plane among the machines nothing is rendered and each says so;
// without an intent of that form no machine says anything of a rendering.
func TestReadImportRendersTheSettingsIntent(t *testing.T) {
	cp, w1, w2, secrets := settingsCluster(t)
	r := &reader{configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w1, "10.0.0.3": w2}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	in := &linkclient.Intent{Settings: true, Contract: "1.14", Version: 7, Patches: "machine:\n  sysctls:\n    vm.everywhere: \"1\"\n",
		Layers: []linkclient.Layer{{ID: "ly-w", Rank: linkclient.RankRole, Role: "worker", Patches: "machine:\n  sysctls:\n    vm.workers: \"2\"\n"}}}

	got, tooLarge := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}, "", in)
	if tooLarge || len(got) != 3 {
		t.Fatalf("too large %v, %d machines", tooLarge, len(got))
	}
	for _, m := range got {
		if m.Rendered == "" || m.RenderedVersion != 7 || m.RenderedReason != "" {
			t.Fatalf("%s: rendered %d bytes, version %d, reason %q", m.Machine, len(m.Rendered), m.RenderedVersion, m.RenderedReason)
		}
		if !strings.Contains(m.Rendered, "vm.everywhere: \"1\"") || !strings.Contains(m.Rendered, "!kept") {
			t.Errorf("%s: the rendering lacks the text's setting or the kept secrets", m.Machine)
		}
		worker := m.Role == "worker"
		if strings.Contains(m.Rendered, "vm.workers") != worker {
			t.Errorf("%s (%s): the workers' layer reached it: %v", m.Machine, m.Role, !worker)
		}
		// The machine's own settings are not the intent's: a rendering is
		// what the intent gives, not what the machine holds.
		if strings.Contains(m.Rendered, "owner.example") || strings.Contains(m.Rendered, "net.core.somaxconn: \"4096\"") {
			t.Errorf("%s: the rendering holds the machine's own values", m.Machine)
		}
		for _, s := range secrets {
			if strings.Contains(m.Rendered, s) {
				t.Fatalf("%s: a secret of the cluster in the rendering", m.Machine)
			}
		}
	}

	// No control plane read: no bundle, no base.
	got, _ = p.ReadImport(context.Background(), []string{"10.0.0.2", "10.0.0.3"}, "", in)
	for _, m := range got {
		if m.Rendered != "" || m.RenderedVersion != 0 || m.RenderedReason != linkclient.RenderedNoCluster {
			t.Errorf("%s without a control plane: %d bytes, version %d, reason %q", m.Machine, len(m.Rendered), m.RenderedVersion, m.RenderedReason)
		}
	}

	// Parts that do not merge for the workers: they say so, the control
	// plane is rendered.
	bad := *in
	bad.Patches = "apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\n$patch: delete\n"
	bad.Layers = []linkclient.Layer{{ID: "ly-w", Rank: linkclient.RankRole, Role: "worker", Patches: "apiVersion: v1alpha1\nkind: KmsgLogConfig\nname: remote\nurl: udp://10.0.0.9:514\n"}}
	got, _ = p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2"}, "", &bad)
	if got[0].Rendered == "" || got[0].RenderedReason != "" {
		t.Errorf("the control plane: %d bytes, reason %q", len(got[0].Rendered), got[0].RenderedReason)
	}
	if got[1].Rendered != "" || got[1].RenderedReason != linkclient.RenderedUnmerged {
		t.Errorf("a worker whose parts do not merge: %d bytes, reason %q", len(got[1].Rendered), got[1].RenderedReason)
	}

	// Not an intent of the settings form, or none: nothing of a rendering.
	for name, in := range map[string]*linkclient.Intent{"none": nil, "the patches form": {Version: 3, Patches: "machine:\n  sysctls:\n    a: \"1\"\n"}} {
		got, _ = p.ReadImport(context.Background(), []string{"10.0.0.1"}, "", in)
		if got[0].Rendered != "" || got[0].RenderedVersion != 0 || got[0].RenderedReason != "" {
			t.Errorf("%s: %d bytes, version %d, reason %q", name, len(got[0].Rendered), got[0].RenderedVersion, got[0].RenderedReason)
		}
	}
}

// A rendering rides beside the machine's text and never fails the read:
// where the two together would pass a machine's bound it is dropped and
// said tooLarge, and the text is sent.
func TestReadImportDropsARenderingPastTheBound(t *testing.T) {
	file := func(n int) string {
		return "machine:\n  files:\n    - path: /var/big\n      op: create\n      permissions: 0o644\n      content: " + strings.Repeat("a", n) + "\n"
	}
	cp, _, _, _ := settingsClusterWith(t, file(800<<10), "", "")
	r := &reader{configs: map[string][]byte{"10.0.0.1": cp}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	in := &linkclient.Intent{Settings: true, Contract: "1.14", Version: 2, Patches: strings.Replace(file(250<<10), "/var/big", "/var/other", 1)}
	got, tooLarge := p.ReadImport(context.Background(), []string{"10.0.0.1"}, "", in)
	if tooLarge || len(got) != 1 || got[0].Text == "" {
		t.Fatalf("too large %v, %d machines", tooLarge, len(got))
	}
	if got[0].Rendered != "" || got[0].RenderedVersion != 0 || got[0].RenderedReason != linkclient.RenderedTooLarge {
		t.Errorf("past the bound: %d bytes, version %d, reason %q", len(got[0].Rendered), got[0].RenderedVersion, got[0].RenderedReason)
	}
	if len(got[0].Text)+len(got[0].Settings) > linkclient.MaxConfigImportText {
		t.Errorf("the text and the settings alone pass the bound: the test reads nothing")
	}
}

// countingReader counts the machine reads of each address.
type countingReader struct {
	*reader
	reads map[string]int
}

func (c *countingReader) MachineConfig(ctx context.Context, n string) ([]byte, error) {
	c.reads[n]++
	return c.reader.MachineConfig(ctx, n)
}

// NodeLabels answers labels no layer matches, and counts the call.
func (c *countingReader) NodeLabels(_ context.Context, n string) (map[string]string, error) {
	c.reads["labels "+n]++
	return map[string]string{"pool": "other"}, nil
}

// The rendering reads nothing of its own: the bundle comes from a control
// plane the import read, so every machine is read once; and an intent
// with layers targeted by node labels, which the hub cannot show, is
// rendered on no machine and reads no label.
func TestReadImportRendersFromTheReadsItMade(t *testing.T) {
	cp, w1, _, _ := settingsCluster(t)
	r := &countingReader{reader: &reader{configs: map[string][]byte{"10.0.0.1": w1, "10.0.0.2": cp}}, reads: map[string]int{}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	in := &linkclient.Intent{Settings: true, Contract: "1.14", Version: 5, Patches: "machine:\n  sysctls:\n    vm.everywhere: \"1\"\n"}
	got, _ := p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2"}, "", in)
	if len(got) != 2 || got[0].Rendered == "" || got[1].Rendered == "" {
		t.Fatalf("the machines were not rendered: %+v", got)
	}
	if r.reads["10.0.0.1"] != 1 || r.reads["10.0.0.2"] != 1 {
		t.Errorf("machines read again for the rendering: %v", r.reads)
	}
	labels := *in
	labels.Layers = []linkclient.Layer{{ID: "ly-l", Rank: linkclient.RankLabels, Labels: map[string]string{"pool": "a"}, Patches: "machine:\n  sysctls:\n    vm.l: \"1\"\n"}}
	got, _ = p.ReadImport(context.Background(), []string{"10.0.0.1", "10.0.0.2"}, "", &labels)
	for _, m := range got {
		if m.Rendered != "" || m.RenderedReason != linkclient.RenderedUnknown {
			t.Errorf("%s with a labels layer: %d bytes, reason %q", m.Machine, len(m.Rendered), m.RenderedReason)
		}
	}
	for k, n := range r.reads {
		if strings.HasPrefix(k, "labels ") {
			t.Errorf("a label was read for the rendering: %s, %d times", k, n)
		}
	}
}

// Renderings that would pass the read's bound are dropped and said
// tooLarge, and the read sent stays within the bound as the hub's link
// counts it: every field of every machine and 8 bytes each.
func TestReadImportHoldsTheRenderingsToTheReadsBound(t *testing.T) {
	if raceDetector {
		t.Skip("a read of an import's size: run without the race detector (test-norace)")
	}
	file := "machine:\n  files:\n    - path: /var/big\n      op: create\n      permissions: 0o644\n      content: " + strings.Repeat("a", 200<<10) + "\n"
	cp, _, _, _ := settingsClusterWith(t, file, "", "")
	r := &reader{configs: map[string][]byte{}}
	var machines []string
	for i := range 28 {
		m := "10.0.1." + string(rune('a'+i))
		machines = append(machines, m)
		r.configs[m] = cp
	}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	in := &linkclient.Intent{Settings: true, Contract: "1.14", Version: 2, Patches: strings.Replace(file, "/var/big", "/var/other", 1)}
	got, tooLarge := p.ReadImport(context.Background(), machines, "", in)
	if tooLarge || len(got) != len(machines) {
		t.Fatalf("too large %v, %d machines", tooLarge, len(got))
	}
	total, rendered, dropped := 0, 0, 0
	for _, m := range got {
		total += linkclient.ConfigImportMachineSize(m)
		switch {
		case m.Rendered != "":
			rendered++
		case m.RenderedReason == linkclient.RenderedTooLarge:
			dropped++
		}
	}
	if total > linkclient.MaxConfigImportRead || rendered == 0 || dropped == 0 {
		t.Errorf("%d bytes of %d, %d rendered, %d dropped", total, linkclient.MaxConfigImportRead, rendered, dropped)
	}
}

// A read near the link's bound stays within it as the link counts it,
// also when every machine carries a rendering's reason and no rendering
// (here an intent with a labels layer): the reasons and each machine's 8
// bytes are counted, and what passes the bound is dropped.
func TestReadImportNearTheBoundStaysWithinItWithReasons(t *testing.T) {
	if raceDetector {
		t.Skip("a read of an import's size: run without the race detector (test-norace)")
	}
	file := func(n int) string {
		return "machine:\n  files:\n    - path: /var/big\n      op: create\n      permissions: 0o644\n      content: " + strings.Repeat("a", n) + "\n"
	}
	big, _, _, _ := settingsClusterWith(t, file(1000<<10), "", "")
	small, _, _, _ := settingsClusterWith(t, file(1000), "", "")
	marker := []byte("content: " + strings.Repeat("a", 1000) + "\n")
	if !bytes.Contains(small, marker) {
		t.Fatal("the marker is not in the small machine's configuration")
	}
	const n = 17
	var machines []string
	for i := range n {
		machines = append(machines, "10.0.1."+string(rune('a'+i)))
	}
	measure := func(d int, in *linkclient.Intent) (int, bool) {
		r := &reader{configs: map[string][]byte{}}
		for i, m := range machines {
			r.configs[m] = big
			if i == n-1 {
				r.configs[m] = bytes.Replace(small, marker, []byte("content: "+strings.Repeat("a", d)+"\n"), 1)
			}
		}
		p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		got, tooLarge := p.ReadImport(context.Background(), machines, "", in)
		total := 0
		for _, m := range got {
			total += linkclient.ConfigImportMachineSize(m)
		}
		return total, tooLarge
	}
	// The last machine's file is sized so that the read without an intent
	// ends a few bytes a machine under the bound.
	bound := linkclient.MaxConfigImportRead
	target, d := bound-3*n, 1000
	for range 8 {
		l, tooLarge := measure(d, nil)
		if tooLarge {
			t.Fatalf("the read without an intent is too large at %d", d)
		}
		if l == target {
			break
		}
		d += target - l
	}
	in := &linkclient.Intent{Settings: true, Contract: "1.14", Version: 5, Patches: "machine:\n  sysctls:\n    vm.everywhere: \"1\"\n",
		Layers: []linkclient.Layer{{ID: "ly-l", Rank: linkclient.RankLabels, Labels: map[string]string{"pool": "a"}, Patches: "machine:\n  sysctls:\n    vm.l: \"1\"\n"}}}
	if l, tooLarge := measure(d, in); !tooLarge && l > bound {
		t.Errorf("the agent sends a read of %d bytes as the link counts it, %d past its bound", l, l-bound)
	}
}

// fitImport holds a read to the link's bound as the link counts it:
// renderings go first, the largest first, then settings; a read over the
// bound by what cannot be dropped (texts, reasons, each machine's 8 bytes)
// does not fit.
func TestFitImportDropsRenderingsThenSettings(t *testing.T) {
	big := strings.Repeat("r", 6<<20)
	machines := func() []linkclient.ConfigImportMachine {
		return []linkclient.ConfigImportMachine{
			{Machine: "a", Text: strings.Repeat("t", 4<<20), Rendered: big, RenderedVersion: 1},
			{Machine: "b", Text: strings.Repeat("t", 4<<20), Settings: strings.Repeat("s", 3<<20), Rendered: big[:5<<20], RenderedVersion: 1},
			{Machine: "c", Reason: "unreachable", RenderedReason: linkclient.RenderedUnknown, SettingsReason: "noControlPlane"},
		}
	}
	size := func(out []linkclient.ConfigImportMachine) int {
		n := 0
		for _, m := range out {
			n += linkclient.ConfigImportMachineSize(m)
		}
		return n
	}
	out := machines()
	if !fitImport(out) || size(out) > linkclient.MaxConfigImportRead {
		t.Fatalf("not fitted: %d bytes", size(out))
	}
	// 22 MiB and more: the larger rendering goes, then the other is enough.
	if out[0].Rendered != "" || out[0].RenderedReason != linkclient.RenderedTooLarge || out[0].RenderedVersion != 0 {
		t.Errorf("the largest rendering was kept: %d bytes, reason %q", len(out[0].Rendered), out[0].RenderedReason)
	}
	if out[1].Rendered == "" || out[1].Settings == "" {
		t.Errorf("more was dropped than the bound needs")
	}
	// Texts of 16 MiB with reasons: nothing to drop, it does not fit.
	over := []linkclient.ConfigImportMachine{{Machine: "a", Text: strings.Repeat("t", linkclient.MaxConfigImportRead-10), RenderedReason: linkclient.RenderedNotReached}}
	if fitImport(over) {
		t.Errorf("a read over the bound by its text and reasons fits")
	}
	// Settings go when no rendering is left.
	set := []linkclient.ConfigImportMachine{{Machine: "a", Text: strings.Repeat("t", 10<<20), Settings: strings.Repeat("s", 7<<20), Contract: "1.14"}}
	if !fitImport(set) || set[0].Settings != "" || set[0].SettingsReason != linkclient.SettingsTooLarge || set[0].Contract != "" {
		t.Errorf("the settings past the bound: %d bytes, reason %q", len(set[0].Settings), set[0].SettingsReason)
	}
}
