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

// e2eNoImport imports the configuration of a cluster whose control planes
// hold a private key in a manifest of the owner's, as `helm template` writes
// Cilium's: each is refused with privateKey, a worker is read, nothing of
// the read is saved, and the key is nowhere at the hub. With why tooLarge
// the manifests are larger than an intent, and the whole import fails so.
func e2eNoImport(t *testing.T, hub *e2eHub, clusterID string, machines []client.Machine, why string, within time.Duration) {
	t.Helper()
	base := "/api/v1alpha1/clusters/" + clusterID + "/config-imports"
	var ci client.ConfigImport
	if code := hub.call(http.MethodPost, base, nil, client.ConfigImportCreate{}, &ci); code != http.StatusCreated {
		t.Fatalf("making a config import: %d", code)
	}
	for deadline := time.Now().Add(within); ci.State == client.ConfigImportStatePending || ci.State == client.ConfigImportStateReading; time.Sleep(3 * time.Second) {
		if code := hub.call(http.MethodGet, base+"/"+ci.Id, nil, nil, &ci); code != http.StatusOK {
			t.Fatalf("reading the config import: %d", code)
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %s the config import is still %s", within, ci.State)
		}
	}
	if why == string(client.ConfigImportFailureTooLarge) {
		if ci.State != client.ConfigImportStateFailed || deref((*string)(ci.Failure)) != why {
			t.Errorf("the config import is %s, %q; want it failed as too large", ci.State, deref((*string)(ci.Failure)))
		}
		return
	}
	roles := map[string]client.MachineRole{}
	for _, m := range machines {
		roles[m.Id] = m.Role
	}
	for _, m := range ci.Machines {
		if cp := roles[m.MachineId] == client.Controlplane; m.Read == cp || (cp && deref((*string)(m.Reason)) != "privateKey") {
			t.Errorf("machine %s, a %s: read %v, reason %q; want a control plane refused with privateKey and a worker read", m.MachineId, roles[m.MachineId], m.Read, deref((*string)(m.Reason)))
		}
	}
	if code := hub.call(http.MethodPost, base+"/"+ci.Id+"/save", nil, client.ConfigImportSave{}, nil); code != http.StatusConflict {
		t.Errorf("saving an import without the control planes: %d, want 409", code)
	}
	hub.scanFiles("after an import refused for the owner's key")
}

// e2eConfigImport reads the whole configuration of every machine through
// a config import: every machine read, its settings over Talos's base
// proposed, every part one a save would take. The
// import's answers, the proposal included, are held against the cluster's
// keys and the run's tokens, and so are the hub's files while the hub
// still holds the values read. The import is deleted after: it is not
// saved, so the steps after it see the configuration e2eIntent left.
func e2eConfigImport(t *testing.T, hub *e2eHub, clusterID string, machines int, within time.Duration) {
	t.Helper()
	base := "/api/v1alpha1/clusters/" + clusterID + "/config-imports"
	var ci client.ConfigImport
	if code := hub.call(http.MethodPost, base, nil, client.ConfigImportCreate{}, &ci); code != http.StatusCreated {
		t.Fatalf("making a config import: %d", code)
	}
	started := time.Now()
	var raw json.RawMessage
	for deadline := started.Add(within); ; time.Sleep(3 * time.Second) {
		if code := hub.call(http.MethodGet, base+"/"+ci.Id, nil, nil, &raw); code != http.StatusOK {
			t.Fatalf("reading the config import: %d", code)
		}
		hub.scanAnswer(t, "the config import", raw)
		if err := json.Unmarshal(raw, &ci); err != nil {
			t.Fatalf("the config import is not the JSON of the contract: %v", err)
		}
		if ci.State != client.ConfigImportStatePending && ci.State != client.ConfigImportStateReading {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after %s the config import is still %s", within, ci.State)
		}
	}
	t.Logf("the config import was %s %s after it was made", ci.State, time.Since(started).Round(time.Second))
	if ci.State != client.ConfigImportStateReady {
		t.Fatalf("the config import ended %s (%s)", ci.State, deref((*string)(ci.Failure)))
	}
	read := 0
	for _, m := range ci.Machines {
		if m.Read {
			read++
		} else {
			t.Errorf("machine %s was not read: %s", m.MachineId, deref((*string)(m.Reason)))
		}
	}
	if read != machines {
		t.Errorf("%d of %d machines were read", read, machines)
	}

	if code := hub.call(http.MethodGet, base+"/"+ci.Id+"/proposal", nil, nil, &raw); code != http.StatusOK {
		t.Fatalf("reading the proposal: %d", code)
	}
	hub.scanAnswer(t, "the proposal", raw)
	var p client.ConfigImportProposal
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatalf("the proposal is not the JSON of the contract: %v", err)
	}
	if len(p.MachineIds) != machines {
		t.Errorf("the proposal covers %d machines, want %d", len(p.MachineIds), machines)
	}
	for _, r := range p.RefusedParts {
		// Paths and reasons, never a value.
		var why []string
		for _, f := range r.Refused {
			why = append(why, fmt.Sprintf("line %d %s: %s", f.Line, deref(f.Path), f.Reason))
		}
		t.Errorf("a save would refuse a part of the proposal (%s, target %v): %s", r.Reason, r.Target != nil, strings.Join(why, "; "))
	}
	if p.Settings.State != client.ConfigImportSettingsReady || p.Contract == nil {
		t.Errorf("the proposal gives no settings: %s, contract %v", p.Settings.State, p.Contract)
	}
	lines := 0
	for _, part := range p.Parts {
		lines += strings.Count(part.Patches, "\n")
	}
	if len(p.Parts) == 0 {
		t.Error("the proposal has no part")
	}
	t.Logf("the proposal: %d parts, %d lines, %d values kept on the machines", len(p.Parts), lines, len(p.Kept))
	hub.scanFiles("while the hub holds a config import")

	if code := hub.call(http.MethodDelete, base+"/"+ci.Id, nil, nil, nil); code != http.StatusNoContent {
		t.Errorf("deleting the config import: %d", code)
	}
	hub.scanFiles("after the config import was deleted")
}

// scanAnswer holds an answer of the API against the cluster's keys and
// the run's tokens. What it finds is named, never printed.
func (h *e2eHub) scanAnswer(t *testing.T, what string, raw []byte) {
	t.Helper()
	if found := scanKeys(raw, h.keys); len(found) > 0 {
		t.Errorf("THE API'S ANSWER OF %s HOLDS KEY MATERIAL OF THE CLUSTER: %s", strings.ToUpper(what), strings.Join(found, ", "))
	}
	for _, s := range h.secrets {
		if s != "" && strings.Contains(string(raw), s) {
			t.Errorf("THE API'S ANSWER OF %s HOLDS A SECRET OF THE RUN", strings.ToUpper(what))
		}
	}
}
