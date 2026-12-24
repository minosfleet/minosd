//go:build stand

package attach

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/minosfleet/minosd/internal/api/client"
)

// The settings form through the API (make stand-e2e-settings-form), in
// place of the apply phase's own steps, on a stand of one control plane
// and two workers:
//
//  1. A config import is proposed and saved: every machine's comparison of the saved version names
//     nothing.
//  2. A sysctl added to the settings and applied: every machine holds it.
//  3. That sysctl's line deleted from the settings: every machine's
//     comparison names the path extra and held to Talos's default; once
//     applied, no machine holds it.
//  3a. That apply reverted: a dry run names the sysctl as given again, the
//     version made is the text of step 2, and once applied every machine
//     holds the sysctl. That apply reverted in turn: the text of step 3,
//     and no machine holds it (standsettingsreturn_test.go).
//  3b. hostDNS.forwardKubeDNSToHost, which Talos's base sets true (in
//     machine.features up to 1.13, in its own ResolverConfig document
//     from 1.14), set false and applied, then its line deleted and
//     applied: the request ends done and every machine holds true again.
//  4. machine.certSANs replaced with a new list (!replace) and applied:
//     every machine holds exactly that list. Then replaced again by a
//     shorter list over the values the machines now hold: every machine
//     holds exactly the second list, nothing of the first appended.
//  5. A second sysctl in the settings, taken away from one worker by a
//     !remove in a layer of that machine, and applied: every other
//     machine holds it, that worker does not.
//  5b. A new config import: each machine's whole configuration, as the
//     agent rendered it from that version, gives the sysctl of step 5 by
//     the settings (not on that worker) and the rest by Talos's base, and
//     holds no secret of the cluster.
//  5c. Values changed by hand on a worker (standhandchange_test.go), given
//     by the text and by a layer of each kind of selection: each is named
//     changed on the machine and is overwritten only by a request that
//     says so. Then a worker changed by hand while it waits its turn in a
//     running request: its value stays. Then a worker not ready for a
//     moment before its turn: the request waits for it.
//  5d. The intent deleted and one of the settings form written by hand,
//     with a value no machine holds: it covers no machine and no apply
//     reaches one. Every machine added from a config import's read: each
//     gets a layer of its own with what it holds otherwise, nothing
//     differs, and an apply changes nothing (standsettingsreturn_test.go).
//  6. A node label written into the text and applied. Then an intent an
//     earlier release left in an old form (standoldintent_test.go) in
//     place of the settings: it is shown as such, no machine is compared
//     with it, and an apply and a change of it are refused.
//  7. The intent deleted and a description of base generated pushed:
//     the settings form with no text, every machine a member by host
//     name and role, one worker layer. The intent covers every machine
//     once matched; a request of one worker is refused until it
//     acknowledges returnsToDefault (step 6's label is not described),
//     then changes that worker alone. Deleting the description keeps
//     the intent over the machines matched.
//  8. A description of base imported an earlier release left, converted
//     from a config import and pushed over: nothing differs
//     (standsettingsconvert_test.go).
//
// The fields of the settings form are read and sent as JSON of their own,
// not through the generated client, so that the same test builds against
// a hub without the form and fails there on the hub's answer.
//
// Nothing of a configuration is printed: states, paths, counts and the
// names this test wrote.

const (
	// e2eSettingsSysctl is the sysctl of steps 2 and 3, and
	// e2eSettingsRemoved the one of step 5.
	e2eSettingsSysctl  = "net.core.somaxconn"
	e2eSettingsValue   = "4096"
	e2eSettingsRemoved = "net.ipv4.tcp_keepalive_intvl"
	e2eSettingsValue5  = "61"
	// e2eSettingsLabel is the label of step 6.
	e2eSettingsLabel = "minosd.io/settings-e2e"
)

// e2eSettingsSANs is the list step 4 puts in place of machine.certSANs,
// and e2eSettingsSANs2 the one it then puts over it.
var (
	e2eSettingsSANs  = []string{"settings-e2e-a.invalid", "settings-e2e-b.invalid"}
	e2eSettingsSANs2 = []string{"settings-e2e-c.invalid"}
)

type e2eSettingsRun struct {
	hub     *e2eHub
	a       *Access
	facts   *Facts
	base    string // the cluster's path in the API
	cluster string // the cluster's id
	talos   string // the control plane's Talos version
	request func(what string, version int64, ids ...string) client.ApplyRequest
}

// settingsProposal is what this test reads of a proposal: the fields the
// settings form added beside the generated client's.
type settingsProposal struct {
	Contract *string `json:"contract"`
	Settings *struct {
		State   string `json:"state"`
		Without []struct {
			MachineID string `json:"machineId"`
			Reason    string `json:"reason"`
		} `json:"without"`
		Contracts []string `json:"contracts"`
	} `json:"settings"`
	Parts []struct {
		Machines int32           `json:"machines"`
		Paths    int32           `json:"paths"`
		Target   json.RawMessage `json:"target"`
	} `json:"parts"`
	MachineIDs []string `json:"machineIds"`
}

// settingsIntent is what this test reads of the intent beside the
// generated client.
type settingsIntent struct {
	Version  int64   `json:"version"`
	Etag     string  `json:"etag"`
	OldForm  bool    `json:"oldForm"`
	Contract *string `json:"contract"`
	Patches  *string `json:"patches"`
}

// settingsReport is a machine's comparison with talosDefault.
type settingsReport struct {
	MachineID     string    `json:"machineId"`
	Comparison    string    `json:"comparison"`
	IntentVersion *int64    `json:"intentVersion"`
	ReportedAt    time.Time `json:"reportedAt"`
	UnnamedExtra  *int32    `json:"unnamedExtra"`
	Paths         []struct {
		Document     string  `json:"document"`
		Path         string  `json:"path"`
		State        string  `json:"state"`
		LayerID      *string `json:"layerId"`
		Message      *string `json:"message"`
		TalosDefault *bool   `json:"talosDefault"`
	} `json:"paths"`
}

