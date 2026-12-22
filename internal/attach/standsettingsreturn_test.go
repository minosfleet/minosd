//go:build stand

package attach

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eHandWritten is the sysctl of the settings written by hand (step 5d):
// no machine of a stand holds it.
const e2eHandWritten = "net.ipv4.tcp_fin_timeout"

// e2eSettingsReturn are the steps of the settings form's walk that go back
// to a version before (3a) and that start without an import (5d).
type e2eSettingsReturn struct {
	e2eSettingsRun
	held     func() map[string]settingsHeld
	matching func(what string, version int64, after time.Time)
	apply    func(what string, version int64) client.ApplyRequest
}

// revert reverts an apply; the version's text is compared by the caller.
func (r *e2eSettingsReturn) revert(t *testing.T, what, request string, dryRun bool) client.IntentRevert {
	t.Helper()
	var cur client.ClusterIntent
	if code := r.hub.call(http.MethodGet, r.base+"/intent", nil, nil, &cur); code != http.StatusOK {
		t.Fatalf("settings: %s: reading the intent: %d", what, code)
	}
	var raw json.RawMessage
	if code := r.hub.callWith(http.MethodPost, r.base+"/intent/reverts", client.IntentRevertRequest{ApplyRequestId: request, DryRun: &dryRun}, &raw, "If-Match", `"`+cur.Etag+`"`); code != http.StatusOK {
		t.Fatalf("settings: %s: the revert (dry run %v): %d %s", what, dryRun, code, e2eProblem(raw))
	}
	var out client.IntentRevert
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// reverted takes back the apply that deleted the sysctl's line (now is the
// text applied, before the text applied before it), applies that, and takes
// it back in turn.
func (r *e2eSettingsReturn) reverted(t *testing.T, ar client.ApplyRequest, now, before string) {
	t.Helper()
	for _, c := range []struct {
		what, text string
		value      string // "": no machine holds the sysctl
	}{
		{"step 3a: the deletion taken back", before, e2eSettingsValue},
		{"step 3a: that taken back in turn", now, ""},
	} {
		dry := r.revert(t, c.what, ar.Id, true)
		if !slices.ContainsFunc(dry.Paths, func(p client.IntentRevertPath) bool { return strings.Contains(p.Path, e2eSettingsSysctl) }) {
			t.Errorf("settings: %s: the dry run names %d paths and not the sysctl", c.what, len(dry.Paths))
		}
		made := r.revert(t, c.what, ar.Id, false)
		if made.Intent == nil || made.Intent.Form != client.IntentFormSettings || made.Intent.Patches == nil && c.text != "" || made.Intent.Patches != nil && *made.Intent.Patches != c.text {
			t.Fatalf("settings: %s: the version made is not the settings before", c.what)
		}
		at := time.Now()
		ar = r.apply(c.what, made.Intent.Version)
		for addr, h := range r.held() {
			if got, ok := h.sysctls[e2eSettingsSysctl]; got != c.value || ok != (c.value != "") {
				t.Errorf("settings: %s: %s holds %s=%q; want %q", c.what, addr, e2eSettingsSysctl, got, c.value)
			}
		}
		r.matching(c.what, made.Intent.Version, at)
		t.Logf("settings: %s: version %d as version %d, applied; every machine holds it", c.what, made.EarlierVersion, made.Intent.Version)
	}
}

// byHand starts settings without an import: they reach no machine until
// each is added from a read, and then change nothing on it. ids are the
// machines' ids by address. The contract is sent as a field of its own,
// so that this test builds against a hub without it and fails there.
func (r *e2eSettingsReturn) byHand(t *testing.T, contract string, ids map[string]string) {
	t.Helper()
	const what = "settings: step 5d"
	before := r.held()
	var cur client.ClusterIntent
	if code := r.hub.call(http.MethodGet, r.base+"/intent", nil, nil, &cur); code != http.StatusOK {
		t.Fatalf("%s: reading the intent: %d", what, code)
	}
	if code := r.hub.callWith(http.MethodDelete, r.base+"/intent", nil, nil, "If-Match", `"`+cur.Etag+`"`); code != http.StatusNoContent {
		t.Fatalf("%s: deleting the intent: %d", what, code)
	}
	var raw json.RawMessage
	if code := r.hub.call(http.MethodPost, r.base+"/intent", nil, map[string]any{"contract": contract, "patches": "machine:\n  sysctls:\n    " + e2eHandWritten + ": \"31\"\n"}, &raw); code != http.StatusCreated {
		t.Fatalf("%s: settings written by hand: %d %s", what, code, e2eProblem(raw))
	}
	var made client.ClusterIntent
	if err := json.Unmarshal(raw, &made); err != nil {
		t.Fatal(err)
	}
	if made.Form != client.IntentFormSettings || made.MachineIds == nil || len(*made.MachineIds) != 0 {
		t.Fatalf("%s: the intent is of the %q form and covers %v; want settings that cover no machine", what, made.Form, made.MachineIds)
	}
	raw = nil
	if code := r.hub.callWith(http.MethodPost, r.base+"/apply-requests", client.ApplyRequestCreate{IntentVersion: made.Version}, &raw); code != http.StatusConflict || !strings.Contains(e2eProblem(raw), string(client.ApplyConflictMachineNotImported)) {
		t.Fatalf("%s: an apply of settings no machine was read for: %d %s; want 409 machineNotImported", what, code, e2eProblem(raw))
	}

	imports := r.base + "/config-imports"
	var ci client.ConfigImport
	if code := r.hub.call(http.MethodPost, imports, nil, client.ConfigImportCreate{}, &ci); code != http.StatusCreated {
		t.Fatalf("%s: making a config import: %d", what, code)
	}
	for deadline := time.Now().Add(4 * time.Minute); ci.State == client.ConfigImportStatePending || ci.State == client.ConfigImportStateReading; time.Sleep(3 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: the config import is still %s", what, ci.State)
		}
		if code := r.hub.call(http.MethodGet, imports+"/"+ci.Id, nil, nil, &ci); code != http.StatusOK {
			t.Fatalf("%s: reading the config import: %d", what, code)
		}
	}
	if ci.State != client.ConfigImportStateReady {
		t.Fatalf("%s: the config import ended %s", what, ci.State)
	}
	var all []string
	for _, nd := range r.facts.Nodes {
		all = append(all, ids[nd.Address])
	}
	raw = nil
	if code := r.hub.call(http.MethodPost, imports+"/"+ci.Id+"/resolution", nil, client.ConfigImportResolution{IntentVersion: made.Version, AddMachines: &all}, &raw); code != http.StatusCreated {
		t.Fatalf("%s: adding the machines from the read: %d %s", what, code, e2eProblem(raw))
	}
	r.hub.scanAnswer(t, "the settings with the machines added", raw)
	var added client.ClusterIntent
	if err := json.Unmarshal(raw, &added); err != nil {
		t.Fatal(err)
	}
	if added.MachineIds == nil || len(*added.MachineIds) != len(all) {
		t.Fatalf("%s: the version covers %v; want the %d added", what, added.MachineIds, len(all))
	}
	r.matching("step 5d: the machines added", added.Version, time.Time{})
	ar := r.apply("step 5d: the machines added", added.Version)
	for _, m := range ar.Machines {
		if m.State == client.MachineApplyConfirmed {
			t.Errorf("%s: the apply changed %s; want no change anywhere: %s", what, m.Machine, e2eSteps(m))
		}
	}
	if after := r.held(); !reflect.DeepEqual(before, after) {
		t.Errorf("%s: a machine holds other values than before it was added", what)
	}
	t.Logf("%s: settings by hand covered no machine; %d machines added from a read as version %d, nothing changed", what, len(all), added.Version)
}
