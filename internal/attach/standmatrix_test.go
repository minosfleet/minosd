//go:build stand

package attach

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The apply matrix (make stand-e2e-apply-matrix): in the manage mode, before
// the apply phase's own steps, one apply request per change of a broad set
// that Talos takes on a running machine, through the hub's API as the
// console makes them. For each change:
//
//  1. the hub's validation of the text for the cluster's line (errors,
//     warnings, paths never applied);
//  2. Talos's own answer: `talosctl patch --mode try --dry-run` of the same
//     text on each chosen machine, which changes nothing;
//  3. the request, on the chosen machines, its warnings acknowledged as the
//     console does;
//  4. the machine's configuration read back, and where Talos shows the
//     change in a resource or a file, that it acted;
//  5. every Node Ready afterwards.
//
// A change Talos takes in a try that the manage mode does not apply (other
// than by a refusal the case names as minosd's rule), a request that ends
// done with a machine that does not hold what was asked, a kept change that
// does not act although no word says it waits, and a validation error on a
// text Talos takes are faults: each fails the test. Then the whole form
// (an import saved, a document, a field and a list changed and taken out
// through the text) and the revert of an apply. At the end every machine
// gets its configuration from before the matrix back, and the apply
// phase's own steps follow on clean machines.
//
// Nothing of a machine's configuration is printed: kinds, paths, states,
// reasons, and the first line of Talos's refusal of the case's own text.

// e2eMatrixTime is what the matrix adds to the body of a line.
const e2eMatrixTime = 180 * time.Minute

// mxEnv is what the cases' texts are written from: read from the stand.
type mxEnv struct {
	net      string // the first three octets of the stand's /24
	cp, w    Node
	resolver string // the worker's first DNS server
	hostname string // the worker's host name
	certPEM  string // a CA certificate made for the run (its key is not kept)
	line     string // "1.13" or "1.14"
}

// mxHold is one thing a chosen machine's configuration must hold after a
// request that ended done: a value at a path of a document (kind, and name
// for a named one; "v1alpha1" for the machine configuration), or its
// absence.
type mxHold struct {
	kind, name string
	path       []string
	want       string // a substring of the value as YAML; "" for any value
	absent     bool
}

// mxEffect is where Talos shows that a kept change acted: a talosctl
// command on the machine, and what its output must hold. live says the
// change is expected to act at once; false for one the manage mode says
// waits (next boot, next upgrade).
type mxEffect struct {
	args []string
	want string
	live bool
}

type mxCase struct {
	name string
	line string // "", "1.13" or "1.14"
	on   string // "w" (the worker), "cp", "all"
	text func(e *mxEnv) string
	// holds: on every chosen machine after done.
	holds []mxHold
	// effect: on every chosen machine after done.
	effect func(e *mxEnv) *mxEffect
	// refusedBy is a machine reason the manage mode gives by its own
	// documented rule: the case passes when every chosen machine ends
	// refused with it, whatever Talos says.
	refusedBy client.MachineApplyReason
	// saveRefusedBy is a word the hub refuses the save with by its own
	// documented rule: the case passes when the save is refused with it.
	saveRefusedBy string
	// net: the change may cut the machine off; the agent's Lease holder is
	// moved off it first.
	net bool
	// revert: the request is reverted afterwards (patches form only).
	revert func(e *mxEnv) []mxHold
}

// mxRow is one case's line of the result table.
type mxRow struct {
	name, valid, words, talos, outcome, holds, effect, verdict string
}

type e2eMatrixRun struct {
	r        *e2eApplyRun
	base     string
	cp, w    Node
	holderOn func(what, avoid string)
	restore  func()
}

func e2eMatrix(t *testing.T, m *e2eMatrixRun) {
	t.Helper()
	ctx := context.Background()
	r, hub, a := m.r, m.r.hub, m.r.a
	line := strings.Join(strings.Split(strings.TrimPrefix(m.cp.Talos, "v"), ".")[:2], ".")
	env := &mxEnv{cp: m.cp, w: m.w, line: line}
	if i := strings.LastIndex(m.w.Address, "."); i > 0 {
		env.net = m.w.Address[:i]
	}
	env.resolver = mxFirst(mustTalosctl(t, a, []string{m.w.Address}, "get", "resolvers", "-o", "yaml"), "dnsServers:")
	env.hostname = mxField(mustTalosctl(t, a, []string{m.w.Address}, "get", "hostname", "-o", "yaml"), "hostname:")
	if env.resolver == "" || env.hostname == "" || env.net == "" {
		t.Fatalf("the matrix cannot read the worker's resolver, host name or network")
	}
	env.certPEM = mxCert(t)

	// The machines' ids, by address.
	var listed client.MachinePage
	if code := hub.call(http.MethodGet, "/api/v1alpha1/machines?clusterId="+r.clusterID, nil, nil, &listed); code != http.StatusOK {
		t.Fatalf("matrix: listing the machines: %d", code)
	}
	ids := map[string]string{}
	for _, mc := range listed.Items {
		if len(mc.Addresses) > 0 {
			ids[mc.Addresses[0]] = mc.Id
		}
	}
	targets := func(on string) []Node {
		switch on {
		case "cp":
			return []Node{m.cp}
		case "all":
			return slices.Clone(r.facts.Nodes)
		}
		return []Node{m.w}
	}

	// MINOSD_E2E_MATRIX_ONLY narrows a run to the cases whose name holds
	// it ("whole" for the whole form's steps): a rerun after a fault.
	only := os.Getenv("MINOSD_E2E_MATRIX_ONLY")
	var rows []mxRow
	for _, c := range mxCases() {
		if c.line != "" && c.line != line || only != "" && !strings.Contains(c.name, only) {
			continue
		}
		if c.net {
			m.holderOn("matrix: "+c.name, m.w.Address)
		}
		row, ar := mxRun(t, ctx, m, env, c, targets(c.on), ids)
		rows = append(rows, row)
		if c.revert != nil && ar != nil && ar.State == client.ApplyDone {
			rows = append(rows, mxRevert(t, ctx, m, env, c, *ar, targets(c.on)))
		}
	}
	if only == "" || strings.Contains("whole", only) {
		rows = append(rows, mxWhole(t, ctx, m, env, ids)...)
	}

	t.Logf("matrix on %s (Talos %s), %d rows:", r.facts.Nodes[0].Name, m.cp.Talos, len(rows))
	t.Logf("%-34s | %-26s | %-40s | %-22s | %-44s | %-10s | %-12s | %s", "change", "hub's validation", "words", "Talos try (dry run)", "minosd", "holds", "acted", "verdict")
	for _, row := range rows {
		t.Logf("%-34s | %-26s | %-40s | %-22s | %-44s | %-10s | %-12s | %s", row.name, row.valid, row.words, row.talos, row.outcome, row.holds, row.effect, row.verdict)
	}

	// Every machine back as it was before the matrix: the apply phase's own
	// steps follow on clean machines.
	m.restore()
	if err := health(a, r.facts, false); err != nil {
		t.Errorf("matrix: talosctl health after the machines were given back: %v", err)
	}
}

