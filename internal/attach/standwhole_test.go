//go:build stand

package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The whole form through the API (make stand-e2e-apply, after the cut):
//
//  1. A config import of every machine is saved as the cluster's intent in
//     the whole form. Every machine's comparison of it must name nothing:
//     the machines are what was read.
//  2. A node label written into the text is applied: the request ends
//     done and the label is on every node.
//  3. The label taken out of the text is applied: the label is gone from
//     every node, and every machine's configuration is what it was before
//     step 2 (a removed line is removed; secrets and identity, kept on the
//     machines, are as they were).
//  4. A label put on one machine with talosctl: that machine's comparison
//     names the change, marked as made on the machine.
//  5. An import again: its differences name the change on that machine
//     alone, with the cluster's value and since when, and no secret in
//     the answer. The resolution's plan, then the resolution, take it in:
//     every machine then matches the new version, and an apply of it ends
//     done with the label still on the machine.
//  6. The parts put back as they were before the resolution and applied:
//     the label is gone, and every machine's configuration is again what
//     it was before step 2.
//
// Nothing of a configuration is printed: states, paths and counts.

// e2eWholeLabel is the label the whole form puts on every node.
const e2eWholeLabel = "minosd.io/whole-e2e"

// e2eHandLabel is the label put on one machine by hand, with talosctl.
const e2eHandLabel = "minosd.io/whole-hand"

type e2eWholeRun struct {
	hub     *e2eHub
	a       *Access
	facts   *Facts
	base    string // the cluster's path in the API
	talos   string // the control plane's Talos version
	request func(what string, version int64, ids ...string) client.ApplyRequest
	// plantHand skips putting the parts back in step 6; plantResolve
	// applies, in step 5, the version from before the resolution. Each
	// says in caught that it was caught.
	plantHand, plantResolve bool
	caught                  map[string]string
}

