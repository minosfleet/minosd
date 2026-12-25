package intentview

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/server"
	"github.com/minosfleet/minosd/internal/intent/validate"
)

const (
	aLabel    = "machine:\n  nodeLabels:\n    tier: gold\n"
	nodeDoc   = "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  tier: web\n"
	noLabels  = "machine:\n  nodeLabels: !remove\n"
	spanDoc   = "apiVersion: v1alpha1\nkind: KubeSpanConfig\nenabled: true\n"
	noSpan    = "machine:\n  sysctls:\n    a.b: \"1\"\n  network:\n    kubespan: !remove\n"
	aSysctl   = "machine:\n  sysctls:\n    a.b: \"1\"\n"
	badTaint  = "machine:\n  nodeTaints:\n    dedicated: web:Never\n"
	cniURL    = "cluster:\n  network:\n    cni:\n      urls: [https://example.com/cni.yaml]\n"
	toWorkers = `{"kind":"role","role":"worker"}`
	toFirst   = `{"kind":"machine","machineId":"m-1"}`
	badLabel  = "machine:\n  nodeLabels:\n    tier: bad value!\n"
	spanGone  = "apiVersion: v1alpha1\nkind: KubeSpanConfig\n$patch: delete\n"
	toLabels  = `{"kind":"labels","labels":{"a":"b"}}`
	goodTaint = "machine:\n  nodeTaints:\n    dedicated: web:NoSchedule\n"
	noArgs    = "cluster:\n  apiServer:\n    extraArgs: !remove\n"
)

func on1145(id string, role server.MachineRole) server.Machine {
	m := server.Machine{Id: id, Role: role}
	m.Versions.Talos = "v1.14.5"
	return m
}

func at(l SetLayer, position int64) SetLayer { l.Position = position; return l }

func keyed(l SetLayer, machine string) SetLayer { l.Keyed, l.Machine = true, machine; return l }

func cni(t *testing.T, machine, name string) SetLayer {
	t.Helper()
	return keptLayer(t, "l-"+machine, `{"kind":"machine","machineId":"`+machine+`"}`, "cluster:\n  network:\n    cni:\n      name: "+name+"\n")
}

// hostUnder are two layers of which the second sets a map where the first
// has a value: they do not merge on m-2.
func hostUnder(t *testing.T) []SetLayer {
	t.Helper()
	return []SetLayer{
		keptLayer(t, "l-1", toWorkers, "machine:\n  network:\n    hostname: a\n"),
		keptLayer(t, "l-2", `{"kind":"machine","machineId":"m-2"}`, "machine:\n  network:\n    hostname: {x: y}\n"),
	}
}

func keptLayer(t *testing.T, id, target, text string) SetLayer {
	t.Helper()
	_, rank, err := StoredTarget(target)
	if err != nil {
		t.Fatal(err)
	}
	return SetLayer{ID: id, Target: target, Rank: rank, Patches: text}
}

