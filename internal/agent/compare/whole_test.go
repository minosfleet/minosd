package compare

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/siderolabs/talos/pkg/machinery/config/configloader"
	"github.com/siderolabs/talos/pkg/machinery/config/machine"

	"github.com/minosfleet/minosd/internal/agent/observe"
	"github.com/minosfleet/minosd/internal/intent"
	"github.com/minosfleet/minosd/internal/intent/wholeimport"
	"github.com/minosfleet/minosd/internal/link/linkclient"
)

// wholeIntent proposes an intent of the whole form from the machines as an
// import reads them, and gives it as the hub would: the text, and a layer
// per role or machine part.
func wholeIntent(t *testing.T, p *Pass, addrs []string) linkclient.Intent {
	t.Helper()
	read, tooLarge := p.ReadImport(context.Background(), addrs, "", nil)
	if tooLarge {
		t.Fatal("the read is too large")
	}
	var ms []wholeimport.Machine
	for _, m := range read {
		if m.Reason != "" {
			t.Fatalf("%s not read: %s", m.Machine, m.Reason)
		}
		ms = append(ms, wholeimport.Machine{ID: m.Machine, Role: wholeimport.Role(m.Role), Text: m.Text})
	}
	prop, err := wholeimport.Propose(ms, intent.IsIdentity)
	if err != nil {
		t.Fatal(err)
	}
	in := linkclient.Intent{Version: 2, Whole: true}
	for i, part := range prop.Parts {
		switch part.Target.Kind {
		case wholeimport.All:
			in.Patches = part.Text
		case wholeimport.OfRole:
			in.Layers = append(in.Layers, linkclient.Layer{ID: fmt.Sprintf("role-%d", i), Rank: linkclient.RankRole, Role: string(part.Target.Role), Patches: part.Text})
		case wholeimport.OneMachine:
			in.Layers = append(in.Layers, linkclient.Layer{ID: fmt.Sprintf("m-%d", i), Rank: linkclient.RankMachine, Machine: part.Target.MachineID, Patches: part.Text})
		}
	}
	in.Digest = "sha256:" + strings.Repeat("0", 64)
	if len(in.Layers) == 0 {
		in.Digest = intent.Digest(in.Patches)
	}
	return in
}

func states(rep linkclient.IntentReport) []string {
	var out []string
	for _, p := range rep.Paths {
		out = append(out, fmt.Sprintf("%s %s %s %s", p.State, p.Document, p.Path, p.Layer))
	}
	return out
}