// mxRun runs one case and judges it.
func mxRun(t *testing.T, ctx context.Context, m *e2eMatrixRun, env *mxEnv, c mxCase, on []Node, ids map[string]string) (mxRow, *client.ApplyRequest) {
	t.Helper()
	r, a := m.r, m.r.a
	row := mxRow{name: c.name}
	text := c.text(env)
	fault := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		t.Errorf("MATRIX FAULT %s: %s", c.name, msg)
		if row.verdict == "" || row.verdict == "ok" {
			row.verdict = "FAULT: " + msg
		} else {
			row.verdict += "; FAULT: " + msg
		}
	}

	// 1. The hub's validation.
	valErrs, valWarns, words, notApplied := mxValidate(t, m, env, text)
	row.valid = "ok"
	if len(valErrs) > 0 {
		row.valid = fmt.Sprintf("%d errors", len(valErrs))
	}
	if len(valWarns) > 0 {
		row.valid += fmt.Sprintf(", %d warnings", len(valWarns))
	}
	if len(notApplied) > 0 {
		row.valid += fmt.Sprintf(", %d not applied", len(notApplied))
	}
	row.words = strings.Join(words, ",")

	// 2. Talos's own answer, on each chosen machine.
	talosAll, answers := true, []string{}
	for _, n := range on {
		ans := mxTalosTry(t, ctx, m, n, text)
		answers = append(answers, ans)
		if ans != "accepts" {
			talosAll = false
		}
	}
	row.talos = strings.Join(slices.Compact(slices.Clone(answers)), ",")

	// 3. Save and request.
	version, refused := mxSetIntent(t, m, text)
	if refused != "" {
		row.outcome = "save refused: " + refused
		if c.saveRefusedBy != "" && strings.Contains(refused, c.saveRefusedBy) {
			row.verdict = "ok (minosd's rule: " + c.saveRefusedBy + ")"
			return row, nil
		}
		if talosAll {
			fault("the hub refuses to save a text Talos takes (%s)", refused)
		}
		if row.verdict == "" {
			row.verdict = "ok (both refuse)"
		}
		return row, nil
	}
	var chosen []string
	for _, n := range on {
		if ids[n.Address] == "" {
			t.Fatalf("matrix: %s is not among the cluster's machines", n.Address)
		}
		chosen = append(chosen, ids[n.Address])
	}
	if c.revert != nil {
		// The revert knows what a machine had before the apply only from
		// the reports the hub holds when the apply is asked for.
		waitReports(t, m.r.hub, m.base, version, len(m.r.facts.Nodes))
	}
	ar, conflict := mxRequest(t, m, c.name, version, chosen)
	if conflict != "" {
		row.outcome = "request refused: " + conflict
		if talosAll {
			fault("the hub refuses the request of a text Talos takes (%s)", conflict)
		} else if row.verdict == "" {
			row.verdict = "ok (both refuse)"
		}
		return row, nil
	}
	done := ar.State == client.ApplyDone
	var states []string
	refusedByRule := c.refusedBy != ""
	for _, n := range on {
		mp := mxMachine(ar, n.Address)
		if mp == nil {
			fault("%s is not in the request", n.Address)
			continue
		}
		s := string(mp.State)
		if mp.Reason != nil {
			s += " " + string(*mp.Reason)
		}
		states = append(states, s)
		if mp.State != client.MachineApplyConfirmed && !(mp.State == client.MachineApplyRefused && mp.Reason != nil && *mp.Reason == client.MachineApplyReasonNoChange) {
			done = false
		}
		if mp.State != client.MachineApplyRefused || mp.Reason == nil || *mp.Reason != c.refusedBy {
			refusedByRule = false
		}
	}
	row.outcome = string(ar.State)
	if ar.Reason != nil {
		row.outcome += " " + string(*ar.Reason)
	}
	row.outcome += ": " + strings.Join(slices.Compact(states), ",")

	switch {
	case c.refusedBy != "" && refusedByRule:
		row.verdict = "ok (minosd's rule: " + string(c.refusedBy) + ")"
	case c.refusedBy != "":
		fault("want every chosen machine refused %s by minosd's rule, got %s", c.refusedBy, row.outcome)
	case talosAll && !done:
		fault("Talos takes it in a try; the request ended %s", row.outcome)
	case !talosAll && done:
		fault("Talos's dry run of a try refuses it (%s), yet the request ended done", row.talos)
	case !talosAll:
		row.verdict = "ok (both refuse)"
	}
	// A text Talos refuses on every chosen machine, of a role and line the
	// validation tries, that the validation passes without a word: the
	// console's advice says nothing where Talos will refuse.
	if !talosAll && !slices.Contains(answers, "accepts") && !slices.Contains(answers, "needsReboot") && len(valErrs) == 0 && len(valWarns) == 0 {
		fault("Talos refuses it (%s) and the hub's validation says nothing", row.talos)
	}
	if talosAll && len(valErrs) > 0 {
		fault("the hub's validation gives %d errors for a text Talos takes: %s", len(valErrs), r.show("the validation's first error", valErrs[0]))
	}
	if talosAll && len(notApplied) > 0 && c.refusedBy == "" {
		fault("the hub's validation says %v are never applied, a text Talos takes", notApplied)
	}

	// 4. What the machines hold, and whether it acted.
	if done {
		row.holds = "yes"
		cfgs := mxConfigs(t, ctx, a, on)
		for _, n := range on {
			for _, h := range c.holds {
				if err := mxCheckHold(cfgs[n.Address], h); err != nil {
					row.holds = "NO"
					fault("%s does not hold what was asked: %v", n.Address, err)
				}
			}
		}
		if c.effect != nil {
			row.effect = "yes"
			for _, n := range on {
				ef := c.effect(env)
				seen, err := mxEffectSeen(ctx, a, n.Address, ef)
				switch {
				case err != nil:
					row.effect = "not read"
					t.Logf("matrix %s: the effect on %s could not be read: %v", c.name, n.Address, err)
				case !seen && ef.live:
					row.effect = "NO"
					fault("%s keeps the change and Talos does not show it acting within 2 minutes, and no word says it waits", n.Address)
				case !seen:
					row.effect = "waits (as said)"
				case seen && !ef.live:
					row.effect = "acts now"
					t.Logf("matrix %s: the change acts at once on %s, although its word says it waits", c.name, n.Address)
				}
			}
		}
	}
	if row.verdict == "" {
		row.verdict = "ok"
	}

	// 5. Every Node Ready.
	if err := mxNodesReady(ctx, a, len(r.facts.Nodes)); err != nil {
		fault("after the request: %v", err)
	}
	t.Logf("matrix %s: validation %s, words [%s], Talos %s, request %s, holds %s, acted %s: %s", c.name, row.valid, row.words, row.talos, row.outcome, row.holds, row.effect, row.verdict)
	return row, &ar
}