// A text is judged as a part of the cluster's configuration, on what agents
// build machines from. The wanted answers are Talos's: under the contract of
// 1.13 it generates machine.nodeLabels and no KubeNodeConfig, under 1.14 the
// document and not the field; it refuses the two together; and it keeps
// KubeSpan on while a KubeSpanConfig says so.
func TestATextIsJudgedInItsPlace(t *testing.T) {
	const cp, worker = server.Controlplane, server.Worker
	machines := []server.Machine{on1145("m-1", cp), on1145("m-2", worker), on1145("m-3", worker)}
	// What the machines hold now decides nothing: an apply replaces it.
	documents := map[string][]string{"m-1": {"v1alpha1", "KubeNodeConfig"}, "m-2": {"v1alpha1"}, "m-3": {"v1alpha1"}}
	type want struct {
		severity server.IntentValidationSeverity
		line     int32
		says     string
	}
	for name, c := range map[string]struct {
		contract, text string
		layers         []SetLayer
		patches        string
		layer, target  string
		want           []want
	}{
		"an old field under the contract of 1.13, a document held": {contract: "1.13", text: aSysctl, patches: aLabel},
		"an old field under the contract of 1.14": {contract: "1.14", text: aSysctl, patches: aLabel,
			want: []want{{"error", 2, "already set"}}},
		"a removal in a layer beside a document of the text": {contract: "1.14", text: spanDoc, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, aSysctl)}, layer: "l-1", patches: noSpan,
			want: []want{{"error", 5, "changes nothing"}}},
		"the same as a new layer": {contract: "1.14", text: spanDoc, target: toWorkers, patches: noSpan,
			want: []want{{"error", 5, "changes nothing"}}},
		"a document in a layer, room made for it by the text": {contract: "1.13", text: noLabels, target: toWorkers, patches: nodeDoc},
		"a document in a layer, no room made for it": {contract: "1.13", text: aLabel, target: toWorkers, patches: nodeDoc,
			want: []want{{"error", 0, "already set"}}},
		"a field in the text beside the document of a layer": {contract: "1.13", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, noLabels+"---\n"+nodeDoc)}, patches: aLabel},
		"room taken away from the document of a layer": {contract: "1.13", text: noLabels, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, nodeDoc)}, patches: aLabel,
			want: []want{{"error", 2, "(on 2 of 3 machines)"}}},
		// Two layers of one position take effect in the order of their ids,
		// and a new one's is drawn at the save: behind the other the removal
		// stands, before it the field does.
		"a new layer that may come behind another or before it": {contract: "1.13", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, aLabel)}, target: toWorkers, patches: noLabels + "---\n" + nodeDoc},
		"wrong wherever a new layer comes": {contract: "1.13", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, aSysctl)}, target: toWorkers, patches: aLabel + "---\n" + nodeDoc,
			want: []want{{"error", 2, "already set"}}},
		"a new layer comes before one of a later position": {contract: "1.13", text: aSysctl, layers: []SetLayer{at(keptLayer(t, "l-1", toWorkers, aLabel), 1)}, target: toWorkers, patches: noLabels + "---\n" + nodeDoc,
			want: []want{{"error", 0, "already set"}}},
		"a kept layer in its order": {contract: "1.13", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, aSysctl), keptLayer(t, "l-2", toWorkers, aLabel)}, layer: "l-1", patches: noLabels + "---\n" + nodeDoc,
			want: []want{{"error", 0, "already set"}}},
		// Its keys are matched to no machine; the new target reaches two.
		"a layer given another target": {contract: "1.13", text: aLabel, layers: []SetLayer{keyed(keptLayer(t, "l-1", `{"kind":"match","match":{"hostname":"w-9"}}`, aSysctl), "")}, layer: "l-1", target: toWorkers, patches: nodeDoc,
			want: []want{{"error", 0, "already set"}}},
		"a layer for keys on the machine it is matched to": {contract: "1.13", text: aLabel, layers: []SetLayer{keyed(keptLayer(t, "l-1", `{"kind":"match","match":{"hostname":"w-9"}}`, aSysctl), "m-3")}, layer: "l-1", patches: nodeDoc,
			want: []want{{"error", 0, "already set"}}},
		"other layers that do not merge are not the text's": {contract: "1.13", text: aSysctl, layers: hostUnder(t), patches: "machine:\n  sysctls:\n    a.b: \"2\"\n"},
		"what is wrong in the text is said beside layers that do not merge": {contract: "1.13", text: aSysctl, layers: hostUnder(t), patches: badTaint,
			want: []want{{"error", 0, "Never"}}},
		"the same on the one machine it reaches": {contract: "1.13", text: aSysctl, layers: hostUnder(t), target: `{"kind":"machine","machineId":"m-2"}`, patches: badTaint,
			want: []want{{"error", 0, "Never"}}},
		// m-2, which the layer leaves, does not merge with it or without it.
		"a layer that leaves a machine whose others do not merge": {contract: "1.13", text: aSysctl, layers: append(hostUnder(t), keptLayer(t, "l-3", `{"kind":"machine","machineId":"m-2"}`, badTaint)), layer: "l-3", target: toFirst, patches: badTaint,
			want: []want{{"error", 0, "(on 1 of 2 machines)"}}},
		// Under the contract of 1.14 a control plane has a document for the
		// API server, which the old field stands beside; a worker has not.
		"wrong on the machines of one role": {contract: "1.14", text: aSysctl, patches: noArgs,
			want: []want{{"error", 3, "(on 1 of 3 machines)"}}},
		// Whether the layer for labels gave m-3 its good taint nobody here
		// knows, so the text's bad one is not said to be the save's.
		"a layer for labels given a machine, beside a text that is wrong": {contract: "1.13", text: badTaint, layers: []SetLayer{keptLayer(t, "l-1", toLabels, goodTaint)}, layer: "l-1", target: `{"kind":"machine","machineId":"m-3"}`, patches: aSysctl},
		// The value of one machine's own layer stands there, and the text's on
		// the others.
		"wrong but on the machine with a value of its own": {contract: "1.13", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toFirst, aLabel)}, patches: badLabel,
			want: []want{{"error", 0, "(on 2 of 3 machines)"}}},
		"the same wrong value in the text and a layer": {contract: "1.13", text: badTaint, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, badTaint)}, patches: badTaint,
			want: []want{{"error", 0, "Never"}}},
		"the same, of the layer": {contract: "1.13", text: badTaint, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, badTaint)}, layer: "l-1", patches: badTaint,
			want: []want{{"error", 0, "Never"}}},
		// Behind the layer that deletes the document the new one merges, and
		// before it not; the taint is wrong in either place.
		"wrong in a new layer that merges in one place only": {contract: "1.13", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, spanGone)}, target: toWorkers, patches: badTaint + "---\n" + spanDoc,
			want: []want{{"error", 0, "Never"}}},
		"nothing wrong in a new layer that merges in one place only": {contract: "1.13", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, spanDoc)}, target: toWorkers, patches: spanGone},
		// The layer made room on the control plane for the text's document; the
		// worker it goes to has nothing to make room for.
		"a layer taken from the machines that need it": {contract: "1.13", text: nodeDoc, layers: []SetLayer{keptLayer(t, "l-1", toFirst, noLabels)}, layer: "l-1", target: `{"kind":"machine","machineId":"m-3"}`, patches: noLabels,
			want: []want{{"error", 2, "changes nothing"}, {"error", 0, "already set in v1alpha1 config (on 1 of 2 machines)"}}},
		"a layer taken from every machine, wrong itself": {contract: "1.13", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toFirst, aSysctl)}, layer: "l-1", target: `{"kind":"match","match":{"hostname":"w-9"}}`, patches: badTaint,
			want: []want{{"error", 0, "Never"}}},
		"a text that does not merge with the others": {contract: "1.13", text: aSysctl, layers: hostUnder(t)[:1], target: `{"kind":"machine","machineId":"m-2"}`, patches: "machine:\n  network:\n    hostname: {x: y}\n",
			want: []want{{"error", 0, "a value under one"}}},
		"what was wrong in another part, and not with the text": {contract: "1.13", text: aLabel, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, nodeDoc)}, patches: aLabel + "    b: c\n",
			want: []want{{"error", 2, "already set"}}},
		"keys matched to no machine: another part may make room": {contract: "1.14", text: aSysctl, target: `{"kind":"match","match":{"hostname":"w-9"}}`, patches: aLabel,
			want: []want{{"warning", 2, "unless another part"}}},
		"what is wrong in another part is not said": {contract: "1.14", text: aSysctl, layers: []SetLayer{keptLayer(t, "l-1", toWorkers, badTaint)}, patches: "machine:\n  sysctls:\n    a.b: \"2\"\n"},
		"what is wrong in the text is said": {contract: "1.13", text: aSysctl, target: toWorkers, patches: badTaint,
			want: []want{{"error", 0, "Never"}}},
		"what the text had before the save is said still": {contract: "1.13", text: badTaint, patches: badTaint + "    b: web:NoSchedule\n",
			want: []want{{"error", 0, "Never"}}},
		"room no longer made by the text": {contract: "1.13", text: noLabels, layers: []SetLayer{keptLayer(t, "l-1", `{"kind":"role","role":"controlplane"}`, nodeDoc)}, patches: aSysctl,
			want: []want{{"error", 0, "already set"}}},
		"a layer for labels: another part may make room": {contract: "1.14", text: noLabels, target: toLabels, patches: aLabel,
			want: []want{{"warning", 0, "unless another part"}}},
	} {
		t.Run(name, func(t *testing.T) {
			req := server.IntentValidationRequest{Patches: c.patches}
			if c.layer != "" {
				req.LayerId = &c.layer
			}
			if c.target != "" {
				tg, _, err := StoredTarget(c.target)
				if err != nil {
					t.Fatal(err)
				}
				req.Target = &tg
			}
			v, detail, err := Validate(context.Background(), req, machines, documents, Config{Contract: "v" + c.contract, Kept: true, Text: c.text, Layers: c.layers})
			if err != nil || detail != "" {
				t.Fatal(detail, err)
			}
			if len(v.Lines) != 1 || !v.Lines[0].Validated {
				t.Fatalf("%+v", v)
			}
			var got []string
			v.Lines[0].Problems = slices.DeleteFunc(v.Lines[0].Problems, func(p server.IntentValidationProblem) bool {
				// Advice on the old name of a field, which Talos takes.
				return strings.Contains(p.Message, "schema does not describe") || strings.Contains(p.Message, "document should set")
			})
			for _, p := range v.Lines[0].Problems {
				got = append(got, fmt.Sprintf("%s, line %d: %s", p.Severity, deref(p.Line), p.Message))
			}
			if len(got) != len(c.want) {
				t.Fatalf("%q, want %d", got, len(c.want))
			}
			for i, w := range c.want {
				p := v.Lines[0].Problems[i]
				if p.Severity != w.severity || w.line != 0 && deref(p.Line) != w.line || !strings.Contains(p.Message, w.says) {
					t.Errorf("%s, want %+v", got[i], w)
				}
			}
		})
	}
}

