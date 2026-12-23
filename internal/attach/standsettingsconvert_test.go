//go:build stand

package attach

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/minosfleet/minosd/internal/api/client"
)

// e2eConverted is step 8 of the settings form's walk: a description over
// an imported base, pushed and applied, is given again as files over a
// generated base from a config import (what minosctl describe convert
// writes), and pushed over the old one. The cluster's machines are all
// covered, and the comparison of the new version, made by the agent on
// the machines as they run, names nothing: the converted description
// renders what the old one gave.
func e2eConverted(t *testing.T, r e2eSettingsRun, names map[string]string, kube string, applied func(what string, version int64) time.Time, matching func(what string, version int64, after time.Time)) {
	t.Helper()
	hub, n := r.hub, len(r.facts.Nodes)
	intentNow := func() (in settingsIntent, covers int) {
		t.Helper()
		var raw json.RawMessage
		if code := hub.call(http.MethodGet, r.base+"/intent", nil, nil, &raw); code != http.StatusOK {
			t.Fatalf("settings: step 8: reading the intent: %d", code)
		}
		var ids struct {
			MachineIDs []string `json:"machineIds"`
		}
		if err := json.Unmarshal(raw, &in); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &ids); err != nil {
			t.Fatal(err)
		}
		return in, len(ids.MachineIDs)
	}
	cur, _ := intentNow()
	if code := hub.callWith(http.MethodDelete, r.base+"/intent", nil, nil, "If-Match", `"`+cur.Etag+`"`); code != http.StatusNoContent {
		t.Fatalf("settings: step 8: deleting the intent: %d", code)
	}
	var old strings.Builder
	fmt.Fprintf(&old, "apiVersion: minosd.io/v1alpha1\nkind: Cluster\nmetadata:\n  name: settings-e2e\nspec:\n  versions: {talos: %s, kubernetes: %s, contract: %s}\n  base: imported\n  machines:\n",
		r.talos, kube, r.talos[:strings.LastIndex(r.talos, ".")])
	for _, nd := range r.facts.Nodes {
		role := "worker"
		if nd.ControlPlane {
			role = "controlplane"
		}
		fmt.Fprintf(&old, "    - {name: %s, match: {hostname: %s}, role: %s}\n", names[nd.Address], names[nd.Address], role)
	}
	old.WriteString("  layers:\n    - {to: all, file: all.yaml}\n    - {to: {role: worker}, file: workers.yaml}\n")
	oldText := old.String()
	all := "machine:\n  sysctls:\n    " + e2eSettingsSysctl + ": \"8192\"\n"
	workers := "machine:\n  sysctls:\n    " + e2eSettingsRemoved + ": \"" + e2eSettingsValue5 + "\"\n"
	var raw json.RawMessage
	if code := hub.call(http.MethodPost, r.base+"/description", nil, client.ClusterDescriptionWrite{File: "cluster.yaml",
		Files: []client.DescriptionFile{{Path: "cluster.yaml", Text: &oldText}, {Path: "all.yaml", Text: &all}, {Path: "workers.yaml", Text: &workers}}}, &raw); code != http.StatusCreated {
		t.Fatalf("settings: step 8: pushing the old description: %d %s", code, e2eProblem(raw))
	}
	var kept client.ClusterDescription
	if err := json.Unmarshal(raw, &kept); err != nil {
		t.Fatal(err)
	}
	was, _ := intentNow()
	if was.Form == e2eFormSettings {
		t.Fatal("settings: step 8: the old description's intent is of the settings form")
	}
	waitReports(t, hub, r.base, was.Version, n)
	applied("step 8: the old description", was.Version)

	imports := r.base + "/config-imports"
	var ci client.ConfigImport
	if code := hub.call(http.MethodPost, imports, nil, client.ConfigImportCreate{}, &ci); code != http.StatusCreated {
		t.Fatalf("settings: step 8: making a config import: %d", code)
	}
	for deadline := time.Now().Add(4 * time.Minute); ci.State == client.ConfigImportStatePending || ci.State == client.ConfigImportStateReading; time.Sleep(3 * time.Second) {
		if code := hub.call(http.MethodGet, imports+"/"+ci.Id, nil, nil, &ci); code != http.StatusOK || time.Now().After(deadline) {
			t.Fatalf("settings: step 8: the config import is %s (%d)", ci.State, code)
		}
	}
	if code := hub.call(http.MethodGet, imports+"/"+ci.Id+"/description", nil, nil, &raw); code != http.StatusOK {
		t.Fatalf("settings: step 8: the import as a description: %d %s", code, e2eProblem(raw))
	}
	hub.scanAnswer(t, "the import as a description", raw)
	var ex client.DescriptionExport
	if err := json.Unmarshal(raw, &ex); err != nil {
		t.Fatal(err)
	}
	if ex.Partial || ex.IntentVersion == nil || *ex.IntentVersion != was.Version {
		t.Errorf("settings: step 8: the files are partial %v, of version %v; want whole, of %d", ex.Partial, ex.IntentVersion, was.Version)
	}
	if code := hub.callWith(http.MethodPut, r.base+"/description", client.ClusterDescriptionWrite{File: ex.File, Files: ex.Files}, &raw, "If-Match", `"`+kept.Etag+`"`); code != http.StatusOK {
		t.Fatalf("settings: step 8: pushing the converted description: %d %s", code, e2eProblem(raw))
	}
	pushed := time.Now()
	in, covers := intentNow()
	if in.Form != e2eFormSettings {
		t.Fatalf("settings: step 8: the converted description's intent is of the %q form", in.Form)
	}
	for deadline := time.Now().Add(4 * time.Minute); covers != n; time.Sleep(5 * time.Second) {
		if time.Now().After(deadline) {
			t.Fatalf("settings: step 8: the intent covers %d machines, 4 minutes on; want all %d", covers, n)
		}
		_, covers = intentNow()
	}
	matching("step 8: the converted description", in.Version, pushed)
	t.Logf("settings: step 8: a description over an imported base, converted: %d files, version %d of the settings form, %d machines covered, nothing differs", len(ex.Files), in.Version, n)
}