// mxRevert reverts the case's apply and checks that the machines no longer
// hold what it added.
func mxRevert(t *testing.T, ctx context.Context, m *e2eMatrixRun, env *mxEnv, c mxCase, ar client.ApplyRequest, on []Node) mxRow {
	t.Helper()
	hub := m.r.hub
	row := mxRow{name: c.name + ": revert", valid: "-", talos: "-"}
	var cur client.ClusterIntent
	if code := hub.call(http.MethodGet, m.base+"/intent", nil, nil, &cur); code != http.StatusOK {
		t.Fatalf("matrix: reading the intent: %d", code)
	}
	var raw json.RawMessage
	no := false
	code := hub.callWith(http.MethodPost, m.base+"/intent/reverts", client.IntentRevertRequest{ApplyRequestId: ar.Id, DryRun: &no}, &raw, "If-Match", `"`+cur.Etag+`"`)
	var out client.IntentRevert
	if code == http.StatusOK {
		_ = json.Unmarshal(raw, &out)
	}
	if code != http.StatusOK || out.Intent == nil {
		row.outcome = fmt.Sprintf("revert refused %d %s", code, mxRefusals(raw))
		row.verdict = "FAULT: the revert of a done apply is refused"
		t.Errorf("MATRIX FAULT %s: the revert is refused: %s", row.name, row.outcome)
		return row
	}
	var paths []string
	for _, p := range out.Paths {
		paths = append(paths, string(p.Action)+" "+p.Path)
	}
	row.words = strings.Join(paths, ",")
	var chosen []string
	for _, mc := range ar.Machines {
		if mc.MachineId != nil && slices.ContainsFunc(on, func(n Node) bool { return n.Address == mc.Machine }) {
			chosen = append(chosen, *mc.MachineId)
		}
	}
	got, conflict := mxRequest(t, m, row.name, out.Intent.Version, chosen)
	if conflict != "" {
		row.outcome = "request refused: " + conflict
		row.verdict = "FAULT: the revert's request is refused"
		t.Errorf("MATRIX FAULT %s: %s", row.name, conflict)
		return row
	}
	row.outcome = string(got.State)
	row.holds, row.verdict = "yes", "ok"
	if got.State != client.ApplyDone {
		row.verdict = "FAULT: the revert did not end done"
		t.Errorf("MATRIX FAULT %s: the request ended %s", row.name, got.State)
	}
	cfgs := mxConfigs(t, ctx, m.r.a, on)
	for _, n := range on {
		for _, h := range c.revert(env) {
			if err := mxCheckHold(cfgs[n.Address], h); err != nil {
				row.holds, row.verdict = "NO", "FAULT: the revert did not restore"
				t.Errorf("MATRIX FAULT %s: %s: %v", row.name, n.Address, err)
			}
		}
	}
	t.Logf("matrix %s: %s, removes [%s], holds %s: %s", row.name, row.outcome, row.words, row.holds, row.verdict)
	return row
}

// mxWhole is the whole form on the control plane: an import saved; a
// StaticHostConfig, a sysctl and a list of certificate names added through
// the text; then the document and the sysctl taken out and the list
// replaced. Each is applied to the control plane. At the end the intent is
// deleted and declared again empty, in the patches form, for the steps
// that follow.
func mxWhole(t *testing.T, ctx context.Context, m *e2eMatrixRun, env *mxEnv, ids map[string]string) []mxRow {
	t.Helper()
	hub, a, base := m.r.hub, m.r.a, m.base
	n := len(m.r.facts.Nodes)
	readIntent := func() client.ClusterIntent {
		t.Helper()
		var in client.ClusterIntent
		if code := hub.call(http.MethodGet, base+"/intent", nil, nil, &in); code != http.StatusOK {
			t.Fatalf("matrix whole: reading the intent: %d", code)
		}
		return in
	}
	cur := readIntent()
	var ci client.ConfigImport
	if code := hub.call(http.MethodPost, base+"/config-imports", nil, client.ConfigImportCreate{}, &ci); code != http.StatusCreated {
		t.Fatalf("matrix whole: making a config import: %d", code)
	}
	for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(3 * time.Second) {
		if code := hub.call(http.MethodGet, base+"/config-imports/"+ci.Id, nil, nil, &ci); code != http.StatusOK {
			t.Fatalf("matrix whole: reading the config import: %d", code)
		}
		if ci.State != client.ConfigImportStatePending && ci.State != client.ConfigImportStateReading {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("matrix whole: the config import is still %s", ci.State)
		}
	}
	if ci.State != client.ConfigImportStateReady {
		t.Fatalf("matrix whole: the config import ended %s", ci.State)
	}
	var saved json.RawMessage
	if code := hub.call(http.MethodPost, base+"/config-imports/"+ci.Id+"/save", nil, client.ConfigImportSave{IntentVersion: &cur.Version}, &saved); code != http.StatusCreated {
		t.Fatalf("matrix whole: saving the config import: %d %s", code, hub.logTail())
	}
	hub.scanAnswer(t, "the matrix's saved import", saved)
	var in client.ClusterIntent
	if err := json.Unmarshal(saved, &in); err != nil || in.Form != client.IntentFormWhole || in.Patches == nil {
		t.Fatalf("matrix whole: the saved intent is not of the whole form with a text: %v", err)
	}
	waitReports(t, hub, base, in.Version, n)
	importText := *in.Patches

	replace := func(text string) (int64, string) {
		t.Helper()
		cur := readIntent()
		var out client.ClusterIntent
		var raw json.RawMessage
		code := hub.callWith(http.MethodPut, base+"/intent", client.ClusterIntentReplace{Patches: &text}, &raw, "If-Match", `"`+cur.Etag+`"`)
		if code != http.StatusOK {
			return 0, fmt.Sprintf("%d %s", code, mxProblem(raw))
		}
		if err := json.Unmarshal(raw, &out); err != nil {
			t.Fatal(err)
		}
		waitReports(t, hub, base, out.Version, n)
		return out.Version, ""
	}
	cpID := ids[m.cp.Address]
	var rows []mxRow
	step := func(name, text string, holds []mxHold) {
		t.Helper()
		row := mxRow{name: "whole: " + name, valid: "-", talos: "-"}
		version, refused := replace(text)
		if refused != "" {
			row.outcome, row.verdict = "save refused: "+refused, "FAULT: the whole form's text is refused"
			t.Errorf("MATRIX FAULT %s: the save is refused: %s", row.name, refused)
			rows = append(rows, row)
			return
		}
		var page client.IntentReportPage
		if code := hub.call(http.MethodGet, base+"/intent/reports", nil, nil, &page); code == http.StatusOK {
			for _, rep := range page.Items {
				if rep.MachineId != cpID {
					continue
				}
				var named []string
				for _, p := range rep.Paths {
					named = append(named, p.Document+" "+p.Path+" "+string(p.State))
				}
				t.Logf("matrix %s: the control plane's report before the request: %s, %d paths named: %s", row.name, rep.Comparison, len(named), strings.Join(named, "; "))
			}
		}
		ar, conflict := mxRequest(t, m, row.name, version, []string{cpID})
		if conflict != "" {
			row.outcome, row.verdict = "request refused: "+conflict, "FAULT: the whole form's request is refused"
			t.Errorf("MATRIX FAULT %s: %s", row.name, conflict)
			rows = append(rows, row)
			return
		}
		row.outcome = string(ar.State)
		if ar.Reason != nil {
			row.outcome += " " + string(*ar.Reason)
		}
		if mp := mxMachine(ar, m.cp.Address); mp != nil {
			row.outcome += ": " + string(mp.State)
			if mp.Reason != nil {
				row.outcome += " " + string(*mp.Reason)
			}
		}
		row.words = strings.Join(mxAcked(ar), ",")
		row.holds, row.verdict = "yes", "ok"
		if ar.State != client.ApplyDone {
			row.verdict = "FAULT: the whole form's request did not end done"
			t.Errorf("MATRIX FAULT %s: the request ended %s.\nThe hub's log:\n%s\nThe agent's log:\n%s", row.name, row.outcome, hub.logTail(), m.r.agentLog())
		}
		cfg := mxConfigs(t, ctx, a, []Node{m.cp})[m.cp.Address]
		for _, h := range holds {
			if err := mxCheckHold(cfg, h); err != nil {
				row.holds, row.verdict = "NO", "FAULT: the machine does not hold the text"
				t.Errorf("MATRIX FAULT %s: %v", row.name, err)
			}
		}
		t.Logf("matrix %s: %s, acknowledged [%s], holds %s: %s", row.name, row.outcome, row.words, row.holds, row.verdict)
		rows = append(rows, row)
	}

	// The import places a value that differs between machines in their
	// own layers (machine.certSANs among them), which win over the text:
	// the steps change only what the text holds, a document of their own.
	hosts := func(names ...string) string {
		return "apiVersion: v1alpha1\nkind: StaticHostConfig\nname: " + env.net + ".203\nhostnames:\n  - " + strings.Join(names, "\n  - ") + "\n"
	}
	edit := func(doc string, sysctl bool) string {
		t.Helper()
		out, err := mxEditWhole(importText, func(docs *[]*yaml.Node) error {
			v1 := mxDoc(*docs, "v1alpha1", "")
			if v1 == nil {
				return errors.New("no machine configuration in the text")
			}
			if sysctl {
				mxSet(v1, []string{"machine", "sysctls", "net.ipv4.tcp_fin_timeout"}, mxStr("41"))
			}
			if doc != "" {
				var d yaml.Node
				if err := yaml.Unmarshal([]byte(doc), &d); err != nil {
					return err
				}
				*docs = append(*docs, &d)
			}
			return nil
		})
		if err != nil {
			t.Fatalf("matrix whole: %v", err)
		}
		return out
	}
	step("a document and a field added", edit(hosts("whole-a.minosd.invalid", "whole-b.minosd.invalid"), true), []mxHold{
		{kind: "StaticHostConfig", name: env.net + ".203", path: []string{"hostnames"}, want: "whole-b.minosd.invalid"},
		{kind: "v1alpha1", path: []string{"machine", "sysctls", "net.ipv4.tcp_fin_timeout"}, want: "41"},
	})
	step("the field taken out, a list replaced", edit(hosts("whole-c.minosd.invalid"), false), []mxHold{
		{kind: "StaticHostConfig", name: env.net + ".203", path: []string{"hostnames"}, want: "whole-c.minosd.invalid"},
		{kind: "StaticHostConfig", name: env.net + ".203", path: []string{"hostnames"}, want: "whole-a.minosd.invalid", absent: true},
		{kind: "v1alpha1", path: []string{"machine", "sysctls", "net.ipv4.tcp_fin_timeout"}, absent: true},
	})
	step("the document taken out", importText, []mxHold{
		{kind: "StaticHostConfig", name: env.net + ".203", absent: true},
	})

	// Back to the patches form for the steps that follow.
	cur = readIntent()
	if code := hub.callWith(http.MethodDelete, base+"/intent", nil, nil, "If-Match", `"`+cur.Etag+`"`); code != http.StatusNoContent && code != http.StatusOK {
		t.Fatalf("matrix whole: deleting the intent: %d", code)
	}
	var again client.ClusterIntent
	if code := hub.call(http.MethodPost, base+"/intent", nil, client.ClusterIntentCreate{}, &again); code != http.StatusCreated {
		t.Fatalf("matrix whole: declaring the intent again: %d", code)
	}
	return rows
}