// A layer the cluster does not have is not judged as another one.
func TestATextForNoSuchLayerIsRefused(t *testing.T) {
	no := "l-9"
	req := server.IntentValidationRequest{Patches: aSysctl, LayerId: &no}
	for _, cfg := range []Config{{}, {Contract: "v1.14", Kept: true, Text: aSysctl, Layers: []SetLayer{keptLayer(t, "l-1", toWorkers, aSysctl)}}} {
		_, detail, err := Validate(context.Background(), req, []server.Machine{on1145("m-1", server.Worker)}, nil, cfg)
		if err != nil || !strings.Contains(detail, "no layer") {
			t.Errorf("%q, %v", detail, err)
		}
	}
}

// Talos takes addresses for the CNI of a control plane only when its name is
// custom: of three, the one whose layer says none is refused, whichever the
// hub reads first.
func TestAnotherPartsValueIsWrongOnItsMachineOnly(t *testing.T) {
	var machines []server.Machine
	for _, id := range []string{"m-1", "m-2", "m-3"} {
		machines = append(machines, on1145(id, server.Controlplane))
	}
	for _, none := range []string{"m-1", "m-3"} {
		var layers []SetLayer
		for _, m := range machines {
			name := "custom"
			if m.Id == none {
				name = "none"
			}
			layers = append(layers, cni(t, m.Id, name))
		}
		v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: cniURL}, machines, nil, Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: layers})
		if err != nil || detail != "" {
			t.Fatal(detail, err)
		}
		var said []string
		for _, p := range v.Lines[0].Problems {
			if p.Severity == "error" {
				said = append(said, p.Message)
			}
		}
		if len(said) != 1 || !strings.Contains(said[0], `for "none" CNI`) || !strings.Contains(said[0], "(on 1 of 3 machines)") {
			t.Errorf("%s has none: %q", none, said)
		}
	}
}