func e2eSettingsForm(t *testing.T, r e2eSettingsRun) {
	t.Helper()
	ctx := context.Background()
	hub := r.hub
	n := len(r.facts.Nodes)
	var cp Node
	var workers []Node
	for _, nd := range r.facts.Nodes {
		if nd.ControlPlane && cp.Address == "" {
			cp = nd
		} else if !nd.ControlPlane {
			workers = append(workers, nd)
		}
	}
	if cp.Address == "" || len(workers) < 2 {
		t.Fatalf("settings: the walk needs a control plane and two workers; the stand has %d machines, %d workers", n, len(workers))
	}
	ids := map[string]string{} // address: the hub's machine id
	var listed client.MachinePage
	if code := hub.call(http.MethodGet, "/api/v1alpha1/machines?clusterId="+r.cluster, nil, nil, &listed); code != http.StatusOK {
		t.Fatalf("settings: listing the machines: %d", code)
	}
	for _, m := range listed.Items {
		if len(m.Addresses) > 0 {
			ids[m.Addresses[0]] = m.Id
		}
	}
	for _, nd := range r.facts.Nodes {
		if ids[nd.Address] == "" {
			t.Fatalf("settings: %s is not among the cluster's machines", nd.Address)
		}
	}

	readIntent := func() (settingsIntent, bool) {
		t.Helper()
		var raw json.RawMessage
		switch code := hub.call(http.MethodGet, r.base+"/intent", nil, nil, &raw); code {
		case http.StatusOK:
		case http.StatusNotFound:
			return settingsIntent{}, false
		default:
			t.Fatalf("settings: reading the intent: %d", code)
		}
		var in settingsIntent
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatalf("settings: the intent cannot be read: %v", err)
		}
		return in, true
	}
	reports := func() []settingsReport {
		t.Helper()
		var page struct {
			Items []settingsReport `json:"items"`
		}
		if code := hub.call(http.MethodGet, r.base+"/intent/reports", nil, nil, &page); code != http.StatusOK {
			t.Fatalf("settings: reading the reports: %d", code)
		}
		return page.Items
	}
	// offOf is what a report names that does not match, as "state
	// document path [talosDefault]".
	offOf := func(rep settingsReport) []string {
		var off []string
		for _, p := range rep.Paths {
			if p.State == string(client.IntentMatches) {
				continue
			}
			l := p.State + " " + p.Document + " " + p.Path
			if p.TalosDefault != nil && *p.TalosDefault {
				l += " talosDefault"
			}
			if p.Message != nil {
				l += " (" + *p.Message + ")"
			}
			off = append(off, l)
		}
		if rep.UnnamedExtra != nil && *rep.UnnamedExtra > 0 {
			off = append(off, fmt.Sprintf("%d unnamed extra fields", *rep.UnnamedExtra))
		}
		return off
	}
	// fresh waits until every machine's comparison is of the version and
	// was sent after the time, and returns them.
	fresh := func(what string, version int64, after time.Time) []settingsReport {
		t.Helper()
		for deadline := time.Now().Add(6 * time.Minute); ; time.Sleep(5 * time.Second) {
			got, ok := reports(), 0
			for _, rep := range got {
				if rep.Comparison == string(client.Current) && rep.IntentVersion != nil && *rep.IntentVersion == version && rep.ReportedAt.After(after) {
					ok++
				}
			}
			if ok == n {
				return got
			}
			if time.Now().After(deadline) {
				t.Fatalf("settings: %s: %d of %d machines compared version %d after %s, 6 minutes on", what, ok, n, version, after.Format(time.RFC3339))
			}
		}
	}
	// matching holds that every machine's comparison of the version, sent
	// after the time, names nothing.
	matching := func(what string, version int64, after time.Time) {
		t.Helper()
		for _, rep := range fresh(what, version, after) {
			if off := offOf(rep); len(off) > 0 {
				t.Errorf("settings: %s: %s does not match version %d: %s", what, rep.MachineID, version, strings.Join(off, "; "))
			}
		}
	}
	replaceText := func(what, text string) int64 {
		t.Helper()
		cur, ok := readIntent()
		if !ok {
			t.Fatalf("settings: %s: the cluster has no intent", what)
		}
		var raw json.RawMessage
		if code := hub.callWith(http.MethodPut, r.base+"/intent", client.ClusterIntentReplace{Patches: &text}, &raw, "If-Match", `"`+cur.Etag+`"`); code != http.StatusOK {
			t.Fatalf("settings: %s: replacing the text: %d %s", what, code, e2eProblem(raw))
		}
		var in settingsIntent
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		if in.OldForm {
			t.Fatalf("settings: %s: the text's save is of an old form", what)
		}
		return in.Version
	}
	// last is the request the latest applied read.
	var last client.ApplyRequest
	applied := func(what string, version int64) time.Time {
		t.Helper()
		ar := r.request("settings: "+what, version)
		last = ar
		if ar.State != client.ApplyDone {
			why := ""
			if ar.Reason != nil {
				why = string(*ar.Reason)
			}
			t.Errorf("settings: %s: the request ended %s %s", what, ar.State, why)
		}
		if len(ar.Machines) != n {
			t.Errorf("settings: %s: the request names %d machines; want %d", what, len(ar.Machines), n)
		}
		for _, m := range ar.Machines {
			// A machine the version does not change ends refused with
			// noChange: what it holds is checked by the step.
			noChange := m.State == client.MachineApplyRefused && m.Reason != nil && *m.Reason == client.MachineApplyReasonNoChange
			if m.State != client.MachineApplyConfirmed && !noChange {
				t.Errorf("settings: %s: %s ended %s %s: %s", what, m.Machine, m.State, settingsReason(m.Reason), e2eSteps(m))
			}
		}
		return time.Now()
	}
	held := func() map[string]settingsHeld {
		t.Helper()
		cfgs, err := machineConfigs(ctx, r.a, r.facts)
		if err != nil {
			t.Fatalf("settings: %v", err)
		}
		out := map[string]settingsHeld{}
		for addr, raw := range cfgs {
			h, err := settingsHeldOf(raw)
			if err != nil {
				t.Fatalf("settings: the configuration of %s: %v", addr, err)
			}
			out[addr] = h
		}
		return out
	}

	// 1. The import, proposed and saved in the settings form.
	imports := r.base + "/config-imports"
	var ci client.ConfigImport
	if code := hub.call(http.MethodPost, imports, nil, client.ConfigImportCreate{}, &ci); code != http.StatusCreated {
		t.Fatalf("settings: making a config import: %d", code)
	}
	for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(3 * time.Second) {
		if code := hub.call(http.MethodGet, imports+"/"+ci.Id, nil, nil, &ci); code != http.StatusOK {
			t.Fatalf("settings: reading the config import: %d", code)
		}
		if ci.State != client.ConfigImportStatePending && ci.State != client.ConfigImportStateReading {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("settings: the config import is still %s", ci.State)
		}
	}
	if ci.State != client.ConfigImportStateReady {
		t.Fatalf("settings: the config import ended %s", ci.State)
	}
	var rawProp json.RawMessage
	if code := hub.call(http.MethodGet, imports+"/"+ci.Id+"/proposal", nil, nil, &rawProp); code != http.StatusOK {
		t.Fatalf("settings: the proposal: %d %s", code, e2eProblem(rawProp))
	}
	hub.scanAnswer(t, "the settings proposal", rawProp)
	var prop settingsProposal
	if err := json.Unmarshal(rawProp, &prop); err != nil {
		t.Fatalf("settings: the proposal cannot be read: %v", err)
	}
	if prop.Settings == nil || prop.Settings.State != "ready" || prop.Contract == nil {
		state := "absent"
		if prop.Settings != nil {
			state = fmt.Sprintf("%s, without %+v, contracts %v", prop.Settings.State, prop.Settings.Without, prop.Settings.Contracts)
		}
		t.Fatalf("settings: the proposal has contract %v, settings %s; want settings ready with a contract", prop.Contract, state)
	}
	var shape []string
	for _, p := range prop.Parts {
		target := "the text"
		if len(p.Target) > 0 && string(p.Target) != "null" {
			target = string(p.Target)
		}
		shape = append(shape, fmt.Sprintf("%s: %d paths, %d machines", target, p.Paths, p.Machines))
	}
	t.Logf("settings: the proposal is of contract %s, %d machines read, parts: %s", *prop.Contract, len(prop.MachineIDs), strings.Join(shape, "; "))
	save := map[string]any{}
	if cur, ok := readIntent(); ok {
		save["intentVersion"] = cur.Version
	}
	var rawSaved json.RawMessage
	if code := hub.call(http.MethodPost, imports+"/"+ci.Id+"/save", nil, save, &rawSaved); code != http.StatusCreated {
		t.Fatalf("settings: saving the import: %d %s", code, e2eProblem(rawSaved))
	}
	hub.scanAnswer(t, "the saved settings", rawSaved)
	var saved settingsIntent
	if err := json.Unmarshal(rawSaved, &saved); err != nil {
		t.Fatal(err)
	}
	if saved.OldForm || saved.Contract == nil || *saved.Contract != *prop.Contract {
		t.Fatalf("settings: the saved intent has contract %v; want settings of %s", saved.Contract, *prop.Contract)
	}
	matching("the saved import", saved.Version, time.Time{})
	t.Logf("settings: step 1: the import saved as version %d of the settings form, contract %s; %d machines compared, nothing differs", saved.Version, *saved.Contract, n)
	if t.Failed() {
		t.FailNow()
	}
	text := ""
	if saved.Patches != nil {
		text = *saved.Patches
	}
	// The layers the import saved must not name machine.certSANs: step 4
	// replaces the list in the text, which a narrower part would add to.
	var layerPage client.IntentLayerPage
	if code := hub.call(http.MethodGet, r.base+"/intent/layers?pageSize=200", nil, nil, &layerPage); code != http.StatusOK {
		t.Fatalf("settings: reading the layers: %d", code)
	}
	for _, l := range layerPage.Items {
		if l.Patches != nil && strings.Contains(*l.Patches, "certSANs") {
			if h, err := settingsHeldOf([]byte(*l.Patches)); err == nil && h.hasSANs {
				t.Fatalf("settings: the import placed machine.certSANs in layer %s; step 4 is written for a list in the text", l.Id)
			}
		}
	}
	names := map[string]string{} // address: the machine's host name
	for _, m := range listed.Items {
		if len(m.Addresses) > 0 {
			names[m.Addresses[0]] = m.Hostname
		}
	}
	// Steps 2 to 5 take most of the walk's time: E2E_SETTINGS_FROM=6 leaves
	// them out, to run the later steps again on a stand where these passed.
	if os.Getenv("MINOSD_E2E_SETTINGS_FROM") == "6" {
		t.Log("settings: steps 2 to 5 left out (E2E_SETTINGS_FROM=6)")
	} else {
		before := held()

		// 2. A sysctl added.
		withSysctl, err := settingsEdit(text, func(m *yaml.Node) {
			settingsSet(m, []string{"machine", "sysctls", e2eSettingsSysctl}, e2eSettingsValue, "")
		})
		if err != nil {
			t.Fatalf("settings: %v", err)
		}
		v2 := replaceText("a sysctl added", withSysctl)
		waitReports(t, hub, r.base, v2, n)
		at := applied("a sysctl added", v2)
		for addr, h := range held() {
			if h.sysctls[e2eSettingsSysctl] != e2eSettingsValue {
				t.Errorf("settings: step 2: %s holds %s=%q; want %q", addr, e2eSettingsSysctl, h.sysctls[e2eSettingsSysctl], e2eSettingsValue)
			}
		}
		matching("after the sysctl was applied", v2, at)
		t.Logf("settings: step 2: %s=%s applied as version %d; every machine holds it", e2eSettingsSysctl, e2eSettingsValue, v2)

		// 3. Its line deleted.
		v3 := replaceText("the sysctl's line deleted", text)
		sysctlPath := `machine.sysctls."` + e2eSettingsSysctl + `"`
		for _, rep := range fresh("the sysctl's line deleted", v3, time.Time{}) {
			found := false
			for _, p := range rep.Paths {
				if p.Document == "v1alpha1" && (p.Path == sysctlPath || p.Path == "machine.sysctls") {
					found = true
					if p.State != string(client.IntentExtra) || p.TalosDefault == nil || !*p.TalosDefault {
						td := "absent"
						if p.TalosDefault != nil {
							td = fmt.Sprint(*p.TalosDefault)
						}
						t.Errorf("settings: step 3: %s names %s %s with talosDefault %s; want extra with talosDefault", rep.MachineID, p.State, p.Path, td)
					} else {
						t.Logf("settings: step 3: %s names %s extra, talosDefault", rep.MachineID, p.Path)
					}
				}
			}
			if !found {
				t.Errorf("settings: step 3: %s does not name %s: %s", rep.MachineID, sysctlPath, strings.Join(offOf(rep), "; "))
			}
		}
		at = applied("the sysctl's line deleted", v3)
		// Each machine the deletion changed names the path in its built
		// step, marked back to Talos's default (the agent names it where
		// config imports are allowed, as on this stand).
		for _, m := range last.Machines {
			if m.State != client.MachineApplyConfirmed {
				continue
			}
			named := false
			for _, st := range e2eStepsOf(m) {
				if st.Step != client.ApplyStepBuilt || st.Paths == nil {
					continue
				}
				for _, p := range *st.Paths {
					if p.Document == "v1alpha1" && p.Path == sysctlPath && p.TalosDefault != nil && *p.TalosDefault {
						named = true
					}
				}
			}
			if !named {
				t.Errorf("settings: step 3: %s's log does not name %s back to Talos's default: %s", m.Machine, sysctlPath, e2eSteps(m))
			} else {
				t.Logf("settings: step 3: %s's log names %s back to Talos's default", m.Machine, sysctlPath)
			}
		}
		for addr, h := range held() {
			if v, ok := h.sysctls[e2eSettingsSysctl]; ok {
				t.Errorf("settings: step 3: %s still holds %s=%q", addr, e2eSettingsSysctl, v)
			}
		}
		matching("after the deleted line was applied", v3, at)
		t.Logf("settings: step 3: the line deleted as version %d, applied; no machine holds %s", v3, e2eSettingsSysctl)

		// 3a. That apply reverted, then the revert's own apply.
		back := e2eSettingsReturn{e2eSettingsRun: r, held: held, matching: matching,
			apply: func(what string, version int64) client.ApplyRequest {
				fresh(what, version, time.Time{}) // the hub takes no apply of settings before their comparison
				applied(what, version)
				return last
			}}
		back.reverted(t, last, text, withSysctl)

		// 3b. A value Talos's base gives (hostDNS.forwardKubeDNSToHost, true)
		// set otherwise, then its line deleted: the apply puts the default
		// back, names a path no part of the version names, and must end done.
		forwardKind := ""
		for addr, h := range held() {
			if h.forward != "true" {
				t.Fatalf("settings: step 3b: %s holds forwardKubeDNSToHost %q; the step is written for Talos's default true", addr, h.forward)
			}
			forwardKind = h.forwardKind
		}
		forwardPath := []string{"hostDNS", "forwardKubeDNSToHost"}
		if forwardKind == "" {
			forwardPath = []string{"machine", "features", "hostDNS", "forwardKubeDNSToHost"}
		}
		withForward, err := settingsEditKind(text, forwardKind, func(m *yaml.Node) {
			settingsPut(m, forwardPath, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!bool", Value: "false"})
		})
		if err != nil {
			t.Fatalf("settings: %v", err)
		}
		vf := replaceText("forwardKubeDNSToHost set false", withForward)
		waitReports(t, hub, r.base, vf, n)
		at = applied("forwardKubeDNSToHost set false", vf)
		for addr, h := range held() {
			if h.forward != "false" {
				t.Errorf("settings: step 3b: %s holds forwardKubeDNSToHost %q; want false", addr, h.forward)
			}
		}
		matching("after forwardKubeDNSToHost was set", vf, at)
		vf = replaceText("forwardKubeDNSToHost's line deleted", text)
		waitReports(t, hub, r.base, vf, n)
		at = applied("forwardKubeDNSToHost's line deleted", vf)
		for addr, h := range held() {
			if h.forward != "true" {
				t.Errorf("settings: step 3b: %s holds forwardKubeDNSToHost %q after its line was deleted; want Talos's default true", addr, h.forward)
			}
		}
		matching("after forwardKubeDNSToHost's line was deleted", vf, at)
		t.Logf("settings: step 3b: forwardKubeDNSToHost set false, then its line deleted as version %d: every machine holds Talos's default true", vf)

		// 4. machine.certSANs replaced.
		for addr, h := range before {
			t.Logf("settings: step 4: %s held machine.certSANs %v before", addr, h.sans)
		}
		withSANs, err := settingsEdit(text, func(m *yaml.Node) { settingsSetList(m, []string{"machine", "certSANs"}, e2eSettingsSANs, "!replace") })
		if err != nil {
			t.Fatalf("settings: %v", err)
		}
		v4 := replaceText("certSANs replaced", withSANs)
		waitReports(t, hub, r.base, v4, n)
		at = applied("certSANs replaced", v4)
		for addr, h := range held() {
			if !reflect.DeepEqual(h.sans, e2eSettingsSANs) {
				t.Errorf("settings: step 4: %s holds machine.certSANs %v; want exactly %v", addr, h.sans, e2eSettingsSANs)
			}
		}
		matching("after certSANs were replaced", v4, at)
		t.Logf("settings: step 4: machine.certSANs replaced as version %d; every machine holds exactly %v", v4, e2eSettingsSANs)
		// Over the values the machines now hold: a list Talos's merge would
		// append to, replaced whole.
		withSANs, err = settingsEdit(text, func(m *yaml.Node) { settingsSetList(m, []string{"machine", "certSANs"}, e2eSettingsSANs2, "!replace") })
		if err != nil {
			t.Fatalf("settings: %v", err)
		}
		v4 = replaceText("certSANs replaced again", withSANs)
		waitReports(t, hub, r.base, v4, n)
		at = applied("certSANs replaced again", v4)
		for addr, h := range held() {
			if !reflect.DeepEqual(h.sans, e2eSettingsSANs2) {
				t.Errorf("settings: step 4: %s holds machine.certSANs %v after a second !replace; want exactly %v", addr, h.sans, e2eSettingsSANs2)
			}
		}
		matching("after certSANs were replaced again", v4, at)
		t.Logf("settings: step 4: machine.certSANs replaced again as version %d over held values; every machine holds exactly %v", v4, e2eSettingsSANs2)

		// 5. A sysctl in the text, taken away from one worker by its layer.
		gone := workers[len(workers)-1]
		withSecond, err := settingsEdit(withSANs, func(m *yaml.Node) {
			settingsSet(m, []string{"machine", "sysctls", e2eSettingsRemoved}, e2eSettingsValue5, "")
		})
		if err != nil {
			t.Fatalf("settings: %v", err)
		}
		replaceText("a second sysctl", withSecond)
		var target client.IntentLayerTarget
		if err := target.FromIntentLayerMachineTarget(client.IntentLayerMachineTarget{Kind: client.IntentLayerTargetMachine, MachineId: ids[gone.Address]}); err != nil {
			t.Fatal(err)
		}
		removal := "machine:\n  sysctls:\n    " + e2eSettingsRemoved + ": !remove\n"
		var rawLayer json.RawMessage
		if code := hub.call(http.MethodPost, r.base+"/intent/layers", nil, client.IntentLayerWrite{Patches: removal, Target: target}, &rawLayer); code != http.StatusCreated {
			t.Fatalf("settings: step 5: the machine layer of %s: %d %s", gone.Address, code, e2eProblem(rawLayer))
		}
		var layer client.IntentLayer
		if err := json.Unmarshal(rawLayer, &layer); err != nil {
			t.Fatal(err)
		}
		if layer.Refused != nil && len(*layer.Refused) > 0 {
			t.Fatalf("settings: step 5: the hub refuses the layer's text: %+v", *layer.Refused)
		}
		cur5, _ := readIntent()
		v5 := cur5.Version
		waitReports(t, hub, r.base, v5, n)
		at = applied("a sysctl taken from one worker", v5)
		for addr, h := range held() {
			v, ok := h.sysctls[e2eSettingsRemoved]
			switch {
			case addr == gone.Address && ok:
				t.Errorf("settings: step 5: %s, whose layer removes it, holds %s=%q", addr, e2eSettingsRemoved, v)
			case addr != gone.Address && v != e2eSettingsValue5:
				t.Errorf("settings: step 5: %s holds %s=%q; want %q", addr, e2eSettingsRemoved, v, e2eSettingsValue5)
			}
		}
		matching("after the removal on one worker", v5, at)
		t.Logf("settings: step 5: version %d: %s=%s on every machine but %s, whose layer removes it", v5, e2eSettingsRemoved, e2eSettingsValue5, gone.Address)

		// 5b. A new import: the agent renders every machine from version v5,
		// and each machine's whole configuration names the sysctl of step 5
		// as the text's (but on the worker whose layer removes it), the rest
		// Talos's base, and holds no secret of the cluster.
		var ci5 client.ConfigImport
		if code := hub.call(http.MethodPost, imports, nil, client.ConfigImportCreate{}, &ci5); code != http.StatusCreated {
			t.Fatalf("settings: step 5b: making a config import: %d", code)
		}
		for deadline := time.Now().Add(4 * time.Minute); ; time.Sleep(3 * time.Second) {
			if code := hub.call(http.MethodGet, imports+"/"+ci5.Id, nil, nil, &ci5); code != http.StatusOK {
				t.Fatalf("settings: step 5b: reading the config import: %d", code)
			}
			if ci5.State != client.ConfigImportStatePending && ci5.State != client.ConfigImportStateReading {
				break
			}
			if time.Now().After(deadline) {
				t.Fatalf("settings: step 5b: the config import is still %s", ci5.State)
			}
		}
		if ci5.State != client.ConfigImportStateReady {
			t.Fatalf("settings: step 5b: the config import ended %s", ci5.State)
		}
		removedPath := `machine.sysctls."` + e2eSettingsRemoved + `"`
		for _, nd := range r.facts.Nodes {
			var raw json.RawMessage
			url := r.base + "/intent/machines/" + ids[nd.Address] + "/rendering?configImport=" + ci5.Id
			if code := hub.call(http.MethodGet, url, nil, nil, &raw); code != http.StatusOK {
				t.Fatalf("settings: step 5b: the whole configuration of %s: %d %s", nd.Address, code, e2eProblem(raw))
			}
			hub.scanAnswer(t, "the whole configuration of "+nd.Address, raw)
			var whole client.IntentRendering
			if err := json.Unmarshal(raw, &whole); err != nil {
				t.Fatal(err)
			}
			bases, sets, kept := 0, map[string]bool{}, 0
			for _, f := range whole.Fields {
				switch {
				case f.TalosDefault != nil && *f.TalosDefault:
					bases++
					if f.Kept {
						kept++
					}
				default:
					sets[f.Path] = true
				}
			}
			if whole.Version != v5 || bases == 0 || kept == 0 {
				t.Errorf("settings: step 5b: %s: version %d, %d fields of the base, %d of them kept; want version %d and both", nd.Address, whole.Version, bases, kept, v5)
			}
			if want := nd.Address != gone.Address; sets[removedPath] != want {
				t.Errorf("settings: step 5b: %s: %s given by a setting %v; want %v", nd.Address, removedPath, sets[removedPath], want)
			}
			t.Logf("settings: step 5b: %s: %d fields, %d of Talos's base (%d kept), %d of the settings", nd.Address, len(whole.Fields), bases, kept, len(sets))
		}

		// 5c. Changes made by hand.
		current := func() int64 {
			t.Helper()
			in, _ := readIntent()
			return in.Version
		}
		byHand := workers[0]
		ways := e2eHandWays(ids[byHand.Address], byHand.Address, names[byHand.Address])
		hand := e2eHandRun{e2eSettingsRun: r, what: "settings: step 5c", id: ids[byHand.Address], worker: byHand, given: "7", set: "9",
			text: withSecond, version: current, replace: replaceText, held: held}
		hand.change(t, ways)
		hand.during(t)
		hand.settles(t)

		// 5d. Settings written by hand, and the machines added from a read.
		back.byHand(t, *saved.Contract, ids)
	}

	// 6. A label step 7's description does not state, and an intent an
	// earlier release left in an old form.
	cur6, _ := readIntent()
	text6 := ""
	if cur6.Patches != nil {
		text6 = *cur6.Patches
	}
	text6, err := e2eWritten(text6, e2eNodeLabel(r.talos, e2eSettingsLabel))
	if err != nil {
		t.Fatal(err)
	}
	v6 := replaceText("step 6: a node label", text6)
	waitReports(t, hub, r.base, v6, n) // the hub takes no apply of settings before their comparison
	applied("step 6: a node label", v6)
	on := strings.Fields(string(mustKubectl(t, r.a, nil, "get", "nodes", "-o", `jsonpath={range .items[*]}{.metadata.labels.minosd\.io/settings-e2e}{" "}{end}`)))
	if len(on) != n || slices.ContainsFunc(on, func(v string) bool { return v != "1" }) {
		t.Errorf("settings: step 6: the label is %v on the nodes; want 1 on all %d", on, n)
	}
	label := e2eNodeLabel(r.talos, e2eSettingsLabel)
	if code := hub.call(http.MethodPost, r.base+"/intent", nil, client.ClusterIntentCreate{Patches: &label}, nil); code != http.StatusUnprocessableEntity {
		t.Fatalf("settings: step 6: an intent without a contract: %d; want 422", code)
	}
	cur6, _ = readIntent()
	if code := hub.callWith(http.MethodDelete, r.base+"/intent", nil, nil, "If-Match", `"`+cur6.Etag+`"`); code != http.StatusNoContent {
		t.Fatalf("settings: step 6: deleting the intent: %d", code)
	}
	old6, held6 := hub.oldIntent(t, r.cluster, label, nil), held()
	var raw6 json.RawMessage
	if code := hub.callWith(http.MethodPost, r.base+"/apply-requests", client.ApplyRequestCreate{IntentVersion: old6.Version}, &raw6); code != http.StatusConflict {
		t.Errorf("settings: step 6: an apply of an intent of an old form: %d %s; want 409", code, e2eProblem(raw6))
	}
	other := strings.Replace(label, "\"1\"", "\"2\"", 1)
	if code := hub.callWith(http.MethodPut, r.base+"/intent", client.ClusterIntentReplace{Patches: &other}, &raw6, "If-Match", `"`+old6.Etag+`"`); code != http.StatusConflict {
		t.Errorf("settings: step 6: a change of an intent of an old form: %d %s; want 409", code, e2eProblem(raw6))
	}
	// An agent asks for the intent every minute at most: two of them.
	time.Sleep(2 * time.Minute)
	for _, rep := range reports() {
		if rep.Comparison != string(client.None) {
			t.Errorf("settings: step 6: %s is compared with an intent of an old form: %s", rep.MachineID, rep.Comparison)
		}
	}
	if !reflect.DeepEqual(held(), held6) {
		t.Error("settings: step 6: a machine changed under an intent of an old form")
	}
	t.Logf("settings: step 6: a label on %d nodes; an intent of an old form, version %d, is shown, not compared, not applied and not changed", len(on), old6.Version)

	// 7. A description of base generated: its intent is of the settings
	// form, Talos's base and a worker layer; its machines are members by
	// host name and role. It covers the machines the agent matched; a
	// request names what it returns to Talos's defaults (the label of
	// step 6, which it does not describe) and waits for that word; a
	// request of one worker changes that worker alone. Deleting the
	// description keeps the intent over the machines matched then.
	cur7, _ := readIntent()
	if code := hub.callWith(http.MethodDelete, r.base+"/intent", nil, nil, "If-Match", `"`+cur7.Etag+`"`); code != http.StatusNoContent {
		t.Fatalf("settings: step 7: deleting the intent: %d", code)
	}
	kube7 := ""
	for _, m := range listed.Items {
		if len(m.Addresses) > 0 && m.Addresses[0] == cp.Address && m.Versions.Kubelet != nil {
			kube7 = *m.Versions.Kubelet
		}
	}
	if kube7 == "" {
		t.Fatal("settings: step 7: the control plane's kubelet version is not known")
	}
	line7 := r.talos[:strings.LastIndex(r.talos, ".")]
	var desc7 strings.Builder
	fmt.Fprintf(&desc7, "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata:\n  name: settings-e2e\nspec:\n  endpoint: https://%s:6443\n"+
		"  versions: {talos: %s, kubernetes: %s, contract: %s}\n  base: generated\n  machines:\n", cp.Address, r.talos, kube7, line7)
	for _, nd := range r.facts.Nodes {
		role := "worker"
		if nd.ControlPlane {
			role = "controlplane"
		}
		fmt.Fprintf(&desc7, "    - {name: %s, match: {hostname: %s}, role: %s}\n", names[nd.Address], names[nd.Address], role)
	}
	desc7.WriteString("  layers:\n    - {to: {role: worker}, file: workers.yaml}\n")
	layer7 := "machine:\n  sysctls:\n    " + e2eSettingsSysctl + ": \"" + e2eSettingsValue + "\"\n"
	cluster7 := desc7.String()
	var rawDesc json.RawMessage
	if code := hub.call(http.MethodPost, r.base+"/description", nil, client.ClusterDescriptionWrite{File: "cluster.yaml",
		Files: []client.DescriptionFile{{Path: "cluster.yaml", Text: &cluster7}, {Path: "workers.yaml", Text: &layer7}}}, &rawDesc); code != http.StatusCreated {
		t.Fatalf("settings: step 7: pushing the description: %d %s", code, e2eProblem(rawDesc))
	}
	in7, _ := readIntent()
	// The intent's contract is the line without its "v".
	if in7.OldForm || in7.Contract == nil || *in7.Contract != strings.TrimPrefix(line7, "v") || in7.Patches != nil && *in7.Patches != "" {
		contract := ""
		if in7.Contract != nil {
			contract = *in7.Contract
		}
		t.Fatalf("settings: step 7: the description's intent has contract %q, with a text %v; want settings over %s, no text", contract, in7.Patches != nil, line7)
	}
	covered7 := func() []string {
		t.Helper()
		var got struct {
			MachineIDs []string `json:"machineIds"`
		}
		if code := hub.call(http.MethodGet, r.base+"/intent", nil, nil, &got); code != http.StatusOK {
			t.Fatalf("settings: step 7: reading the intent: %d", code)
		}
		return got.MachineIDs
	}
	for deadline := time.Now().Add(4 * time.Minute); len(covered7()) != n; time.Sleep(5 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("settings: step 7: the intent covers %d machines, 4 minutes on; want all %d matched", len(covered7()), n)
		}
	}
	fresh("step 7", in7.Version, time.Now().Add(-time.Minute))
	worker7 := workers[0]
	ask7 := client.ApplyRequestCreate{IntentVersion: in7.Version, MachineIds: &[]string{ids[worker7.Address]}}
	var rawAsk json.RawMessage
	if code := hub.callWith(http.MethodPost, r.base+"/apply-requests", ask7, &rawAsk); code != http.StatusConflict {
		t.Errorf("settings: step 7: a request without its warnings: %d; want 409", code)
	} else {
		var p client.ApplyProblem
		if err := json.Unmarshal(rawAsk, &p); err != nil {
			t.Fatal(err)
		}
		if p.Conflict != client.ApplyConflictWarningsNotAcknowledged || p.Warnings == nil || !slices.Contains(*p.Warnings, client.ApplyWarningReturnsToDefault) {
			t.Errorf("settings: step 7: the request is refused %q %v; want returnsToDefault among the warnings", p.Conflict, p.Warnings)
		}
	}
	before7 := held()
	ar7 := r.request("settings: step 7: one described worker", in7.Version, ids[worker7.Address])
	// The request lists every machine: the chosen one confirmed, the
	// rest not chosen.
	confirmed7 := 0
	for _, m := range ar7.Machines {
		switch {
		case m.Machine == worker7.Address && m.State == client.MachineApplyConfirmed:
			confirmed7++
		case m.Machine != worker7.Address && m.State == client.MachineApplyNotChosen:
		default:
			t.Errorf("settings: step 7: %s ended %s %s", m.Machine, m.State, settingsReason(m.Reason))
		}
	}
	if ar7.State != client.ApplyDone || confirmed7 != 1 || len(ar7.Machines) != n {
		t.Errorf("settings: step 7: the request ended %s with %d machines, %d confirmed; want done, %s alone confirmed among %d", ar7.State, len(ar7.Machines), confirmed7, worker7.Address, n)
	}
	after7 := held()
	if after7[worker7.Address].sysctls[e2eSettingsSysctl] != e2eSettingsValue {
		t.Errorf("settings: step 7: %s holds the layer's sysctl as %q", worker7.Address, after7[worker7.Address].sysctls[e2eSettingsSysctl])
	}
	for _, nd := range r.facts.Nodes {
		if nd.Address != worker7.Address && !reflect.DeepEqual(after7[nd.Address], before7[nd.Address]) {
			t.Errorf("settings: step 7: %s, not chosen, was changed", nd.Address)
		}
	}
	on7 := strings.Fields(string(mustKubectl(t, r.a, nil, "get", "node", names[worker7.Address], "-o", `jsonpath={.metadata.labels.minosd\.io/settings-e2e}`)))
	if len(on7) != 0 {
		t.Errorf("settings: step 7: the label of step 6, which the description does not state, is still on %s", worker7.Address)
	}
	var d7 client.ClusterDescription
	if code := hub.call(http.MethodGet, r.base+"/description", nil, nil, &d7); code != http.StatusOK {
		t.Fatalf("settings: step 7: reading the description: %d", code)
	}
	if code := hub.callWith(http.MethodDelete, r.base+"/description", nil, nil, "If-Match", `"`+d7.Etag+`"`); code != http.StatusNoContent {
		t.Fatalf("settings: step 7: deleting the description: %d", code)
	}
	if got := covered7(); len(got) != n {
		t.Errorf("settings: step 7: after the delete the intent covers %d machines; want the %d matched", len(got), n)
	}
	t.Logf("settings: step 7: a description of base generated, version %d, covered %d machines; %s alone changed", in7.Version, n, worker7.Address)

	// 8. A description of base imported, converted.
	e2eConverted(t, r, names, kube7, matching)
}