// mxValidate asks the hub's validation of the text for the cluster's line:
// its errors (Talos's messages, not printed unless shown), its words, and
// the paths it says are never applied.
func mxValidate(t *testing.T, m *e2eMatrixRun, env *mxEnv, text string) (errs, warns, words, notApplied []string) {
	t.Helper()
	var raw json.RawMessage
	code := m.r.hub.callWith(http.MethodPost, m.base+"/intent/validation", client.IntentValidationRequest{Patches: text}, &raw)
	if code == http.StatusUnprocessableEntity {
		return []string{"refused at save: " + mxProblem(raw)}, nil, nil, nil
	}
	if code != http.StatusOK {
		t.Fatalf("matrix: the validation: %d", code)
	}
	var v client.IntentValidation
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for _, l := range v.Lines {
		if string(l.Line) != env.line {
			continue
		}
		for _, p := range l.Problems {
			where := ""
			if p.Document != nil {
				where = *p.Document
			}
			if p.Path != nil {
				where += " " + *p.Path
			}
			if p.Severity == "error" {
				errs = append(errs, where+": "+p.Message)
			} else {
				warns = append(warns, where+": "+p.Message)
			}
		}
		if l.Apply != nil {
			for _, w := range l.Apply.Warnings {
				words = append(words, string(w))
			}
			for _, p := range l.Apply.Paths {
				if p.NotApplied {
					s := p.Document
					if p.Path != nil {
						s += " " + *p.Path
					}
					if p.NotAppliedFor != nil {
						s += " (" + string(*p.NotAppliedFor) + ")"
					}
					notApplied = append(notApplied, s)
				}
			}
		}
	}
	return errs, warns, words, notApplied
}

// mxTalosTry is Talos's own answer to the text on the machine: a dry run of
// a patch in the try mode, which changes nothing. "accepts", "needsReboot",
// or "refuses: " and the last line of Talos's answer, cut short.
func mxTalosTry(t *testing.T, ctx context.Context, m *e2eMatrixRun, n Node, text string) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "patch.yaml")
	if err := os.WriteFile(f, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	out, err := m.r.a.talosctl(ctx, []string{n.Address}, "patch", "machineconfig", "--mode", "try", "--dry-run", "--patch", "@"+f)
	said := string(out)
	if err != nil {
		var te *ToolError
		if errors.As(err, &te) {
			said = te.Stderr
		} else {
			said = err.Error()
		}
		first := strings.TrimSpace(said)
		if i := strings.LastIndexByte(first, '\n'); i > 0 {
			first = strings.TrimSpace(first[i+1:])
		}
		if strings.Contains(strings.ToLower(said), "reboot") {
			return "needsReboot"
		}
		if len(first) > 160 {
			first = first[:160]
		}
		return "refuses: " + m.r.show("Talos's refusal", first)
	}
	if strings.Contains(said, "reboot") && !strings.Contains(said, "without a reboot") {
		t.Logf("matrix: Talos's dry run on %s speaks of a reboot", n.Address)
		return "needsReboot"
	}
	return "accepts"
}

// mxSetIntent replaces the intent's text: its version, or why the hub
// refused it.
func mxSetIntent(t *testing.T, m *e2eMatrixRun, text string) (int64, string) {
	t.Helper()
	hub := m.r.hub
	var cur client.ClusterIntent
	if code := hub.call(http.MethodGet, m.base+"/intent", nil, nil, &cur); code != http.StatusOK {
		t.Fatalf("matrix: reading the intent: %d", code)
	}
	var raw json.RawMessage
	code := hub.callWith(http.MethodPut, m.base+"/intent", client.ClusterIntentReplace{Patches: ptrTo(text)}, &raw, "If-Match", `"`+cur.Etag+`"`)
	if code != http.StatusOK {
		return 0, fmt.Sprintf("%d %s", code, mxProblem(raw))
	}
	var in client.ClusterIntent
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}
	return in.Version, ""
}