func e2eWhole(t *testing.T, r e2eWholeRun) {
	t.Helper()
	ctx := context.Background()
	hub := r.hub
	n := len(r.facts.Nodes)
	readIntent := func() client.ClusterIntent {
		t.Helper()
		var in client.ClusterIntent
		if code := hub.call(http.MethodGet, r.base+"/intent", nil, nil, &in); code != http.StatusOK {
			t.Fatalf("reading the intent: %d", code)
		}
		return in
	}
	cur := readIntent()

	// 1. Import and save.
	imports := r.base + "/config-imports"
	importNow := func() client.ConfigImport {
		t.Helper()
		var ci client.ConfigImport
		if code := hub.call(http.MethodPost, imports, nil, client.ConfigImportCreate{}, &ci); code != http.StatusCreated {
			t.Fatalf("whole: making a config import: %d", code)
		}
		for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(3 * time.Second) {
			if code := hub.call(http.MethodGet, imports+"/"+ci.Id, nil, nil, &ci); code != http.StatusOK {
				t.Fatalf("whole: reading the config import: %d", code)
			}
			if ci.State != client.ConfigImportStatePending && ci.State != client.ConfigImportStateReading {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("whole: the config import is still %s", ci.State)
			}
		}
		if ci.State != client.ConfigImportStateReady {
			t.Fatalf("whole: the config import ended %s", ci.State)
		}
		return ci
	}
	ci := importNow()
	var saved json.RawMessage
	if code := hub.call(http.MethodPost, imports+"/"+ci.Id+"/save", nil, client.ConfigImportSave{IntentVersion: &cur.Version, Form: ptrTo(client.IntentFormWhole)}, &saved); code != http.StatusCreated {
		t.Fatalf("whole: saving the config import: %d", code)
	}
	hub.scanAnswer(t, "the saved import", saved)
	var in client.ClusterIntent
	if err := json.Unmarshal(saved, &in); err != nil {
		t.Fatal(err)
	}
	if in.Form != client.IntentFormWhole {
		t.Fatalf("whole: the saved intent is not of the whole form: %v", in.Form)
	}
	waitReports(t, hub, r.base, in.Version, n)
	var page client.IntentReportPage
	if code := hub.call(http.MethodGet, r.base+"/intent/reports", nil, nil, &page); code != http.StatusOK {
		t.Fatalf("whole: reading the reports: %d", code)
	}
	for _, rep := range page.Items {
		var off []string
		for _, p := range rep.Paths {
			if p.State != client.IntentMatches {
				off = append(off, string(p.State)+" "+p.Document+" "+p.Path)
			}
		}
		if rep.UnnamedExtra != nil && *rep.UnnamedExtra > 0 {
			off = append(off, "unnamed extra fields")
		}
		if len(off) > 0 {
			t.Errorf("whole: %s does not match the configuration read from it: %s", rep.MachineId, strings.Join(off, "; "))
		}
	}
	t.Logf("whole: the import saved as version %d; %d machines compared, nothing differs", in.Version, len(page.Items))

	before, err := machineConfigs(ctx, r.a, r.facts)
	if err != nil {
		t.Fatal(err)
	}
	labelled := func() []string {
		return strings.Fields(string(mustKubectl(t, r.a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.labels.minosd\.io/whole-e2e}{" "}{end}`)))
	}
	replace := func(text string) int64 {
		t.Helper()
		cur := readIntent()
		var out client.ClusterIntent
		if code := hub.callWith(http.MethodPut, r.base+"/intent", client.ClusterIntentReplace{Patches: &text}, &out, "If-Match", `"`+cur.Etag+`"`); code != http.StatusOK {
			t.Fatalf("whole: replacing the text: %d", code)
		}
		waitReports(t, hub, r.base, out.Version, n)
		return out.Version
	}

	// 2. A label written into the text.
	text := readIntent().Patches
	if text == nil {
		t.Fatal("whole: the saved intent has no text")
	}
	withLabel, err := e2eWithLabel(*text, r.talos)
	if err != nil {
		t.Fatalf("whole: %v", err)
	}
	ar := r.request("whole: a label in the text", replace(withLabel))
	if ar.State != client.ApplyDone {
		t.Errorf("whole: a label in the text: the request ended %s %v", ar.State, ar.Reason)
	}
	for _, m := range ar.Machines {
		if m.State != client.MachineApplyConfirmed {
			t.Errorf("whole: a label in the text: %s ended %s %v: %s", m.Machine, m.State, m.Reason, e2eSteps(m))
		}
	}
	if got := labelled(); len(got) != n {
		t.Errorf("whole: the label is on %d of %d nodes", len(got), n)
	}

	// 3. The label taken out.
	ar = r.request("whole: the label taken out", replace(*text))
	if ar.State != client.ApplyDone {
		t.Errorf("whole: the label taken out: the request ended %s %v", ar.State, ar.Reason)
	}
	if got := labelled(); len(got) != 0 {
		t.Errorf("whole: the label is still on %d nodes", len(got))
	}
	after, err := machineConfigs(ctx, r.a, r.facts)
	if err != nil {
		t.Fatal(err)
	}
	for addr, raw := range before {
		was, err1 := parseConfig(string(raw))
		is, err2 := parseConfig(string(after[addr]))
		if err1 != nil || err2 != nil || !reflect.DeepEqual(was, is) {
			t.Errorf("whole: the configuration of %s is not what it was before the label", addr)
		}
	}
	t.Logf("whole: a label applied and taken out through the text; %d machines as before", len(before))

	e2eWholeHand(t, r, wholeHand{readIntent: readIntent, importNow: importNow, before: before, n: n})
}

type wholeHand struct {
	readIntent func() client.ClusterIntent
	importNow  func() client.ConfigImport
	before     map[string][]byte
	n          int
}

// e2eWholeHand is steps 4 to 6: a change made by hand, found, taken into
// the intent and put back.
func e2eWholeHand(t *testing.T, r e2eWholeRun, w wholeHand) {
	t.Helper()
	ctx := context.Background()
	hub := r.hub
	node := r.facts.Nodes[len(r.facts.Nodes)-1]
	cur := w.readIntent()
	layers := func() map[string]client.IntentLayer {
		t.Helper()
		var page client.IntentLayerPage
		if code := hub.call(http.MethodGet, r.base+"/intent/layers?pageSize=200", nil, nil, &page); code != http.StatusOK {
			t.Fatalf("whole: reading the layers: %d", code)
		}
		out := map[string]client.IntentLayer{}
		for _, l := range page.Items {
			out[l.Id] = l
		}
		return out
	}
	was := layers()

	// 4. A label by hand on one machine.
	patch := "machine:\n  nodeLabels:\n    " + e2eHandLabel + ": \"1\"\n"
	if strings.HasPrefix(r.talos, "v1.14.") {
		patch = "apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  " + e2eHandLabel + ": \"1\"\n"
	}
	file := t.TempDir() + "/hand.yaml"
	if err := os.WriteFile(file, []byte(patch), 0o600); err != nil {
		t.Fatal(err)
	}
	mustTalosctl(t, r.a, []string{node.Address}, "patch", "machineconfig", "--patch", "@"+file, "--mode=no-reboot")
	var changed string
	for deadline := time.Now().Add(5 * time.Minute); changed == ""; time.Sleep(5 * time.Second) {
		var page client.IntentReportPage
		if code := hub.call(http.MethodGet, r.base+"/intent/reports", nil, nil, &page); code != http.StatusOK {
			t.Fatalf("whole: reading the reports: %d", code)
		}
		for _, rep := range page.Items {
			for _, p := range rep.Paths {
				if p.State != client.IntentMatches && p.ChangedOnMachine != nil && *p.ChangedOnMachine && p.Since != nil {
					changed = rep.MachineId
				}
			}
		}
		if changed == "" && time.Now().After(deadline) {
			t.Fatalf("whole: no comparison marked the change made with talosctl on %s after 5 minutes", node.Address)
		}
	}
	t.Logf("whole: the change made with talosctl on %s is marked as made on the machine", node.Address)

	// 5. Import again, the differences, the resolution.
	ci := w.importNow()
	var raw json.RawMessage
	if code := hub.call(http.MethodGet, r.base+"/config-imports/"+ci.Id+"/differences", nil, nil, &raw); code != http.StatusOK {
		t.Fatalf("whole: reading the differences: %d", code)
	}
	hub.scanAnswer(t, "the differences", raw)
	var diffs client.ConfigImportDifferences
	if err := json.Unmarshal(raw, &diffs); err != nil {
		t.Fatal(err)
	}
	var take []client.ConfigImportTake
	for _, d := range diffs.Differences {
		ids := make([]string, 0, len(d.Machines))
		for _, m := range d.Machines {
			ids = append(ids, m.MachineId)
		}
		hand := d.Cluster != nil && strings.Contains(*d.Cluster, e2eHandLabel) || strings.Contains(d.Path, e2eHandLabel)
		if !hand || len(ids) != 1 || ids[0] != changed || d.Machines[0].Since == nil {
			t.Errorf("whole: a difference other than the change by hand, or not on its machine alone: %s %s on %v", d.Document, d.Path, ids)
			continue
		}
		take = append(take, client.ConfigImportTake{Document: d.Document, Path: d.Path, MachineIds: ids})
	}
	if len(take) == 0 || diffs.LeftOut != 0 || len(diffs.NotCompared) != 0 || len(diffs.NotCovered) != 0 {
		t.Fatalf("whole: the differences after the change by hand: %d taken, %d left out, not compared %v, not covered %v", len(take), diffs.LeftOut, diffs.NotCompared, diffs.NotCovered)
	}
	body := client.ConfigImportResolution{IntentVersion: cur.Version, Take: &take}
	var plan client.ConfigImportResolutionPlan
	if code := hub.call(http.MethodPost, r.base+"/config-imports/"+ci.Id+"/resolution-plan", nil, body, &plan); code != http.StatusOK || len(plan.Parts) == 0 {
		t.Fatalf("whole: the resolution's plan: %d, %d parts", code, len(plan.Parts))
	}
	var resolved client.ClusterIntent
	if code := hub.call(http.MethodPost, r.base+"/config-imports/"+ci.Id+"/resolution", nil, body, &resolved); code != http.StatusCreated {
		t.Fatalf("whole: the resolution: %d", code)
	}
	waitReports(t, hub, r.base, resolved.Version, w.n)
	var page client.IntentReportPage
	if code := hub.call(http.MethodGet, r.base+"/intent/reports", nil, nil, &page); code != http.StatusOK {
		t.Fatalf("whole: reading the reports: %d", code)
	}
	for _, rep := range page.Items {
		for _, p := range rep.Paths {
			if p.State != client.IntentMatches {
				t.Errorf("whole: after the resolution %s is %s at %s %s", rep.MachineId, p.State, p.Document, p.Path)
			}
		}
	}
	hand := func() int {
		return strings.Count(string(mustKubectl(t, r.a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.labels.minosd\.io/whole-hand}{" "}{end}`)), "1")
	}
	caught := func(p, by string) {
		if r.caught != nil && r.caught[p] == "" {
			r.caught[p] = by
		}
	}
	applied := resolved.Version
	if r.plantResolve {
		// Planted: the parts as they were before the resolution, back as
		// the next version, applied: the change made by hand is undone.
		applied = e2eWholePutBack(t, r, was, cur, w)
	}
	ar := r.request("whole: the resolved version", applied)
	if ar.State != client.ApplyDone {
		t.Errorf("whole: the resolved version: the request ended %s %v", ar.State, ar.Reason)
	}
	if got := hand(); got != 1 {
		t.Errorf("whole: after applying the resolved version the hand label is on %d nodes, want 1", got)
		if r.plantResolve {
			caught(e2ePlantResolve, "the hand label after the resolved version")
		}
	}
	t.Logf("whole: the change by hand taken into version %d (%d parts) and applied", resolved.Version, len(plan.Parts))

	// 6. The parts as they were, applied.
	// Planted hand: nothing put back, the resolved version applied again.
	// Planted resolve: put back in step 5 already.
	now := resolved.Version
	switch {
	case r.plantResolve:
		now = w.readIntent().Version
	case !r.plantHand:
		now = e2eWholePutBack(t, r, was, cur, w)
	}
	ar = r.request("whole: the parts put back", now)
	if ar.State != client.ApplyDone {
		t.Errorf("whole: the parts put back: the request ended %s %v", ar.State, ar.Reason)
	}
	if got := hand(); got != 0 {
		t.Errorf("whole: the hand label is still on %d nodes", got)
		if r.plantHand {
			caught(e2ePlantHand, "the hand label after the parts were put back")
		}
	}
	after, err := machineConfigs(ctx, r.a, r.facts)
	if err != nil {
		t.Fatal(err)
	}
	for addr, raw := range w.before {
		was, err1 := parseConfig(string(raw))
		is, err2 := parseConfig(string(after[addr]))
		if err1 != nil || err2 != nil || !reflect.DeepEqual(was, is) {
			t.Errorf("whole: the configuration of %s is not what it was before the change by hand", addr)
		}
	}
	t.Logf("whole: the parts put back and applied; %d machines as before", len(w.before))
}