// For named Talos lines, and for a caller who may not read the other parts,
// the text is judged alone: Talos quotes values in its messages.
func TestATextIsJudgedAloneForWhomTheOthersAreClosed(t *testing.T) {
	cfg := Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: []SetLayer{cni(t, "m-1", "none")}}
	req := server.IntentValidationRequest{Patches: cniURL}
	machines := []server.Machine{on1145("m-1", server.Controlplane)}
	says := func(req server.IntentValidationRequest, cfg Config) string {
		v, detail, err := Validate(context.Background(), req, machines, nil, cfg)
		if err != nil || detail != "" || len(v.Lines) != 1 || !v.Lines[0].Validated {
			t.Fatalf("%q %v %+v", detail, err, v)
		}
		out := ""
		for _, p := range v.Lines[0].Problems {
			out += p.Message + "\n"
		}
		return out
	}
	if got := says(req, cfg); !strings.Contains(got, `for "none" CNI`) {
		t.Fatalf("the layer's value is not in the answer to who may read it: %q", got)
	}
	closed := cfg
	closed.Alone = true
	if got := says(req, closed); strings.Contains(got, `for "none" CNI`) {
		t.Errorf("a value of a layer for who may not read it: %q", got)
	}
	lines := req
	lines.TalosLines = &[]string{"1.14"}
	if got := says(lines, cfg); strings.Contains(got, `for "none" CNI`) {
		t.Errorf("judged with the layers for named lines: %q", got)
	}
	// A layer that is not there is refused all the same.
	no := "l-9"
	if _, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: aSysctl, LayerId: &no}, machines, nil, closed); err != nil || !strings.Contains(detail, "no layer") {
		t.Errorf("%q, %v", detail, err)
	}
}