// mxProblem is the refused parts or the conflict of a problem answer, by
// their words and paths.
func mxProblem(raw json.RawMessage) string {
	var p struct {
		Title    string `json:"title"`
		Conflict string `json:"conflict"`
		Refused  []struct {
			Path   string `json:"path"`
			Reason string `json:"reason"`
		} `json:"refused"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return "(not JSON)"
	}
	var out []string
	for _, r := range p.Refused {
		out = append(out, r.Reason+" "+r.Path)
	}
	if p.Conflict != "" {
		out = append(out, p.Conflict)
	}
	if len(out) == 0 {
		return p.Title
	}
	return strings.Join(out, ", ")
}

// mxRefusals are the words of a refusal's body, without its values.
func mxRefusals(raw json.RawMessage) string {
	var p struct {
		Refusal  string `json:"refusal"`
		Refused  string `json:"refused"`
		Conflict string `json:"conflict"`
		Title    string `json:"title"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	return strings.TrimSpace(p.Refusal + " " + p.Refused + " " + p.Conflict + " " + p.Title)
}

// mxRequest asks for an apply of the version on the machines, its
// warnings acknowledged as the console does, and waits for its end. A
// refusal other than the warnings is returned as its conflict word.
func mxRequest(t *testing.T, m *e2eMatrixRun, what string, version int64, ids []string) (client.ApplyRequest, string) {
	t.Helper()
	hub, base := m.r.hub, m.base
	body := client.ApplyRequestCreate{IntentVersion: version, MachineIds: &ids}
	var ar client.ApplyRequest
	var first json.RawMessage
	switch code := hub.callWith(http.MethodPost, base+"/apply-requests", body, &first); code {
	case http.StatusCreated:
		if err := json.Unmarshal(first, &ar); err != nil {
			t.Fatal(err)
		}
	case http.StatusConflict:
		var refused client.ApplyProblem
		if err := json.Unmarshal(first, &refused); err != nil {
			t.Fatal(err)
		}
		if refused.Conflict != client.ApplyConflictWarningsNotAcknowledged || refused.Warnings == nil || len(*refused.Warnings) == 0 {
			return ar, string(refused.Conflict)
		}
		body.AcknowledgedWarnings = refused.Warnings
		var again json.RawMessage
		if code := hub.callWith(http.MethodPost, base+"/apply-requests", body, &again); code != http.StatusCreated {
			return ar, fmt.Sprintf("%d %s", code, mxProblem(again))
		}
		if err := json.Unmarshal(again, &ar); err != nil {
			t.Fatal(err)
		}
	default:
		return ar, fmt.Sprintf("%d %s", code, mxProblem(first))
	}
	for deadline := time.Now().Add(25 * time.Minute); ; time.Sleep(5 * time.Second) {
		id := ar.Id
		ar = client.ApplyRequest{}
		if code := hub.call(http.MethodGet, base+"/apply-requests/"+id, nil, nil, &ar); code != http.StatusOK {
			t.Fatalf("matrix %s: reading the request: %d", what, code)
		}
		if ar.State == client.ApplyDone || ar.State == client.ApplyFailed || ar.State == client.ApplyCanceled {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("matrix %s: the request is %s after 25 minutes.\nThe pods and events:\n%s\nThe agent's log:\n%s", what, ar.State, m.r.pods(), m.r.agentLog())
		}
	}
	raw, _ := json.Marshal(ar)
	hub.scanAnswer(t, "the matrix's request "+what, raw)
	for _, mc := range ar.Machines {
		t.Logf("matrix %s: %s %s: %s", what, mc.Machine, mc.State, e2eSteps(mc))
	}
	return ar, ""
}

// mxAcked are the warnings a request acknowledged.
func mxAcked(ar client.ApplyRequest) []string {
	var out []string
	for _, w := range ar.AcknowledgedWarnings {
		out = append(out, string(w))
	}
	return out
}

func mxMachine(ar client.ApplyRequest, addr string) *client.MachineApplyProgress {
	for i := range ar.Machines {
		if ar.Machines[i].Machine == addr {
			return &ar.Machines[i]
		}
	}
	return nil
}

// mxConfigs reads the machines' configurations, kept in memory only.
func mxConfigs(t *testing.T, ctx context.Context, a *Access, on []Node) map[string][]byte {
	t.Helper()
	cfgs, err := machineConfigs(ctx, a, &Facts{Nodes: on})
	if err != nil {
		t.Fatalf("matrix: %v", err)
	}
	return cfgs
}

// mxCheckHold says how a configuration fails the hold, never with a value
// of it.
func mxCheckHold(raw []byte, h mxHold) error {
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	for {
		var d map[string]any
		if err := dec.Decode(&d); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return errors.New("the configuration cannot be parsed")
		}
		kind, _ := d["kind"].(string)
		if kind == "" {
			kind = "v1alpha1"
		}
		name, _ := d["name"].(string)
		if kind != h.kind || (h.name != "" && name != h.name) {
			continue
		}
		var v any = d
		for _, k := range h.path {
			mm, ok := v.(map[string]any)
			if !ok {
				v = nil
				break
			}
			v = mm[k]
		}
		if v == nil {
			if h.absent {
				return nil
			}
			return fmt.Errorf("%s %s has no %s", h.kind, h.name, strings.Join(h.path, "."))
		}
		b, _ := yaml.Marshal(v)
		has := h.want == "" || strings.Contains(string(b), h.want)
		switch {
		case h.absent && has:
			return fmt.Errorf("%s %s still holds %s (%s)", h.kind, h.name, strings.Join(h.path, "."), mxWhat(h))
		case !h.absent && !has:
			return fmt.Errorf("%s %s: %s is not the value asked", h.kind, h.name, strings.Join(h.path, "."))
		}
		return nil
	}
	if h.absent {
		return nil
	}
	return fmt.Errorf("no document %s %s", h.kind, h.name)
}

func mxWhat(h mxHold) string {
	if h.want == "" {
		return "a value"
	}
	return "the value taken out"
}

// mxEffectSeen polls the effect's command for two minutes (a change that
// waits is read once more after 30 s).
func mxEffectSeen(ctx context.Context, a *Access, node string, ef *mxEffect) (bool, error) {
	bound := 2 * time.Minute
	if !ef.live {
		bound = 30 * time.Second
	}
	var last error
	for deadline := time.Now().Add(bound); ; time.Sleep(10 * time.Second) {
		out, err := a.talosctl(ctx, []string{node}, ef.args...)
		if err == nil && strings.Contains(string(out), ef.want) {
			return true, nil
		}
		last = err
		if time.Now().After(deadline) {
			if last != nil {
				return false, errors.New(strings.Join(ef.args, " ") + " failed")
			}
			return false, nil
		}
	}
}