// e2eWithLabel is a text of the whole form with the run's label set in the
// base text, where the line writes node labels: machine.nodeLabels on
// 1.13, a KubeNodeConfig document on 1.14 (added when the text has none).
func e2eWithLabel(text, talos string) (string, error) {
	var docs []*yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var d yaml.Node
		if err := dec.Decode(&d); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", err
		}
		docs = append(docs, &d)
	}
	kindOf := func(d *yaml.Node) string {
		m := d.Content[0]
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == "kind" {
				return m.Content[i+1].Value
			}
		}
		return ""
	}
	set := func(m *yaml.Node, path []string, value string) {
		for i, k := range path {
			var next *yaml.Node
			for j := 0; j+1 < len(m.Content); j += 2 {
				if m.Content[j].Value == k {
					next = m.Content[j+1]
				}
			}
			if i == len(path)-1 {
				if next != nil {
					*next = yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle}
					return
				}
				m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle})
				return
			}
			if next == nil || next.Kind != yaml.MappingNode {
				n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
				if next != nil {
					*next = *n
					n = next
				} else {
					m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, n)
				}
				next = n
			}
			m = next
		}
	}
	switch {
	case strings.HasPrefix(talos, "v1.13."):
		for _, d := range docs {
			if kindOf(d) == "" {
				set(d.Content[0], []string{"machine", "nodeLabels", e2eWholeLabel}, "1")
			}
		}
	case strings.HasPrefix(talos, "v1.14."):
		found := false
		for _, d := range docs {
			if kindOf(d) == "KubeNodeConfig" {
				set(d.Content[0], []string{"labels", e2eWholeLabel}, "1")
				found = true
			}
		}
		if !found {
			var d yaml.Node
			if err := yaml.Unmarshal([]byte("apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  "+e2eWholeLabel+": \"1\"\n"), &d); err != nil {
				return "", err
			}
			docs = append(docs, &d)
		}
	default:
		return "", errors.New("no label is written for Talos " + talos)
	}
	var out bytes.Buffer
	for i, d := range docs {
		if i > 0 {
			out.WriteString("---\n")
		}
		enc := yaml.NewEncoder(&out)
		enc.SetIndent(2)
		if err := enc.Encode(d); err != nil {
			return "", err
		}
		if err := enc.Close(); err != nil {
			return "", err
		}
	}
	return out.String(), nil
}