// Each machine's answer holds MaxProblems at most, and so does the answer
// for machines that differ: here the first 60 are wrong on one of them only.
func TestTheAnswerForMachinesApartIsCapped(t *testing.T) {
	fields := func(from, to int, value string) string {
		var b strings.Builder
		b.WriteString("machine:\n")
		for i := from; i < to; i++ {
			fmt.Fprintf(&b, "  noSuch%03d: %s\n", i, value)
		}
		return b.String()
	}
	const most = validate.MaxProblems
	v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: fields(0, most+60, "a")},
		[]server.Machine{on1145("m-1", server.Controlplane), on1145("m-2", server.Worker)}, nil,
		Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: []SetLayer{keptLayer(t, "l-1", toWorkers, fields(0, 60, "!remove"))}})
	if err != nil || detail != "" || len(v.Lines) != 1 || len(v.Lines[0].Problems) != most {
		t.Errorf("%q %v: %d problems, want %d", detail, err, len(v.Lines[0].Problems), most)
	}
}

// Keys that match no machine yet may come to match one of either role: what
// is wrong for a control plane is said, and that it is so only there, whatever
// machines the cluster has. So for a new layer, and for one that leaves a
// machine.
func TestKeysThatMatchNobodyAreJudgedForBothRoles(t *testing.T) {
	target := &server.IntentLayerTarget{}
	if err := target.UnmarshalJSON([]byte(`{"kind":"match","match":{"hostname":"w-9"}}`)); err != nil {
		t.Fatal(err)
	}
	kept := "l-1"
	for _, role := range []server.MachineRole{server.Controlplane, server.Worker} {
		for _, id := range []*string{nil, &kept} {
			v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: noArgs, LayerId: id, Target: target}, []server.Machine{on1145("m-1", role)}, nil,
				Config{Contract: "v1.14", Kept: true, Text: aSysctl, Layers: []SetLayer{keptLayer(t, kept, toFirst, aSysctl)}})
			if err != nil || detail != "" || len(v.Lines) != 1 {
				t.Fatalf("%q %v %+v", detail, err, v)
			}
			if ps := v.Lines[0].Problems; len(ps) != 1 || !strings.Contains(ps[0].Message, "(only on a control plane)") {
				t.Errorf("%s, a layer kept: %v: %+v", role, id != nil, ps)
			}
		}
	}
}