// mxNodesReady waits up to three minutes for every Node to be Ready.
func mxNodesReady(ctx context.Context, a *Access, want int) error {
	for deadline := time.Now().Add(3 * time.Minute); ; time.Sleep(5 * time.Second) {
		out, err := a.kubectl(ctx, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.name}={range .status.conditions[?(@.type=="Ready")]}{.status}{end}{" "}{end}`)
		ready := 0
		if err == nil {
			for _, f := range strings.Fields(string(out)) {
				if strings.HasSuffix(f, "=True") {
					ready++
				}
			}
			if ready == want && len(strings.Fields(string(out))) == want {
				return nil
			}
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%d of %d Nodes Ready after 3 minutes (%v): %s", ready, want, err, out)
		}
	}
}

// mxFirst is the first list item after the key in talosctl's YAML.
func mxFirst(out []byte, key string) string {
	lines := strings.Split(string(out), "\n")
	for i, l := range lines {
		if strings.TrimSpace(l) == key && i+1 < len(lines) {
			return strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(lines[i+1]), "- "))
		}
	}
	return ""
}

// mxField is the value of the first "key value" line in talosctl's YAML.
func mxField(out []byte, key string) string {
	for _, l := range strings.Split(string(out), "\n") {
		if s := strings.TrimSpace(l); strings.HasPrefix(s, key) {
			return strings.Trim(strings.TrimSpace(strings.TrimPrefix(s, key)), `"`)
		}
	}
	return ""
}

// mxCert is a self-signed CA certificate made for the run; its key is
// dropped at once.
func mxCert(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "minosd matrix"}, NotBefore: time.Now().Add(-time.Hour),
		NotAfter: time.Now().Add(24 * time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
}

// mxEditWhole decodes a text of the whole form, lets edit change its
// documents, and encodes it again.
func mxEditWhole(text string, edit func(docs *[]*yaml.Node) error) (string, error) {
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
	if err := edit(&docs); err != nil {
		return "", err
	}
	var out strings.Builder
	for i, d := range docs {
		if i > 0 {
			out.WriteString("---\n")
		}
		b, err := yaml.Marshal(d)
		if err != nil {
			return "", err
		}
		out.Write(b)
	}
	return out.String(), nil
}

// mxDoc is the mapping of the document of the kind ("v1alpha1" for the
// machine configuration) and name ("" for any).
func mxDoc(docs []*yaml.Node, kind, name string) *yaml.Node {
	for _, d := range docs {
		if len(d.Content) == 0 || d.Content[0].Kind != yaml.MappingNode {
			continue
		}
		m := d.Content[0]
		k, nm := "v1alpha1", ""
		for i := 0; i+1 < len(m.Content); i += 2 {
			switch m.Content[i].Value {
			case "kind":
				k = m.Content[i+1].Value
			case "name":
				nm = m.Content[i+1].Value
			}
		}
		if k == kind && (name == "" || nm == name) {
			return m
		}
	}
	return nil
}

// mxSet sets the value at the path of a mapping, making the mappings on
// the way.
func mxSet(m *yaml.Node, path []string, v *yaml.Node) {
	for i, k := range path {
		var next *yaml.Node
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k {
				next = m.Content[j+1]
			}
		}
		if i == len(path)-1 {
			if next != nil {
				*next = *v
				return
			}
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, v)
			return
		}
		if next == nil || next.Kind != yaml.MappingNode {
			n := &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
			if next != nil {
				*next = *n
				n = next
			} else {
				m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: k}, n)
			}
			next = n
		}
		m = next
	}
}

// mxSeqOf is the scalars of the list at the path of a mapping.
func mxSeqOf(m *yaml.Node, path ...string) []string {
	for _, k := range path {
		var next *yaml.Node
		for j := 0; m != nil && j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k {
				next = m.Content[j+1]
			}
		}
		m = next
	}
	var out []string
	if m != nil && m.Kind == yaml.SequenceNode {
		for _, c := range m.Content {
			out = append(out, c.Value)
		}
	}
	return out
}

func mxStr(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: s, Style: yaml.DoubleQuotedStyle}
}

func mxSeq(items ...string) *yaml.Node {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	for _, s := range items {
		n.Content = append(n.Content, mxStr(s))
	}
	return n
}