// An intent saved from an import matches the machines it was read from;
// a value changed on one machine is named at its path and nothing else,
// never with a value.
func TestAWholeIntentFromAnImportMatchesItsMachines(t *testing.T) {
	cp := node(t, "1.14", machine.TypeControlPlane, "")
	w1 := node(t, "1.14", machine.TypeWorker, "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n")
	w2 := node(t, "1.14", machine.TypeWorker, "machine:\n  sysctls:\n    net.core.somaxconn: \"1024\"\n")
	r := &reader{
		tags:    map[string]string{"10.0.0.1": "v1.14.5", "10.0.0.2": "v1.14.5", "10.0.0.3": "v1.14.5"},
		configs: map[string][]byte{"10.0.0.1": cp, "10.0.0.2": w1, "10.0.0.3": w2},
	}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), NamesExtra: true}
	addrs := []string{"10.0.0.1", "10.0.0.2", "10.0.0.3"}
	in := wholeIntent(t, p, addrs)

	got := p.Compare(context.Background(), in, addrs)
	if len(got) != 3 {
		t.Fatalf("%d reports", len(got))
	}
	for _, rep := range got {
		if rep.NotCompared || !rep.Whole || len(rep.Paths) != 0 || rep.Unnamed != 0 || rep.TalosVersion != "v1.14.5" || rep.IntentVersion != 2 {
			t.Fatalf("%s: %+v", rep.Machine, rep)
		}
	}
	if !slices.Contains(got[1].Reached, "role-1") && !slices.ContainsFunc(got[1].Reached, func(s string) bool { return strings.HasPrefix(s, "role-") }) {
		t.Errorf("the worker's role layer is not named as reached: %v", got[1].Reached)
	}
	for _, id := range got[0].Reached {
		if strings.HasPrefix(id, "m-") {
			t.Errorf("a layer for one machine is named as reached: %v", got[0].Reached)
		}
	}

	// One worker changed by hand: a value, and a field the intent lacks.
	r.configs["10.0.0.3"] = node(t, "1.14", machine.TypeWorker, "machine:\n  sysctls:\n    net.core.somaxconn: \"4096\"\n  nodeLabels:\n    x: MARKER-WHOLE-7c\n")
	got = p.Compare(context.Background(), in, addrs)
	want := []string{"differs v1alpha1 machine.sysctls.\"net.core.somaxconn\" ", "extra v1alpha1 machine.nodeLabels.x "}
	if gs := states(got[2]); len(gs) != 2 || !strings.HasPrefix(gs[0], "differs v1alpha1 machine.sysctls.") || gs[1] != want[1] {
		t.Fatalf("the changed worker: %q", gs)
	}
	if len(got[1].Paths) != 0 {
		t.Errorf("the other worker: %q", states(got[1]))
	}
	for _, rep := range got {
		for _, s := range states(rep) {
			if strings.Contains(s, "MARKER") || strings.Contains(s, "4096") {
				t.Errorf("a value left in a report: %q", s)
			}
		}
	}

	// Where the owner forbids imports, the extra path is counted, not named.
	p.NamesExtra = false
	got = p.Compare(context.Background(), in, addrs)
	if gs := states(got[2]); len(gs) != 1 || got[2].Unnamed != 1 {
		t.Fatalf("without names: %q, unnamed %d", gs, got[2].Unnamed)
	}
}

// What a pass of the whole form refuses: a text this agent's checks
// refuse is compared on no machine; a machine whose parts cannot be
// rendered, or whose configuration copies a secret elsewhere, is not
// compared.
func TestAWholeIntentRefused(t *testing.T) {
	w := node(t, "1.14", machine.TypeWorker, "")
	r := &reader{tags: map[string]string{"10.0.0.1": "v1.14.5"}, configs: map[string][]byte{"10.0.0.1": w}}
	p := &Pass{Open: func(context.Context) (observe.TalosReader, error) { return r, nil }, Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
	secret := "version: v1alpha1\nmachine:\n  token: abc\n"
	if got := p.Compare(context.Background(), linkclient.Intent{Whole: true, Version: 1, Patches: secret, Digest: intent.Digest(secret)}, []string{"10.0.0.1"}); len(got) != 1 || !got[0].NotCompared || got[0].Why != linkclient.IntentRefused || got[0].IntentVersion != 1 {
		t.Errorf("a text with a written token: %+v; want its machine not compared, the intent refused", got)
	}
	in := wholeIntent(t, p, []string{"10.0.0.1"})
	bad := in
	bad.Digest = intent.Digest("other")
	if len(bad.Layers) == 0 {
		if got := p.Compare(context.Background(), bad, []string{"10.0.0.1"}); got != nil {
			t.Errorf("a text with another digest was compared: %+v", got)
		}
	}
	// A machine whose token is copied into an environment is not compared.
	wcfg := bytes.Replace(w, []byte("machine:\n"), []byte("machine:\n    env:\n        JOIN: "+tokenOf(t, w)+"\n"), 1)
	r.configs["10.0.0.1"] = wcfg
	got := p.Compare(context.Background(), in, []string{"10.0.0.1"})
	if len(got) != 1 || !got[0].NotCompared || got[0].Why != linkclient.SecretElsewhere {
		t.Fatalf("a machine with a copied secret: %+v", got)
	}
}

func tokenOf(t *testing.T, raw []byte) string {
	t.Helper()
	cfg, err := configloader.NewFromBytes(raw)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Machine().Security().Token()
}