// A problem of a layer that reaches no machine is said once on every line,
// also where the cluster has machines of both roles.
func TestAProblemOfALayerForNobodyIsSaidOnce(t *testing.T) {
	old := on1145("m-1", server.Controlplane)
	old.Versions.Talos = "v1.13.12"
	id := "l-1"
	target := &server.IntentLayerTarget{}
	if err := target.UnmarshalJSON([]byte(`{"kind":"match","match":{"hostname":"w-9"}}`)); err != nil {
		t.Fatal(err)
	}
	v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: badTaint, LayerId: &id, Target: target},
		[]server.Machine{old, on1145("m-2", server.Worker)}, nil,
		Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: []SetLayer{keptLayer(t, id, `{"kind":"machine","machineId":"m-2"}`, aSysctl)}})
	if err != nil || detail != "" || len(v.Lines) != 2 {
		t.Fatalf("%q %v %+v", detail, err, v)
	}
	for _, l := range v.Lines {
		n := 0
		for _, p := range l.Problems {
			if strings.Contains(p.Message, "Never") {
				n++
			}
		}
		if n != 1 {
			t.Errorf("Talos %s: the taint is said %d times: %+v", l.Line, n, l.Problems)
		}
	}
}

// A kept layer for workers, named without a target in a cluster that has
// none yet, is judged for workers: a control plane refuses this text.
func TestAKeptLayersRoleIsItsOwn(t *testing.T) {
	id := "l-1"
	for target, wrong := range map[string]bool{toWorkers: false, `{"kind":"role","role":"controlplane"}`: true} {
		v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: noArgs, LayerId: &id}, []server.Machine{on1145("m-1", server.Controlplane)}, nil,
			Config{Contract: "v1.14", Kept: true, Text: aSysctl, Layers: []SetLayer{keptLayer(t, id, target, aSysctl)}})
		if err != nil || detail != "" || len(v.Lines) != 1 || !v.Lines[0].Validated || (len(v.Lines[0].Problems) > 0) != wrong {
			t.Errorf("%s: %q %v %+v", target, detail, err, v)
		}
	}
}

// A kept layer named without a target is judged for the lines of the
// machines its own target reaches.
func TestAKeptLayersLinesAreItsMachines(t *testing.T) {
	old := on1145("m-2", server.Worker)
	old.Versions.Talos = "v1.13.12"
	id := "l-1"
	v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: aSysctl, LayerId: &id}, []server.Machine{on1145("m-1", server.Controlplane), old}, nil,
		Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: []SetLayer{keptLayer(t, id, toWorkers, aSysctl)}})
	if err != nil || detail != "" || len(v.Lines) != 1 || v.Lines[0].Line != "1.13" {
		t.Errorf("%q %v %+v", detail, err, v)
	}
}

// Advice to write a field another way is left out where the field is an
// error: it can go, and nothing else.
func TestAnErrorLeavesNoAdviceAtItsField(t *testing.T) {
	v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: aLabel}, []server.Machine{on1145("m-1", server.Worker)}, nil, Config{Contract: "v1.14", Kept: true, Text: aSysctl})
	if err != nil || detail != "" {
		t.Fatal(detail, err)
	}
	if ps := v.Lines[0].Problems; len(ps) != 1 || ps[0].Severity != "error" {
		t.Errorf("%+v", ps)
	}
}