// mxCases are the changes, in the order they are asked. Each is one text
// of the patches form; the machines keep what a case changed (a later text
// that leaves it out removes nothing), and the matrix gives every machine
// its configuration from before at its end.
func mxCases() []mxCase {
	read := func(path, want string, live bool) func(*mxEnv) *mxEffect {
		return func(*mxEnv) *mxEffect { return &mxEffect{args: []string{"read", path}, want: want, live: live} }
	}
	get := func(want string, live bool, args ...string) func(*mxEnv) *mxEffect {
		return func(*mxEnv) *mxEffect {
			return &mxEffect{args: append([]string{"get"}, append(args, "-o", "yaml")...), want: want, live: live}
		}
	}
	fixed := func(s string) func(*mxEnv) string { return func(*mxEnv) string { return s } }
	v1 := func(path ...string) []string { return path }
	return []mxCase{
		// The machine configuration (v1alpha1).
		{name: "v1alpha1 sysctl", on: "w", text: fixed("machine:\n  sysctls:\n    net.ipv4.tcp_keepalive_time: \"601\"\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "sysctls", "net.ipv4.tcp_keepalive_time"), want: "601"}},
			effect: read("/proc/sys/net/ipv4/tcp_keepalive_time", "601", true)},
		{name: "v1alpha1 sysfs", on: "w", text: fixed("machine:\n  sysfs:\n    kernel.mm.transparent_hugepage.enabled: madvise\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "sysfs", "kernel.mm.transparent_hugepage.enabled"), want: "madvise"}},
			effect: read("/sys/kernel/mm/transparent_hugepage/enabled", "[madvise]", true)},
		{name: "v1alpha1 kernel module", on: "w", text: fixed("machine:\n  kernel:\n    modules:\n      - name: dummy\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "kernel", "modules"), want: "dummy"}},
			effect: get("dummy", true, "kernelmodulespecs")},
		{name: "v1alpha1 file created", on: "w", text: fixed("machine:\n  files:\n    - path: /var/etc/minosd-matrix.conf\n      op: create\n      permissions: 0o644\n      content: |\n        minosd matrix\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "files"), want: "/var/etc/minosd-matrix.conf"}},
			effect: read("/var/etc/minosd-matrix.conf", "minosd matrix", false)},
		{name: "v1alpha1 file appended", on: "w", text: fixed("machine:\n  files:\n    - path: /var/etc/minosd-matrix.conf\n      op: append\n      permissions: 0o644\n      content: |\n        minosd appended\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "files"), want: "minosd appended"}},
			effect: read("/var/etc/minosd-matrix.conf", "minosd appended", false)},
		{name: "v1alpha1 file, a CRI part", on: "w", text: fixed("machine:\n  files:\n    - path: /etc/cri/conf.d/20-customization.part\n      op: create\n      permissions: 0o644\n      content: |\n        # minosd matrix\n"),
			holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "files"), want: "20-customization.part"}}},
		{name: "v1alpha1 kubelet extraArgs", on: "w", text: fixed("machine:\n  kubelet:\n    extraArgs:\n      image-gc-high-threshold: \"86\"\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "kubelet", "extraArgs", "image-gc-high-threshold"), want: "86"}},
			effect: get("image-gc-high-threshold", true, "kubeletspecs")},
		{name: "v1alpha1 kubelet extraMounts", on: "w", text: fixed("machine:\n  kubelet:\n    extraMounts:\n      - destination: /var/mnt\n        type: bind\n        source: /var/mnt\n        options: [bind, rshared, rw]\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "kubelet", "extraMounts"), want: "/var/mnt"}},
			effect: get("/var/mnt", true, "kubeletspecs")},
		{name: "v1alpha1 kubelet nodeIP", on: "w", net: true, text: func(e *mxEnv) string {
			return "machine:\n  kubelet:\n    nodeIP:\n      validSubnets:\n        - " + e.net + ".0/24\n"
		}, holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "kubelet", "nodeIP", "validSubnets"), want: "/24"}}},
		{name: "v1alpha1 node labels", on: "w", text: fixed("machine:\n  nodeLabels:\n    minosd.io/matrix-v1: \"1\"\n"),
			holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "nodeLabels", "minosd.io/matrix-v1"), want: "1"}}},
		{name: "v1alpha1 node annotations", on: "w", text: fixed("machine:\n  nodeAnnotations:\n    minosd.io/matrix-v1: \"1\"\n"),
			holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "nodeAnnotations", "minosd.io/matrix-v1"), want: "1"}}},
		// On 1.14 Talos itself refuses the v1alpha1 form beside the
		// generated KubeNodeConfig; the 1.14 form is below.
		{name: "v1alpha1 node taint on a worker", on: "w", line: "1.13", refusedBy: client.MachineApplyReasonTaintOnWorker,
			text: fixed("machine:\n  nodeTaints:\n    minosd.io/matrix: \"1:NoSchedule\"\n")},
		{name: "v1alpha1 hostname, the same", on: "w", net: true, text: func(e *mxEnv) string {
			return "machine:\n  network:\n    hostname: " + e.hostname + "\n"
		}, holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "network", "hostname")}}},
		{name: "v1alpha1 extra host entries", on: "w", net: true, text: func(e *mxEnv) string {
			return "machine:\n  network:\n    extraHostEntries:\n      - ip: " + e.net + ".201\n        aliases:\n          - matrix-v1.minosd.invalid\n"
		}, holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "network", "extraHostEntries"), want: "matrix-v1.minosd.invalid"}},
			effect: read("/etc/hosts", "matrix-v1.minosd.invalid", true)},
		{name: "v1alpha1 nameservers, the same", on: "w", net: true, text: func(e *mxEnv) string {
			return "machine:\n  network:\n    nameservers:\n      - " + e.resolver + "\n"
		}, holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "network", "nameservers")}}},
		{name: "v1alpha1 time servers", on: "w", text: fixed("machine:\n  time:\n    servers:\n      - time.cloudflare.com\n      - pool.ntp.org\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "time", "servers"), want: "pool.ntp.org"}},
			effect: get("pool.ntp.org", true, "timeservers")},
		{name: "v1alpha1 registry mirror", on: "w", text: fixed("machine:\n  registries:\n    mirrors:\n      registry-v1.minosd.invalid:\n        endpoints:\n          - http://127.0.0.1:5999\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "registries", "mirrors"), want: "registry-v1.minosd.invalid"}},
			effect: read("/etc/cri/conf.d/hosts/registry-v1.minosd.invalid/hosts.toml", "127.0.0.1:5999", true)},
		{name: "v1alpha1 install extraKernelArgs", on: "w", text: fixed("machine:\n  install:\n    extraKernelArgs:\n      - minosd.matrix=1\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "install", "extraKernelArgs"), want: "minosd.matrix=1"}},
			effect: read("/proc/cmdline", "minosd.matrix=1", false)},
		{name: "v1alpha1 features hostDNS", on: "w", text: fixed("machine:\n  features:\n    hostDNS:\n      enabled: true\n      resolveMemberNames: true\n"),
			holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "features", "hostDNS", "resolveMemberNames"), want: "true"}}},
		{name: "v1alpha1 logging destination", on: "w", text: fixed("machine:\n  logging:\n    destinations:\n      - endpoint: udp://127.0.0.1:5514/\n        format: json_lines\n"),
			holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "logging", "destinations"), want: "5514"}}},
		{name: "v1alpha1 env", on: "w", text: fixed("machine:\n  env:\n    MINOSD_MATRIX: \"1\"\n"),
			holds: []mxHold{{kind: "v1alpha1", path: v1("machine", "env", "MINOSD_MATRIX"), want: "1"}}},
		{name: "v1alpha1 certSANs", on: "w", text: fixed("machine:\n  certSANs:\n    - matrix.minosd.invalid\n"),
			holds:  []mxHold{{kind: "v1alpha1", path: v1("machine", "certSANs"), want: "matrix.minosd.invalid"}},
			effect: get("matrix.minosd.invalid", true, "certsans", "--namespace", "secrets")},
		{name: "v1alpha1 apiServer certSANs", on: "cp", line: "1.13", text: fixed("cluster:\n  apiServer:\n    certSANs:\n      - matrix-api.minosd.invalid\n"),
			holds: []mxHold{{kind: "v1alpha1", path: v1("cluster", "apiServer", "certSANs"), want: "matrix-api.minosd.invalid"}}},

		// The documents of 1.13 and 1.14.
		{name: "StaticHostConfig", on: "w", net: true, text: func(e *mxEnv) string {
			return "apiVersion: v1alpha1\nkind: StaticHostConfig\nname: " + e.net + ".202\nhostnames:\n  - matrix-doc.minosd.invalid\n"
		}, holds: []mxHold{{kind: "StaticHostConfig", path: v1("hostnames"), want: "matrix-doc.minosd.invalid"}},
			effect: read("/etc/hosts", "matrix-doc.minosd.invalid", true)},
		{name: "HostnameConfig, the same", on: "w", net: true, line: "1.14", text: func(e *mxEnv) string {
			return "apiVersion: v1alpha1\nkind: HostnameConfig\nauto: off\nhostname: " + e.hostname + "\n"
		}, holds: []mxHold{{kind: "HostnameConfig", path: v1("hostname")}}},
		{name: "TimeSyncConfig", on: "cp", // the worker keeps machine.time of the case above, which Talos refuses beside it
			text:   fixed("apiVersion: v1alpha1\nkind: TimeSyncConfig\nntp:\n  servers:\n    - time.cloudflare.com\n    - 0.pool.ntp.org\n"),
			holds:  []mxHold{{kind: "TimeSyncConfig", path: v1("ntp", "servers"), want: "0.pool.ntp.org"}},
			effect: get("0.pool.ntp.org", true, "timeservers")},
		{name: "ResolverConfig, a search domain", on: "w", net: true, text: func(e *mxEnv) string {
			return "apiVersion: v1alpha1\nkind: ResolverConfig\nnameservers:\n  - address: " + e.resolver + "\nsearchDomains:\n  domains:\n    - matrix.minosd.invalid\n"
		}, holds: []mxHold{{kind: "ResolverConfig", path: v1("searchDomains", "domains"), want: "matrix.minosd.invalid"}},
			effect: read("/etc/resolv.conf", "matrix.minosd.invalid", true)},
		{name: "RegistryMirrorConfig", on: "w", text: fixed("apiVersion: v1alpha1\nkind: RegistryMirrorConfig\nname: registry-doc.minosd.invalid\nendpoints:\n  - url: http://127.0.0.1:5998\n"),
			holds:  []mxHold{{kind: "RegistryMirrorConfig", name: "registry-doc.minosd.invalid", path: v1("endpoints"), want: "5998"}},
			effect: read("/etc/cri/conf.d/hosts/registry-doc.minosd.invalid/hosts.toml", "127.0.0.1:5998", true)},
		{name: "KubeletConfig extraArgs", on: "w", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: KubeletConfig\nextraArgs:\n  image-gc-low-threshold: \"71\"\n"),
			holds:  []mxHold{{kind: "KubeletConfig", path: v1("extraArgs", "image-gc-low-threshold"), want: "71"}},
			effect: get("image-gc-low-threshold", true, "kubeletspecs")},
		{name: "KubeletConfig config maxPods", on: "w", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: KubeletConfig\nconfig:\n  maxPods: 111\n"),
			holds:  []mxHold{{kind: "KubeletConfig", path: v1("config", "maxPods"), want: "111"}},
			effect: get("maxPods: 111", true, "kubeletspecs")},
		{name: "KubeNodeConfig label", on: "all", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/matrix: \"1\"\n"),
			holds: []mxHold{{kind: "KubeNodeConfig", path: v1("labels", "minosd.io/matrix"), want: "1"}}},
		{name: "KubeNodeConfig label removed", on: "all", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: KubeNodeConfig\nlabels:\n  minosd.io/matrix:\n    $patch: delete\n"),
			holds: []mxHold{{kind: "KubeNodeConfig", path: v1("labels", "minosd.io/matrix"), absent: true}}},
		{name: "KubeNodeConfig annotation, reverted", on: "w", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: KubeNodeConfig\nannotations:\n  minosd.io/matrix: \"1\"\n"),
			holds: []mxHold{{kind: "KubeNodeConfig", path: v1("annotations", "minosd.io/matrix"), want: "1"}},
			revert: func(*mxEnv) []mxHold {
				// The version before it took the label away: a revert to it
				// brings no label back.
				return []mxHold{{kind: "KubeNodeConfig", path: v1("annotations", "minosd.io/matrix"), absent: true},
					{kind: "KubeNodeConfig", path: v1("labels", "minosd.io/matrix"), absent: true}}
			}},
		{name: "KubeNodeConfig taint on a worker", on: "w", line: "1.14", refusedBy: client.MachineApplyReasonTaintOnWorker,
			text: fixed("apiVersion: v1alpha1\nkind: KubeNodeConfig\ntaints:\n  minosd.io/matrix: \"1:NoSchedule\"\n")},
		{name: "KubeAPIServerConfig certExtraSANs", on: "cp", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: KubeAPIServerConfig\ncertExtraSANs:\n  - matrix-api.minosd.invalid\n"),
			holds: []mxHold{{kind: "KubeAPIServerConfig", path: v1("certExtraSANs"), want: "matrix-api.minosd.invalid"}}},
		{name: "SysctlConfig", on: "w", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: SysctlConfig\nparams:\n  net.ipv4.tcp_keepalive_intvl: \"74\"\n"),
			holds:  []mxHold{{kind: "SysctlConfig", path: v1("params", "net.ipv4.tcp_keepalive_intvl"), want: "74"}},
			effect: read("/proc/sys/net/ipv4/tcp_keepalive_intvl", "74", true)},
		// A document of its header alone brings no field to the patches
		// form: refused at save, "empty".
		{name: "KernelModuleConfig, its name alone", on: "w", line: "1.14", saveRefusedBy: "empty",
			text: fixed("apiVersion: v1alpha1\nkind: KernelModuleConfig\nname: vrf\n")},
		{name: "KernelModuleConfig", on: "w", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: KernelModuleConfig\nname: vrf\nparameters: []\n"),
			holds:  []mxHold{{kind: "KernelModuleConfig", name: "vrf"}},
			effect: get("vrf", true, "kernelmodulespecs")},
		{name: "EnvironmentConfig", on: "w", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: EnvironmentConfig\nvariables:\n  MINOSD_MATRIX_DOC: \"1\"\n"),
			holds: []mxHold{{kind: "EnvironmentConfig", path: v1("variables", "MINOSD_MATRIX_DOC"), want: "1"}}},
		{name: "TrustedRootsConfig", on: "w", line: "1.14", text: func(e *mxEnv) string {
			return "apiVersion: v1alpha1\nkind: TrustedRootsConfig\nname: minosd-matrix\ncertificates: |\n" + indent(e.certPEM, "  ")
		}, holds: []mxHold{{kind: "TrustedRootsConfig", name: "minosd-matrix", path: v1("certificates"), want: "BEGIN CERTIFICATE"}},
			effect: func(e *mxEnv) *mxEffect {
				l := strings.Split(strings.TrimSpace(e.certPEM), "\n")
				return &mxEffect{args: []string{"read", "/etc/ssl/certs/ca-certificates.crt"}, want: l[1], live: true}
			}},
		{name: "VolumeConfig EPHEMERAL maxSize", on: "w", line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: VolumeConfig\nname: EPHEMERAL\nprovisioning:\n  maxSize: 100GiB\n"),
			holds: []mxHold{{kind: "VolumeConfig", name: "EPHEMERAL", path: v1("provisioning", "maxSize"), want: "100GiB"}}},
		{name: "NetworkRuleConfig, accept", on: "w", net: true, text: func(e *mxEnv) string {
			return "apiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: minosd-matrix\nportSelector:\n  ports:\n    - 9999\n  protocol: tcp\ningress:\n  - subnet: " + e.net + ".0/24\n"
		}, holds: []mxHold{{kind: "NetworkRuleConfig", name: "minosd-matrix", path: v1("portSelector", "ports"), want: "9999"}},
			effect: get("9999", true, "nftableschains")},
		{name: "NetworkDefaultActionConfig block, rules for all", on: "w", net: true, text: func(e *mxEnv) string {
			rule := func(name, proto string) string {
				return "apiVersion: v1alpha1\nkind: NetworkRuleConfig\nname: " + name + "\nportSelector:\n  ports:\n    - 1-65535\n  protocol: " + proto +
					"\ningress:\n  - subnet: " + e.net + ".0/24\n  - subnet: 10.244.0.0/16\n  - subnet: 10.96.0.0/12\n"
			}
			return "apiVersion: v1alpha1\nkind: NetworkDefaultActionConfig\ningress: block\n---\n" + rule("minosd-matrix-tcp", "tcp") + "---\n" + rule("minosd-matrix-udp", "udp")
		}, holds: []mxHold{{kind: "NetworkDefaultActionConfig", path: v1("ingress"), want: "block"}},
			effect: get("drop", true, "nftableschains")},
		{name: "LinkConfig of its own link", on: "w", net: true, line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: LinkConfig\nname: net0\nup: true\nmtu: 1500\n"),
			holds: []mxHold{{kind: "LinkConfig", name: "net0", path: v1("mtu"), want: "1500"}}},
		{name: "DHCPv4Config route metric", on: "w", net: true, line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: DHCPv4Config\nname: net0\nrouteMetric: 1024\n"),
			holds: []mxHold{{kind: "DHCPv4Config", name: "net0", path: v1("routeMetric"), want: "1024"}}},
		{name: "DummyLinkConfig", on: "w", net: true, line: "1.14", text: fixed("apiVersion: v1alpha1\nkind: DummyLinkConfig\nname: dummy-mx\nup: true\naddresses:\n  - address: 192.0.2.77/32\n"),
			holds:  []mxHold{{kind: "DummyLinkConfig", name: "dummy-mx", path: v1("addresses"), want: "192.0.2.77"}},
			effect: get("192.0.2.77", true, "addresses")},
	}
}
