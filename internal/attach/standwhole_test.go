//go:build stand

package attach

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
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
//
// Nothing of a configuration is printed: states, paths and counts.

// e2eWholeLabel is the label the whole form puts on every node.
const e2eWholeLabel = "minosd.io/whole-e2e"

type e2eWholeRun struct {
	hub     *e2eHub
	a       *Access
	facts   *Facts
	base    string // the cluster's path in the API
	talos   string // the control plane's Talos version
	request func(what string, version int64, ids ...string) client.ApplyRequest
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
	var saved json.RawMessage
	if code := hub.call(http.MethodPost, imports+"/"+ci.Id+"/save", nil, client.ConfigImportSave{IntentVersion: &cur.Version}, &saved); code != http.StatusCreated {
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