// Machines of two Talos lines: what is said of a line is counted on its own.
func TestALinesMachinesAreItsOwn(t *testing.T) {
	old := on1145("m-2", server.Worker)
	old.Versions.Talos = "v1.13.12"
	v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: cniURL}, []server.Machine{on1145("m-1", server.Controlplane), old}, nil,
		Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: []SetLayer{cni(t, "m-1", "none")}})
	if err != nil || detail != "" || len(v.Lines) != 2 || v.Lines[0].Line != "1.13" {
		t.Fatalf("%q %v %+v", detail, err, v)
	}
	for i, want := range []int{0, 1} {
		n := 0
		for _, p := range v.Lines[i].Problems {
			if strings.Contains(p.Message, `for "none" CNI`) {
				n++
				if strings.Contains(p.Message, "(on ") {
					t.Errorf("counted with machines of another line: %s", p.Message)
				}
			}
		}
		if n != want {
			t.Errorf("Talos %s: the control plane's problem %d times, want %d", v.Lines[i].Line, n, want)
		}
	}
}

// A layer for keys, named without a target, is judged for the line of the
// machine it is matched to.
func TestAKeyedLayersLineIsItsMachines(t *testing.T) {
	old := on1145("m-2", server.Worker)
	old.Versions.Talos = "v1.13.12"
	id := "l-1"
	v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: badTaint, LayerId: &id}, []server.Machine{on1145("m-1", server.Controlplane), old}, nil,
		Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: []SetLayer{keyed(keptLayer(t, id, `{"kind":"match","match":{"hostname":"w-9"}}`, aSysctl), "m-2")}})
	if err != nil || detail != "" || len(v.Lines) != 1 || v.Lines[0].Line != "1.13" {
		t.Errorf("%q %v %+v", detail, err, v)
	}
}

// A configuration too large to be judged whole in half of the time: the text
// is judged alone, and the answer comes in time. One merge of these layers
// takes some 10 s.
func TestALargeConfigurationLeavesTheTextItsAnswer(t *testing.T) {
	was := ValidationTimeout
	t.Cleanup(func() { ValidationTimeout = was })
	ValidationTimeout = 4 * time.Second
	labels := func(prefix string) string {
		var b strings.Builder
		b.WriteString("machine:\n  nodeLabels:\n")
		for i := range 10000 {
			fmt.Fprintf(&b, "    %s%d: a\n", prefix, i)
		}
		return b.String()
	}
	cfg := Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: []SetLayer{keptLayer(t, "l-1", toWorkers, labels("a")), keptLayer(t, "l-2", toWorkers, labels("b"))}}
	v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: badTaint}, []server.Machine{on1145("m-1", server.Worker)}, nil, cfg)
	if err != nil || detail != "" || len(v.Lines) != 1 || !v.Lines[0].Validated {
		t.Fatalf("%q %v %+v", detail, err, v)
	}
	if !slices.ContainsFunc(v.Lines[0].Problems, func(p server.IntentValidationProblem) bool { return strings.Contains(p.Message, "Never") }) {
		t.Errorf("the text's own mistake is not said: %+v", v.Lines[0].Problems)
	}
}

// A hundred machines of which no two have the same layers, the most a
// configuration can keep, end well within the time a validation has.
func BenchmarkAHundredMachinesApart(b *testing.B) {
	var machines []server.Machine
	var layers []SetLayer
	for i := range 100 {
		id := fmt.Sprintf("m-%03d", i)
		machines = append(machines, on1145(id, server.Worker))
		layers = append(layers, SetLayer{ID: "l-" + id, Target: `{"kind":"machine","machineId":"` + id + `"}`, Rank: 3, Patches: fmt.Sprintf("machine:\n  nodeLabels:\n    k%d: v\n", i)})
	}
	for b.Loop() {
		v, detail, err := Validate(context.Background(), server.IntentValidationRequest{Patches: aSysctl}, machines, nil, Config{Contract: "v1.13", Kept: true, Text: aSysctl, Layers: layers})
		if err != nil || detail != "" || !v.Lines[0].Validated {
			b.Fatal(detail, err)
		}
	}
}