// settingsReason is a machine's reason, or "" without one.
func settingsReason(r *client.MachineApplyReason) string {
	if r == nil {
		return ""
	}
	return string(*r)
}

// e2eProblem is an answer's problem title and detail, never more of it.
func e2eProblem(raw json.RawMessage) string {
	var p struct {
		Title    string `json:"title"`
		Detail   string `json:"detail"`
		Conflict string `json:"conflict"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprintf("%s %s %s", p.Title, p.Conflict, p.Detail))
}

// settingsHeld is what a machine's configuration holds of the walk's
// fields.
type settingsHeld struct {
	sysctls map[string]string
	sans    []string
	hasSANs bool
	// forward is hostDNS.forwardKubeDNSToHost as held, "" when absent;
	// forwardKind the kind of the document that holds it: "" for the
	// v1alpha1 document (machine.features, up to 1.13), ResolverConfig
	// from 1.14.
	forward     string
	forwardKind string
}

// settingsHeldOf reads machine.sysctls and machine.certSANs from the
// documents of a configuration (or a text) without a kind.
func settingsHeldOf(raw []byte) (settingsHeld, error) {
	h := settingsHeld{sysctls: map[string]string{}}
	dec := yaml.NewDecoder(strings.NewReader(string(raw)))
	for {
		var d map[string]any
		if err := dec.Decode(&d); err != nil {
			if errors.Is(err, io.EOF) {
				return h, nil
			}
			return h, err
		}
		if k, ok := d["kind"]; ok {
			if k == "ResolverConfig" {
				if dns, ok := d["hostDNS"].(map[string]any); ok {
					if v, ok := dns["forwardKubeDNSToHost"]; ok {
						h.forward, h.forwardKind = fmt.Sprint(v), "ResolverConfig"
					}
				}
			}
			continue
		}
		m, _ := d["machine"].(map[string]any)
		if m == nil {
			continue
		}
		if s, ok := m["sysctls"].(map[string]any); ok {
			for k, v := range s {
				h.sysctls[k] = fmt.Sprint(v)
			}
		}
		if f, ok := m["features"].(map[string]any); ok {
			if d, ok := f["hostDNS"].(map[string]any); ok {
				if v, ok := d["forwardKubeDNSToHost"]; ok {
					h.forward, h.forwardKind = fmt.Sprint(v), ""
				}
			}
		}
		if l, ok := m["certSANs"].([]any); ok {
			h.hasSANs = len(l) > 0
			h.sans = nil
			for _, v := range l {
				h.sans = append(h.sans, fmt.Sprint(v))
			}
		}
	}
}

// settingsEdit changes the text's document without a kind (the v1alpha1
// patch), adding one when the text has none.
func settingsEdit(text string, edit func(m *yaml.Node)) (string, error) {
	return settingsEditKind(text, "", edit)
}

// settingsEditKind changes the text's document of the kind ("" for the
// one without a kind), adding one when the text has none.
func settingsEditKind(text, kind string, edit func(m *yaml.Node)) (string, error) {
	var docs []*yaml.Node
	dec := yaml.NewDecoder(strings.NewReader(text))
	for {
		var d yaml.Node
		if err := dec.Decode(&d); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			return "", fmt.Errorf("the settings' text cannot be read: %w", err)
		}
		docs = append(docs, &d)
	}
	var target *yaml.Node
	for _, d := range docs {
		if len(d.Content) == 0 || d.Content[0].Kind != yaml.MappingNode {
			continue
		}
		m, has := d.Content[0], ""
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == "kind" {
				has = m.Content[i+1].Value
			}
		}
		if has == kind {
			target = m
			break
		}
	}
	if target == nil {
		target = &yaml.Node{Kind: yaml.MappingNode, Tag: "!!map"}
		doc := &yaml.Node{Kind: yaml.DocumentNode, Content: []*yaml.Node{target}}
		if kind == "" {
			docs = append([]*yaml.Node{doc}, docs...)
		} else {
			target.Content = append(target.Content,
				&yaml.Node{Kind: yaml.ScalarNode, Value: "apiVersion"}, &yaml.Node{Kind: yaml.ScalarNode, Value: "v1alpha1"},
				&yaml.Node{Kind: yaml.ScalarNode, Value: "kind"}, &yaml.Node{Kind: yaml.ScalarNode, Value: kind})
			docs = append(docs, doc)
		}
	}
	edit(target)
	var b strings.Builder
	enc := yaml.NewEncoder(&b)
	enc.SetIndent(2)
	for _, d := range docs {
		if err := enc.Encode(d); err != nil {
			return "", err
		}
	}
	if err := enc.Close(); err != nil {
		return "", err
	}
	return b.String(), nil
}

// settingsAt returns the mapping at the path under m, made where missing.
func settingsAt(m *yaml.Node, path []string) *yaml.Node {
	for _, k := range path {
		var next *yaml.Node
		for j := 0; j+1 < len(m.Content); j += 2 {
			if m.Content[j].Value == k {
				next = m.Content[j+1]
			}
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
	return m
}

// settingsPut puts the value node at the last key of the path.
func settingsPut(m *yaml.Node, path []string, value *yaml.Node) {
	m = settingsAt(m, path[:len(path)-1])
	k := path[len(path)-1]
	for j := 0; j+1 < len(m.Content); j += 2 {
		if m.Content[j].Value == k {
			m.Content[j+1] = value
			return
		}
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, value)
}

// settingsSet sets a string at the path, with a tag when one is given.
func settingsSet(m *yaml.Node, path []string, value, tag string) {
	n := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value, Style: yaml.DoubleQuotedStyle}
	if tag != "" {
		n.Tag = tag
	}
	settingsPut(m, path, n)
}

// settingsSetList sets a list of strings at the path, with a tag when one
// is given.
func settingsSetList(m *yaml.Node, path []string, values []string, tag string) {
	n := &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
	if tag != "" {
		n.Tag = tag
	}
	for _, v := range values {
		n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: v})
	}
	settingsPut(m, path, n)
}