// e2eWholePutBack puts the layers and the text back as they were before
// the resolution (was, cur): a layer the resolution made is deleted, one
// it changed gets its text back. It waits for every machine's comparison
// of the version that makes and returns it.
func e2eWholePutBack(t *testing.T, r e2eWholeRun, was map[string]client.IntentLayer, cur client.ClusterIntent, w wholeHand) int64 {
	t.Helper()
	hub := r.hub
	var page client.IntentLayerPage
	if code := hub.call(http.MethodGet, r.base+"/intent/layers?pageSize=200", nil, nil, &page); code != http.StatusOK {
		t.Fatalf("whole: reading the layers: %d", code)
	}
	for _, l := range page.Items {
		old, ok := was[l.Id]
		switch {
		case !ok:
			if code := hub.call(http.MethodDelete, r.base+"/intent/layers/"+l.Id, nil, nil, nil); code != http.StatusNoContent {
				t.Fatalf("whole: deleting the layer the resolution made: %d", code)
			}
		case old.Patches != nil && (l.Patches == nil || *l.Patches != *old.Patches):
			put := client.IntentLayerWrite{Patches: *old.Patches, Target: old.Target, Position: &old.Position}
			if code := hub.callWith(http.MethodPut, r.base+"/intent/layers/"+l.Id, put, nil, "If-Match", `"`+l.Etag+`"`); code != http.StatusOK {
				t.Fatalf("whole: putting a layer back: %d", code)
			}
		}
	}
	now := w.readIntent()
	if cur.Patches != nil && (now.Patches == nil || *now.Patches != *cur.Patches) {
		var out client.ClusterIntent
		if code := hub.callWith(http.MethodPut, r.base+"/intent", client.ClusterIntentReplace{Patches: cur.Patches}, &out, "If-Match", `"`+now.Etag+`"`); code != http.StatusOK {
			t.Fatalf("whole: putting the text back: %d", code)
		}
		now = out
	}
	waitReports(t, hub, r.base, now.Version, w.n)
	return now.Version
}
